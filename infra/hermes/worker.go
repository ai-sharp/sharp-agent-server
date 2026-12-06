package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
	"sharp-agent-server/infra/store/sqlite/usecase"
)

var ErrWorkerAlreadyRunning = errors.New("another run worker is connected to this database")

type Worker struct {
	Metadata   *MetadataWorker
	workspaces *Workspaces
	store      store.Storage
	runs       *usecase.RunUseCase
	lock       *flock.Flock
	log        *slog.Logger
	maxRunning int
}

func NewWorker(workspaces *Workspaces, storage store.Storage, runs *usecase.RunUseCase, databasePath string, log *slog.Logger, maxRunning int) *Worker {
	return &Worker{workspaces: workspaces, store: storage, runs: runs, lock: flock.New(databasePath + ".worker.lock"), log: log, maxRunning: maxRunning}
}

type result struct {
	id        string
	reconcile bool
	err       error
}

type retry struct {
	delay time.Duration
	after time.Time
}

func (s *Worker) Run(ctx context.Context) error {
	locked, err := s.lock.TryLock()
	if err != nil {
		return err
	}
	if !locked {
		return ErrWorkerAlreadyRunning
	}
	defer s.lock.Unlock()

	var workers sync.WaitGroup
	defer workers.Wait()
	if s.Metadata != nil {
		workers.Go(func() { s.Metadata.Run(ctx) })
	}
	running := make(map[string]bool)
	preparing := make(map[string]bool)
	retries := make(map[string]retry)
	finished := make(chan result, len(s.workspaces.entries))
	prepared := make(chan result)
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()
	cleanup := time.NewTicker(time.Minute)
	defer cleanup.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		s.dispatch(ctx, running, preparing, retries, func(id string) {
			workers.Go(func() {
				err := s.prepareRun(ctx, id)
				select {
				case prepared <- result{id: id, err: err}:
				case <-ctx.Done():
				}
			})
		}, func(item models.DispatchRun, client *Client) {
			workers.Go(func() {
				run, err := s.store.Runs.Get_DispatchRun(ctx, item.ID)
				if err == nil {
					err = s.followRun(ctx, run, client)
				}
				select {
				case finished <- result{item.ID, run.Status == "unknown", err}:
				case <-ctx.Done():
				}
			})
		})
		select {
		case <-ctx.Done():
			return nil
		case <-poll.C:
		case <-s.runs.Changes():
		case item := <-prepared:
			delete(preparing, item.id)
			if item.err != nil {
				retries[item.id] = retry{after: time.Now().Add(2 * time.Second)}
				if ctx.Err() == nil {
					s.log.Warn("run preparation failed", "run_id", item.id)
				}
			}
		case result := <-finished:
			delete(running, result.id)
			switch {
			case result.err != nil:
				delay := min(max(2*time.Second, retries[result.id].delay*2), 30*time.Second)
				retries[result.id] = retry{delay, time.Now().Add(delay)}
				if ctx.Err() == nil {
					s.log.Warn("run needs reconciliation", "run_id", result.id, "retry_in", delay)
				}
			case result.reconcile:
				retries[result.id] = retry{30 * time.Second, time.Now().Add(30 * time.Second)}
			default:
				delete(retries, result.id)
			}
		case now := <-cleanup.C:
			if err := s.store.Users.Delete_ExpiredTokens(ctx, now); err != nil && ctx.Err() == nil {
				s.log.Warn("expired tokens cleanup failed")
			}
		}
	}
}

func (s *Worker) dispatch(ctx context.Context, running, preparing map[string]bool, retries map[string]retry,
	prepare func(string), start func(models.DispatchRun, *Client)) {
	queue, err := s.store.Runs.Get_DispatchQueue(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("agent queue query failed")
		}
		return
	}
	occupied := 0
	occupiedWorkspaces := make(map[string]bool)
	active := make(map[string]bool, len(queue))
	for _, v := range queue {
		if _, found := s.workspaces.Get(v.Workspace); found {
			active[v.ID] = true
			// A lost transport is not proof of a stopped execution. Only a
			// canonical, paused Hermes admission frees the global slot;
			// its own workspace remains reserved until explicit resolution.
			if v.Status != "pending" || running[v.ID] {
				if v.Status != "unknown" || !v.ConfirmedUnknown {
					occupied++
				}
				occupiedWorkspaces[v.Workspace] = true
			}
		}
	}
	for id := range retries {
		if !active[id] {
			delete(retries, id)
		}
	}
	now := time.Now()
	for _, v := range queue {
		workspace, found := s.workspaces.Get(v.Workspace)
		if !found || running[v.ID] || (preparing[v.ID] && !v.Stop) ||
			now.Before(retries[v.ID].after) {
			continue
		}
		if v.Status == "pending" && !v.Stop {
			if s.Metadata != nil && !v.Prepared {
				preparing[v.ID] = true
				prepare(v.ID)
				continue
			}
			if occupied >= s.maxRunning || occupiedWorkspaces[v.Workspace] {
				continue
			}
			occupied++
			occupiedWorkspaces[v.Workspace] = true
		}
		running[v.ID] = true
		start(v, workspace.Client)
	}
}

func (s *Worker) followRun(ctx context.Context, v models.Run, client *Client) error {
	if v.HermesID == "" && v.Status != "pending" {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		receipt, err := client.RecoverRun(call, v.ID)
		cancel()
		if err != nil {
			if v.Status != "unknown" && (StatusIs(err, http.StatusNotFound) || StatusIs(err, http.StatusMethodNotAllowed)) {
				return s.runs.Mark_RunUnknown(ctx, v.ID, "admission_uncertain")
			}
			return err
		}
		if receipt.Status == "closed" {
			if v.Stop {
				return s.settle(ctx, v.ID, Run{Status: "cancelled"})
			}
			return s.settle(ctx, v.ID, Run{Status: "interrupted", Error: "Hermes could not recover a previous execution receipt."})
		}
		if err := s.store.Runs.Update_RunReceipt(ctx, v.ID, receipt.ID); err != nil {
			return err
		}
		v.HermesID = receipt.ID
	}
	if v.HermesID == "" {
		if v.Status == "pending" {
			changed, err := s.store.Runs.Update_RunDispatching(ctx, v.ID)
			if err != nil {
				return err
			}
			if !changed {
				return s.settle(ctx, v.ID, Run{Status: "cancelled"})
			}
			v.UpdatedAt = time.Now()
		}
		call, cancel := context.WithTimeout(ctx, 22*time.Second)
		input := v.Input
		if v.QwenContext != nil {
			input = *v.QwenContext + input
		}
		input = "Put disposable files and temporary build or test output in a unique directory created with mktemp -d under $TMPDIR (or /tmp if unset). Remove only that scratch directory when done. Keep requested deliverables in the project.\n\n" + input
		input = "Format the final answer as Markdown. Use paragraphs and, where useful, headings, lists, and fenced code blocks.\n\n" + input
		if !v.WorkMode {
			input = "Conversation mode. Answer directly in the user's language. Use tools only when the user requests an action or when verification is needed.\n\n" + input
		}
		if v.LocalProject {
			input = "The user selected a live Windows project. Inspect it with mcp__windows__project_list and mcp__windows__project_read, edit it with mcp__windows__project_patch, and run Windows builds, tests or shell commands with mcp__windows__project_command. Use project-relative paths and read a file before editing it. The server terminal and file tools see the separate server workspace.\n\n" + input
		}
		request := Input{Input: input, SessionID: v.ChatID, Model: v.Model, Provider: v.Provider}
		if v.Voice {
			v.Options.Effort = "none"
		}
		if v.Options != (models.ModelOptions{}) {
			request.Options = &v.Options
		}
		started, err := client.Start(call, v.ID, request)
		cancel()
		if err != nil {
			switch {
			case StatusIs(err, http.StatusBadRequest), StatusIs(err, http.StatusUnprocessableEntity):
				return s.settle(ctx, v.ID, Run{Status: "failed", Error: "Hermes rejected the request."})
			}
			return err
		}
		v.HermesID = started.ID
		if err := s.store.Runs.Update_RunReceipt(ctx, v.ID, v.HermesID); err != nil {
			return err
		}
	}
	cursor, err := s.store.Events.Get_HermesCursor(ctx, v.ID)
	if err != nil {
		return err
	}
	streamCtx, stopStream := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	var streamUsage json.RawMessage
	go func() {
		defer close(streamDone)
		streamUsage = s.followEvents(streamCtx, v, client, cursor)
	}()
	defer func() {
		stopStream()
		<-streamDone
	}()
	poll := time.NewTimer(2 * time.Second)
	poll.Stop()
	defer poll.Stop()
	delay := 2 * time.Second
	var nextStopAttempt time.Time
	for {
		stop, err := s.store.Runs.Get_StopRequested(ctx, v.ID)
		if err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		state, err := client.Status(call, v.HermesID)
		cancel()
		if err == nil && (stop || time.Since(v.UpdatedAt) > 40*time.Minute) &&
			!time.Now().Before(nextStopAttempt) && !state.Terminal() && state.Status != "unknown" {
			stopCall, stopCancel := context.WithTimeout(ctx, 5*time.Second)
			stopErr := client.Stop(stopCall, v.HermesID)
			stopCancel()
			nextStopAttempt = time.Now().Add(15 * time.Second)
			if stopErr != nil {
				nextStopAttempt = time.Now().Add(2 * time.Second)
			}
		}
		switch {
		case err == nil && state.Terminal():
			select {
			case <-streamDone:
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(750 * time.Millisecond):
				stopStream()
				<-streamDone
			}
			if len(state.Usage) == 0 || string(state.Usage) == "null" || string(state.Usage) == "{}" {
				state.Usage = streamUsage
			}
			return s.settle(ctx, v.ID, state)
		case err == nil && state.Status == "unknown":
			return s.runs.Mark_RunUnknownState(ctx, v.ID, "execution_uncertain", state.UnknownResolution() != nil)
		case StatusIs(err, http.StatusNotFound):
			return s.runs.Mark_RunUnknown(ctx, v.ID, "hermes_run_missing")
		}
		if err == nil {
			if v.Status == "unknown" {
				if err := s.store.Runs.Update_RunReceipt(ctx, v.ID, v.HermesID); err != nil {
					return err
				}
				v.Status = "running"
			}
			delay = 2 * time.Second
		} else {
			delay = min(2*delay, 20*time.Second)
		}
		poll.Reset(delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}

var errHermesStreamTerminal = errors.New("Hermes stream reached a terminal event")

func (s *Worker) followEvents(ctx context.Context, v models.Run, client *Client, cursor int64) json.RawMessage {
	var usage json.RawMessage
	delay := 250 * time.Millisecond
	for ctx.Err() == nil {
		previous := cursor
		unsequenced := false
		err := client.EventsAfter(ctx, v.HermesID, cursor, func(event Event) error {
			if event.Seq != nil && *event.Seq <= cursor {
				return nil
			}
			if event.Type == "replay.truncated" {
				s.log.Warn("Hermes event history truncated; polling run status", "run_id", v.ID)
				return nil
			}
			switch event.Type {
			case "run.completed", "run.cancelled", "run.failed", "run.interrupted", "run.incomplete":
				var terminal struct {
					Usage json.RawMessage `json:"usage"`
				}
				if json.Unmarshal(event.Data, &terminal) == nil {
					usage = terminal.Usage
				}
				return errHermesStreamTerminal
			case "run.started", "run.queued", "message.delta", "message.interim", "reasoning.delta", "reasoning.available", "tool.started", "tool.completed", "tool.failed",
				"approval.request", "approval.settled", "approval.resolved", "clarify.request", "clarify.settled", "subagent.start", "subagent.complete":
				if !(v.Voice && (event.Type == "reasoning.delta" || event.Type == "reasoning.available")) {
					if err := s.store.Events.Create_HermesEvent(ctx, v.ID, event.Type, event.Data, event.Seq); err != nil {
						return err
					}
					if event.Seq == nil {
						unsequenced = true
					}
				}
			}
			if event.Seq != nil {
				cursor = *event.Seq
			}
			return nil
		})
		if errors.Is(err, errHermesStreamTerminal) || ctx.Err() != nil {
			break
		}
		// Older gateways without event IDs cannot be resumed safely: replay
		// could duplicate tool notifications. Final state remains pollable.
		if unsequenced {
			s.log.Warn("Hermes event stream cannot be resumed without sequence IDs", "run_id", v.ID)
			break
		}
		if err != nil {
			s.log.Warn("Hermes event stream disconnected", "run_id", v.ID, "error", err.Error())
		}
		if cursor > previous {
			delay = 250 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return usage
		case <-timer.C:
		}
		delay = min(2*delay, 5*time.Second)
	}
	return usage
}

func (s *Worker) settle(ctx context.Context, id string, state Run) error {
	return s.runs.Settle_Run(ctx, id, state.Status, state.Output, state.Error, state.Usage)
}
