package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"sharp-agent-server/infra/store/sqlite/models"
)

const runColumns = `id, chat_id, workspace_id, input, model, provider, status, coalesce(hermes_run_id, ''), stop_requested, output, usage, created_at, updated_at, work_mode, reasoning_effort, fast, local_project, assistant_metadata, voice, improve_dictation, qwen_context, local_reply, retry_of, corrected_transcript, voice_prepared, voice_context`
const activeRuns = `status IN ('pending', 'running', 'unknown')`

type RunStore struct {
	db *sql.DB
}

func scanRun(row scanner) (models.Run, error) {
	var run models.Run
	var created, updated int64
	var usage []byte
	var metadata string
	err := row.Scan(&run.ID, &run.ChatID, &run.Workspace, &run.Input, &run.Model, &run.Provider,
		&run.Status, &run.HermesID, &run.Stop, &run.Output, &usage, &created, &updated, &run.WorkMode, &run.Options.Effort, &run.Options.Fast, &run.LocalProject, &metadata,
		&run.Voice, &run.ImproveDictation, &run.QwenContext, &run.LocalReply, &run.RetryOf, &run.CorrectedTranscript, &run.VoicePrepared, &run.VoiceContext)
	run.CreatedAt = time.UnixMilli(created).UTC()
	run.UpdatedAt = time.UnixMilli(updated).UTC()
	run.Usage = usage
	if metadata == "pending" {
		run.MetadataPending = true
	} else if metadata != "" && err == nil {
		run.MetadataReady = true
		err = json.Unmarshal([]byte(metadata), &run.NextActions)
	}
	return run, err
}

func (s *RunStore) Create_Run(ctx context.Context, tx *sql.Tx, run models.Run, userID string) (models.Run, error) {
	query := `
		INSERT INTO runs (id, chat_id, user_id, workspace_id, input, model, provider, work_mode, reasoning_effort, fast, local_project, voice, improve_dictation, retry_of, corrected_transcript, voice_prepared, voice_context)
		SELECT ?, id, user_id, workspace_id, ?, ?, ?, work_mode, ?, ?, ?, ?, ?, ?, ?, ?, ? FROM chats WHERE id = ? AND user_id = ?
		ON CONFLICT (id) DO NOTHING
		RETURNING ` + runColumns
	return scanRun(tx.QueryRowContext(ctx, query, run.ID, run.Input, run.Model, run.Provider, run.Options.Effort, run.Options.Fast, run.LocalProject,
		run.Voice, run.ImproveDictation, run.RetryOf, run.CorrectedTranscript, run.VoicePrepared, run.VoiceContext, run.ChatID, userID))
}

func (s *RunStore) Get_RunByUser(ctx context.Context, id, userID string) (models.Run, error) {
	query := `SELECT ` + runColumns + ` FROM runs WHERE id = ? AND user_id = ?`
	return scanRun(s.db.QueryRowContext(ctx, query, id, userID))
}

func (s *RunStore) Get_RunForReplay(ctx context.Context, tx *sql.Tx, id, userID string) (models.Run, error) {
	query := `SELECT ` + runColumns + ` FROM runs WHERE id = ? AND user_id = ?`
	return scanRun(tx.QueryRowContext(ctx, query, id, userID))
}

func (s *RunStore) Get_RunsByChat(ctx context.Context, chatID, userID string, offset int) ([]models.Run, error) {
	query := `
		SELECT ` + runColumns + `
		FROM runs
		WHERE chat_id = ? AND user_id = ?
		ORDER BY created_at DESC, id DESC
		LIMIT 100 OFFSET ?
	`
	rows, err := s.db.QueryContext(ctx, query, chatID, userID, offset)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, scanRun)
}

func (s *RunStore) Get_DispatchQueue(ctx context.Context) ([]models.DispatchRun, error) {
	query := `
		SELECT id, workspace_id, status, stop_requested, qwen_context IS NOT NULL, unknown_confirmed
		FROM runs WHERE ` + activeRuns + ` ORDER BY rowid
	`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(row scanner) (models.DispatchRun, error) {
		var run models.DispatchRun
		err := row.Scan(&run.ID, &run.Workspace, &run.Status, &run.Stop, &run.Prepared, &run.ConfirmedUnknown)
		return run, err
	})
}

func (s *RunStore) RecentConversation(ctx context.Context, id string) ([]models.ConversationTurn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT substr(p.input, 1, 420), substr(p.output, 1, 520), p.local_reply
		FROM runs r JOIN runs p ON p.chat_id = r.chat_id AND p.user_id = r.user_id AND p.workspace_id = r.workspace_id
		WHERE r.id = ? AND p.rowid < r.rowid AND p.status = 'completed' AND p.id != r.retry_of
		ORDER BY p.rowid DESC LIMIT 3`, id)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, func(row scanner) (models.ConversationTurn, error) {
		var turn models.ConversationTurn
		err := row.Scan(&turn.Input, &turn.Output, &turn.Local)
		return turn, err
	})
}

func (s *RunStore) Get_DispatchRun(ctx context.Context, id string) (models.Run, error) {
	query := `SELECT ` + runColumns + ` FROM runs WHERE id = ? AND ` + activeRuns
	return scanRun(s.db.QueryRowContext(ctx, query, id))
}

func (s *RunStore) Get_QueuedCount(ctx context.Context, tx *sql.Tx, workspaceIDsJSON string) (int, error) {
	query := `
		SELECT count(*) FROM runs
		WHERE ` + activeRuns + ` AND status = 'pending' AND stop_requested = 0
		AND workspace_id IN (SELECT value FROM json_each(?))
	`
	var count int
	err := tx.QueryRowContext(ctx, query, workspaceIDsJSON).Scan(&count)
	return count, err
}

func (s *RunStore) Has_ActiveRun(ctx context.Context, tx *sql.Tx, workspaceID string) (bool, error) {
	query := `SELECT EXISTS (SELECT 1 FROM runs WHERE workspace_id = ? AND ` + activeRuns + `)`
	var exists bool
	err := tx.QueryRowContext(ctx, query, workspaceID).Scan(&exists)
	return exists, err
}

func (s *RunStore) Update_RunDispatching(ctx context.Context, id string) (bool, error) {
	query := `
		UPDATE runs SET status = 'running', updated_at = ?
		WHERE id = ? AND status = 'pending' AND stop_requested = 0
	`
	result, err := s.db.ExecContext(ctx, query, time.Now().UnixMilli(), id)
	return rowsChanged(result, err)
}

func (s *RunStore) Update_RunReceipt(ctx context.Context, id, hermesID string) error {
	query := `UPDATE runs SET hermes_run_id = ?, status = 'running', unknown_confirmed = 0, updated_at = ?
		WHERE id = ? AND status IN ('running','unknown')`
	_, err := s.db.ExecContext(ctx, query, hermesID, time.Now().UnixMilli(), id)
	return err
}

func (s *RunStore) Get_StopRequested(ctx context.Context, id string) (bool, error) {
	query := `SELECT stop_requested FROM runs WHERE id = ?`
	var stop bool
	err := s.db.QueryRowContext(ctx, query, id).Scan(&stop)
	return stop, err
}

func (s *RunStore) Update_StopRequested(ctx context.Context, tx *sql.Tx, id, userID string) (bool, error) {
	query := `
		UPDATE runs SET stop_requested = 1
		WHERE id = ? AND user_id = ? AND status IN ('pending', 'running') AND stop_requested = 0
	`
	result, err := tx.ExecContext(ctx, query, id, userID)
	return rowsChanged(result, err)
}

func (s *RunStore) Update_RunUnknown(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	return s.Update_RunUnknownState(ctx, tx, id, false)
}

func (s *RunStore) Update_RunUnknownState(ctx context.Context, tx *sql.Tx, id string, confirmed bool) (bool, error) {
	query := `
		UPDATE runs SET status = 'unknown', unknown_confirmed = ?, updated_at = ?
		WHERE id = ? AND status IN ('pending', 'running', 'unknown')
		AND (status != 'unknown' OR unknown_confirmed != ?)
	`
	result, err := tx.ExecContext(ctx, query, confirmed, time.Now().UnixMilli(), id, confirmed)
	return rowsChanged(result, err)
}

func (s *RunStore) Update_RunTerminal(ctx context.Context, tx *sql.Tx, id, status, output string, usage json.RawMessage) error {
	query := `UPDATE runs SET status = ?, output = ?, usage = ?, unknown_confirmed = 0, updated_at = ? WHERE id = ?`
	var usageValue any
	if len(usage) != 0 {
		usageValue = string(usage)
	}
	_, err := tx.ExecContext(ctx, query, status, output, usageValue, time.Now().UnixMilli(), id)
	return err
}

func rowsChanged(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}
