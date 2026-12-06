package run_handler_v1

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/usecase"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

type Handler struct {
	*handler.BaseHandler
	streams *middleware.StreamLimit
}

func NewHandler(base *handler.BaseHandler) *Handler {
	return &Handler{BaseHandler: base, streams: middleware.NewStreamLimit(32, 3)}
}

func (h *Handler) RegisterRoutes(router *mux.Router) {
	router.HandleFunc("/chats/{chat}/runs", h.history).Methods(http.MethodGet, http.MethodHead)
	router.HandleFunc("/chats/{chat}/runs", h.createRun).Methods(http.MethodPost)
	router.HandleFunc("/runs/{run}", h.runStatus).Methods(http.MethodGet, http.MethodHead)
	router.HandleFunc("/runs/{run}/metadata", h.metadata).Methods(http.MethodGet)
	router.HandleFunc("/runs/{run}/events", h.events).Methods(http.MethodGet, http.MethodHead)
	router.HandleFunc("/runs/{run}/stop", h.stop).Methods(http.MethodPost)
	router.HandleFunc("/runs/{run}/resolve-unknown", h.resolveUnknown).Methods(http.MethodPost)
	router.HandleFunc("/runs/{run}/approval", h.approve).Methods(http.MethodPost)
	router.HandleFunc("/runs/{run}/clarify", h.clarify).Methods(http.MethodPost)
	router.HandleFunc("/runs/{run}/steer", h.steer).Methods(http.MethodPost)
}

func (h *Handler) metadata(w http.ResponseWriter, r *http.Request) {
	run, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	if run.MetadataPending {
		httpx.HttpResponse(w, http.StatusOK, map[string]bool{"metadata_pending": true})
		return
	}
	chat, err := h.Store.Chats.Get_Chat(r.Context(), run.ChatID, middleware.CurrentUser(r).ID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "chat_not_found")
		return
	}
	if err != nil {
		h.InternalError(w, r, "read_chat_metadata", err)
		return
	}
	httpx.HttpResponse(w, http.StatusOK, map[string]any{"title": chat.Title, "next_actions": run.NextActions})
}

func (h *Handler) ownedChat(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := mux.Vars(r)["chat"]
	if !httpx.ValidID(id) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "chat_not_found")
		return "", false
	}
	exists, err := h.Store.Chats.Has_Chat(r.Context(), id, middleware.CurrentUser(r).ID)
	if err != nil {
		h.InternalError(w, r, "read_chat", err)
		return "", false
	}
	if !exists {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "chat_not_found")
		return "", false
	}
	return id, true
}

func (h *Handler) history(w http.ResponseWriter, r *http.Request) {
	chatID, ok := h.ownedChat(w, r)
	if !ok {
		return
	}
	offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if r.URL.Query().Has("offset") && (err != nil || offset < 0 || offset > 100000) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_offset")
		return
	}
	items, err := h.Store.Runs.Get_RunsByChat(r.Context(), chatID, middleware.CurrentUser(r).ID, offset)
	if err != nil {
		h.InternalError(w, r, "read_history", err)
		return
	}
	httpx.HttpResponse(w, http.StatusOK, items)
}

func (h *Handler) createRun(w http.ResponseWriter, r *http.Request) {
	chatID, ok := h.ownedChat(w, r)
	if !ok {
		return
	}
	id := r.Header.Get("Idempotency-Key")
	if !httpx.ValidID(id) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "idempotency_key_must_be_uuid")
		return
	}
	var in struct {
		Input               string              `json:"input"`
		Model               string              `json:"model"`
		Provider            string              `json:"provider"`
		Options             models.ModelOptions `json:"model_options"`
		LocalProject        bool                `json:"local_project"`
		Voice               bool                `json:"voice"`
		ImproveDictation    bool                `json:"improve_dictation"`
		RetryOf             string              `json:"retry_of"`
		VoicePrepared       bool                `json:"voice_prepared"`
		CorrectedTranscript string              `json:"corrected_transcript"`
		VoiceContext        string              `json:"voice_context"`
	}
	if !httpx.HttpParse(w, r, &in) {
		return
	}
	user := middleware.CurrentUser(r)
	if in.RetryOf != "" {
		if !httpx.ValidID(in.RetryOf) {
			httpx.HttpResponseError(w, r, http.StatusNotFound, "run_not_found")
			return
		}
		source, err := h.Store.Runs.Get_RunByUser(r.Context(), in.RetryOf, user.ID)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			httpx.HttpResponseError(w, r, http.StatusNotFound, "run_not_found")
			return
		case err != nil:
			h.InternalError(w, r, "read_run", err)
			return
		case source.ChatID != chatID || !source.LocalReply:
			httpx.HttpResponseError(w, r, http.StatusNotFound, "run_not_found")
			return
		}
		in.Input, in.Model, in.Provider, in.Options = source.Input, source.Model, source.Provider, source.Options
		in.Voice, in.ImproveDictation = source.Voice, false
		in.VoicePrepared, in.CorrectedTranscript, in.VoiceContext = false, "", ""
	}
	switch in.Options.Effort {
	case "", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
	default:
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_run_input")
		return
	}
	if strings.TrimSpace(in.Input) == "" || len(in.Input) > 65536 || len(in.Model) > 200 || len(in.Provider) > 80 ||
		len(in.CorrectedTranscript) > 6400 || len(in.VoiceContext) > 8000 ||
		(!in.Voice && in.VoicePrepared) || (!in.VoicePrepared && (in.CorrectedTranscript != "" || in.VoiceContext != "")) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_run_input")
		return
	}
	if in.VoicePrepared {
		in.CorrectedTranscript = hermes.VoiceCorrection(in.Input, in.CorrectedTranscript)
	}
	if in.LocalProject && !h.SupportsLocalProject(user.Workspace) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "local_project_unavailable")
		return
	}
	if _, found := h.Workspaces.Get(user.Workspace); !found {
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "workspace_unavailable")
		return
	}
	item, err := h.UseCase.Runs.Create_Run(r.Context(), models.Run{
		ID: id, ChatID: chatID, Workspace: user.Workspace, Input: in.Input, Model: in.Model, Provider: in.Provider, Options: in.Options, LocalProject: in.LocalProject,
		Voice: in.Voice, ImproveDictation: in.Voice && in.ImproveDictation, RetryOf: in.RetryOf,
		VoicePrepared: in.VoicePrepared, CorrectedTranscript: in.CorrectedTranscript, VoiceContext: in.VoiceContext,
	}, user.ID)
	switch {
	case errors.Is(err, usecase.ErrIdempotencyConflict), errors.Is(err, usecase.ErrWorkspaceBusy):
		httpx.HttpResponseError(w, r, http.StatusConflict, err.Error())
	case errors.Is(err, usecase.ErrQueueFull):
		w.Header().Set("Retry-After", "5")
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, err.Error())
	case err != nil:
		h.InternalError(w, r, "create_run", err)
	default:
		httpx.HttpResponse(w, http.StatusAccepted, item)
	}
}

func (h *Handler) steer(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Text string `json:"text"`
	}
	if !httpx.HttpParse(w, r, &request) {
		return
	}
	if strings.TrimSpace(request.Text) == "" || len(request.Text) > 8192 {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_run_input")
		return
	}
	h.respond(w, r, "run.steer_requested", func(ctx context.Context, client *hermes.Client, id string) error {
		return client.Steer(ctx, id, request.Text)
	})
}

func (h *Handler) runStatus(w http.ResponseWriter, r *http.Request) {
	v, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	var controls json.RawMessage
	var resolution *hermes.UnknownResolution
	if workspace, found := h.Workspaces.Get(v.Workspace); found && (v.Status == "running" || v.Status == "unknown") && v.HermesID != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if state, err := workspace.Client.Status(ctx, v.HermesID); err == nil {
			controls = state.Pending
			resolution = state.UnknownResolution()
		}
	}
	httpx.HttpResponse(w, http.StatusOK, struct {
		models.Run
		Controls   json.RawMessage           `json:"pending_controls,omitempty"`
		Resolution *hermes.UnknownResolution `json:"unknown_resolution,omitempty"`
	}{v, controls, resolution})
}

func (h *Handler) stop(w http.ResponseWriter, r *http.Request) {
	v, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	if v.Status == "unknown" {
		httpx.HttpResponseError(w, r, http.StatusConflict, "run_state_uncertain")
		return
	}
	if v.Status != "pending" && v.Status != "running" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := h.UseCase.Runs.Stop_Run(r.Context(), v.ID, middleware.CurrentUser(r).ID); err != nil {
		h.InternalError(w, r, "request_stop", err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// Resolving an unknown outcome is an explicit acknowledgement of the exact
// admission, not permission to rerun its potentially non-idempotent tools.
func (h *Handler) resolveUnknown(w http.ResponseWriter, r *http.Request) {
	v, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	var in struct {
		AdmissionID string `json:"admission_id"`
		Generation *int `json:"execution_generation"`
		Confirm bool `json:"confirm"`
	}
	if !httpx.HttpParse(w, r, &in) {
		return
	}
	if !in.Confirm || in.Generation == nil || !validControl(in.AdmissionID, *in.Generation) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_decision")
		return
	}
	workspace, found := h.Workspaces.Get(v.Workspace)
	if !found || v.Status != "unknown" || v.HermesID == "" {
		httpx.HttpResponseError(w, r, http.StatusConflict, "run_state_uncertain")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	state, err := workspace.Client.Status(ctx, v.HermesID)
	if err != nil {
		httpx.HttpResponseError(w, r, http.StatusBadGateway, "run_state_uncertain")
		return
	}
	resolution := state.UnknownResolution()
	if resolution == nil || resolution.AdmissionID != in.AdmissionID || resolution.Generation != *in.Generation {
		httpx.HttpResponseError(w, r, http.StatusConflict, "run_state_uncertain")
		return
	}
	if err := h.Store.Events.Create_Audit(ctx, middleware.CurrentUser(r).ID, "run.unknown_resolution_requested", v.ID); err != nil {
		h.InternalError(w, r, "record_unknown_resolution", err)
		return
	}
	if err := workspace.Client.ResolveUnknown(ctx, v.HermesID, *resolution); err != nil {
		status := http.StatusBadGateway
		if hermes.StatusIs(err, http.StatusConflict) || hermes.StatusIs(err, http.StatusNotFound) {
			status = http.StatusConflict
		}
		httpx.HttpResponseError(w, r, status, "run_state_uncertain")
		return
	}
	// The worker will settle only from the authoritative terminal status.
	w.WriteHeader(http.StatusAccepted)
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	var in hermes.Decision
	if !httpx.HttpParse(w, r, &in) {
		return
	}
	if (in.Choice != "deny" && in.Choice != "once") || !validControl(in.RequestID, in.Generation) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_decision")
		return
	}
	h.respond(w, r, "approval.requested."+in.Choice, func(ctx context.Context, client *hermes.Client, id string) error {
		return client.Approve(ctx, id, in)
	})
}

func (h *Handler) clarify(w http.ResponseWriter, r *http.Request) {
	var in hermes.Clarification
	if !httpx.HttpParse(w, r, &in) {
		return
	}
	if !validControl(in.RequestID, in.Generation) || strings.TrimSpace(in.Answer) == "" || len(in.Answer) > 8192 {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_clarification")
		return
	}
	h.respond(w, r, "clarification.requested", func(ctx context.Context, client *hermes.Client, id string) error {
		return client.Clarify(ctx, id, in)
	})
}

func validControl(id string, generation int) bool {
	return generation >= 0 && len(id) <= 256 && strings.TrimSpace(id) != ""
}

func (h *Handler) respond(w http.ResponseWriter, r *http.Request, action string, deliver func(context.Context, *hermes.Client, string) error) {
	v, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	workspace, found := h.Workspaces.Get(v.Workspace)
	if !found || v.Status != "running" || v.HermesID == "" || v.Stop {
		httpx.HttpResponseError(w, r, http.StatusConflict, "approval_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := h.Store.Events.Create_Audit(ctx, middleware.CurrentUser(r).ID, action, v.ID); err != nil {
		h.InternalError(w, r, "record_decision", err)
		return
	}
	if err := deliver(ctx, workspace.Client, v.HermesID); err != nil {
		if hermes.StatusIs(err, 409) || hermes.StatusIs(err, 404) {
			httpx.HttpResponseError(w, r, http.StatusConflict, "approval_expired")
		} else {
			httpx.HttpResponseError(w, r, http.StatusBadGateway, "approval_delivery_uncertain")
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	v, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	var cursor int64
	if value := r.Header.Get("Last-Event-ID"); value != "" {
		var err error
		cursor, err = strconv.ParseInt(value, 10, 64)
		if err != nil || cursor < 0 {
			httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_event_id")
			return
		}
	}
	userID := middleware.CurrentUser(r).ID
	if !h.streams.Acquire(userID) {
		w.Header().Set("Retry-After", "5")
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "stream_capacity_exceeded")
		return
	}
	defer h.streams.Release(userID)
	middleware.ReleaseAdmission(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	poll := time.NewTimer(400 * time.Millisecond)
	poll.Stop()
	defer poll.Stop()
	delay := 400 * time.Millisecond
	keepalive := time.NewTicker(10 * time.Second)
	defer keepalive.Stop()
	for {
		batch, err := h.Store.Events.Get_EventsAfter(ctx, v.ID, cursor)
		if err != nil || rc.SetWriteDeadline(time.Now().Add(15*time.Second)) != nil {
			return
		}
		for _, f := range batch {
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", f.Seq, f.Kind, f.Data); err != nil {
				return
			}
			cursor = f.Seq
		}
		if rc.Flush() != nil {
			return
		}
		if len(batch) == 200 {
			continue
		}
		done, err := h.Store.Events.Is_StreamDone(ctx, v.ID, cursor)
		if err != nil || done {
			return
		}
		if len(batch) == 0 {
			delay = min(2*delay, 2*time.Second)
		} else {
			delay = 400 * time.Millisecond
		}
		poll.Reset(delay)
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		case <-keepalive.C:
			poll.Stop()
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}
