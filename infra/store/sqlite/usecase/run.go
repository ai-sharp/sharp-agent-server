package usecase

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
)

var (
	ErrIdempotencyConflict = errors.New("idempotency_conflict")
	ErrWorkspaceBusy       = errors.New("workspace_busy")
	ErrQueueFull           = errors.New("run_queue_full")
)

type RunUseCase struct {
	MetadataEnabled  bool
	db               *sql.DB
	store            store.Storage
	maxQueued        int
	workspaceIDsJSON string
	changes          chan struct{}
}

func (u *RunUseCase) Changes() <-chan struct{} { return u.changes }

func (u *RunUseCase) commitChange(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return err
	}
	select {
	case u.changes <- struct{}{}:
	default:
	}
	return nil
}

func (u *RunUseCase) Create_Run(ctx context.Context, input models.Run, userID string) (models.Run, error) {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return models.Run{}, err
	}
	defer tx.Rollback()

	saved, err := u.store.Runs.Get_RunForReplay(ctx, tx, input.ID, userID)
	if err == nil {
		if saved.ChatID != input.ChatID || saved.Input != input.Input || saved.Model != input.Model || saved.Provider != input.Provider ||
			saved.Options != input.Options || saved.LocalProject != input.LocalProject || saved.Voice != input.Voice ||
			saved.ImproveDictation != input.ImproveDictation || saved.RetryOf != input.RetryOf ||
			saved.VoicePrepared != input.VoicePrepared || saved.VoiceContext != input.VoiceContext ||
			(input.VoicePrepared && saved.CorrectedTranscript != input.CorrectedTranscript) {
			return models.Run{}, ErrIdempotencyConflict
		}
		return saved, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return models.Run{}, err
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM runs WHERE chat_id = ? AND user_id = ? AND status IN ('pending','running','unknown'))", input.ChatID, userID).Scan(&busy); err != nil {
		return models.Run{}, err
	}
	if busy {
		return models.Run{}, ErrWorkspaceBusy
	}
	queued, err := u.store.Runs.Get_QueuedCount(ctx, tx, u.workspaceIDsJSON)
	if err != nil {
		return models.Run{}, err
	}
	if queued >= u.maxQueued {
		return models.Run{}, ErrQueueFull
	}
	saved, err = u.store.Runs.Create_Run(ctx, tx, input, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return models.Run{}, ErrIdempotencyConflict
	}
	if err != nil {
		return models.Run{}, err
	}
	if err := u.store.Events.Create_EventTx(ctx, tx, saved.ID, "run.queued", json.RawMessage(`{"status":"pending"}`)); err != nil {
		return models.Run{}, err
	}
	if err := u.store.Events.Create_AuditTx(ctx, tx, userID, "run.queued", saved.ID); err != nil {
		return models.Run{}, err
	}
	return saved, u.commitChange(tx)
}

func (u *RunUseCase) Stop_Run(ctx context.Context, id, userID string) error {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	changed, err := u.store.Runs.Update_StopRequested(ctx, tx, id, userID)
	if err != nil {
		return err
	}
	if changed {
		if err := u.store.Events.Create_AuditTx(ctx, tx, userID, "run.stop_requested", id); err != nil {
			return err
		}
	}
	return u.commitChange(tx)
}

func (u *RunUseCase) Mark_RunUnknown(ctx context.Context, id, code string) error {
	return u.Mark_RunUnknownState(ctx, id, code, false)
}

func (u *RunUseCase) Mark_RunUnknownState(ctx context.Context, id, code string, confirmed bool) error {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	changed, err := u.store.Runs.Update_RunUnknownState(ctx, tx, id, confirmed)
	if err != nil {
		return err
	}
	if changed {
		payload, _ := json.Marshal(map[string]any{"status": "unknown", "error": code, "resolution_available": confirmed})
		if err := u.store.Events.Create_EventTx(ctx, tx, id, "run.unknown", payload); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (u *RunUseCase) Settle_Run(ctx context.Context, id, status, output, message string, usage json.RawMessage) error {
	return u.settleRun(ctx, id, status, output, message, usage, false, "")
}

func (u *RunUseCase) PrepareRun(ctx context.Context, id, handoff, transcript string) error {
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	update, err := tx.ExecContext(ctx, `UPDATE runs SET qwen_context = ?, corrected_transcript = ?
		WHERE id = ? AND status = 'pending' AND stop_requested = 0 AND qwen_context IS NULL`, handoff, transcript, id)
	if err != nil {
		return err
	}
	count, err := update.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	if err := u.transcriptEvent(ctx, tx, id, transcript); err != nil {
		return err
	}
	return tx.Commit()
}

func (u *RunUseCase) CompleteLocalReply(ctx context.Context, id, output, transcript string) error {
	return u.settleRun(ctx, id, "completed", output, "", nil, true, transcript)
}

func (u *RunUseCase) transcriptEvent(ctx context.Context, tx *sql.Tx, id, transcript string) error {
	if transcript == "" {
		return nil
	}
	payload, _ := json.Marshal(map[string]string{"text": transcript})
	return u.store.Events.Create_EventTx(ctx, tx, id, "run.transcript", payload)
}

func (u *RunUseCase) settleRun(ctx context.Context, id, status, output, message string, usage json.RawMessage, local bool, transcript string) error {
	payload, err := json.Marshal(struct {
		Status string          `json:"status"`
		Output string          `json:"output,omitempty"`
		Error  string          `json:"error,omitempty"`
		Usage  json.RawMessage `json:"usage,omitempty"`
	}{status, output, message, usage})
	if err != nil {
		return err
	}
	tx, err := u.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if local {
		var eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM runs
			WHERE id = ? AND status = 'pending' AND stop_requested = 0 AND qwen_context IS NULL)`, id).Scan(&eligible); err != nil || !eligible {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE runs SET local_reply = 1, corrected_transcript = ? WHERE id = ?", transcript, id); err != nil {
			return err
		}
		if err := u.transcriptEvent(ctx, tx, id, transcript); err != nil {
			return err
		}
	}
	if err := u.store.Runs.Update_RunTerminal(ctx, tx, id, status, output, usage); err != nil {
		return err
	}
	if u.MetadataEnabled && status == "completed" && strings.TrimSpace(output) != "" {
		_, err := tx.ExecContext(ctx, `UPDATE runs AS r SET assistant_metadata = 'pending'
			WHERE id = ? AND assistant_metadata = '' AND EXISTS (
				SELECT 1 FROM chats c WHERE c.id = r.chat_id AND c.parent_chat_id IS NULL
					AND (c.auto_title = 1 OR r.work_mode = 1))
			AND (SELECT count(*) FROM runs WHERE assistant_metadata = 'pending') < 8
			AND (SELECT count(*) FROM runs WHERE assistant_metadata = 'pending' AND user_id = r.user_id) < 2`, id)
		if err != nil {
			return err
		}
	}
	if err := u.store.Events.Create_EventTx(ctx, tx, id, "run."+status, payload); err != nil {
		return err
	}
	return tx.Commit()
}
