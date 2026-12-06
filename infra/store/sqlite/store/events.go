package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"sharp-agent-server/infra/store/sqlite/models"
)

type EventStore struct {
	db *sql.DB
}

type eventWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *EventStore) Create_Event(ctx context.Context, runID, kind string, data json.RawMessage) error {
	return insertEvent(ctx, s.db, runID, kind, data)
}

// Create_HermesEvent keeps the upstream sequence separate from the public SQLite SSE cursor.
func (s *EventStore) Create_HermesEvent(ctx context.Context, runID, kind string, data json.RawMessage, seq *int64) error {
	if seq == nil {
		return s.Create_Event(ctx, runID, kind, data)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO events (run_id, kind, data, hermes_seq)
		VALUES (?, ?, json(?), ?) ON CONFLICT DO NOTHING`, runID, kind, string(data), *seq)
	return err
}

func (s *EventStore) Get_HermesCursor(ctx context.Context, runID string) (int64, error) {
	var cursor int64
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(max(hermes_seq), -1) FROM events WHERE run_id = ?`, runID).Scan(&cursor)
	return cursor, err
}

func (s *EventStore) Create_EventTx(ctx context.Context, tx *sql.Tx, runID, kind string, data json.RawMessage) error {
	return insertEvent(ctx, tx, runID, kind, data)
}

func insertEvent(ctx context.Context, db eventWriter, runID, kind string, data json.RawMessage) error {
	query := `INSERT INTO events (run_id, kind, data) VALUES (?, ?, json(?))`
	_, err := db.ExecContext(ctx, query, runID, kind, string(data))
	return err
}

func (s *EventStore) Get_EventsAfter(ctx context.Context, id string, after int64) ([]models.Event, error) {
	query := `
		SELECT seq, kind, data FROM events
		WHERE run_id = ? AND seq > ?
		ORDER BY seq
		LIMIT 200
	`
	rows, err := s.db.QueryContext(ctx, query, id, after)
	if err != nil {
		return nil, err
	}

	return collectRows(rows, func(row scanner) (models.Event, error) {
		var event models.Event
		var data []byte
		err := row.Scan(&event.Seq, &event.Kind, &data)
		event.Data = data
		return event, err
	})
}

func (s *EventStore) Is_StreamDone(ctx context.Context, id string, after int64) (bool, error) {
	query := `
		SELECT NOT (` + activeRuns + `) AND NOT EXISTS (
			SELECT 1 FROM events WHERE run_id = ?1 AND seq > ?2
		)
		FROM runs
		WHERE id = ?1
	`
	var done bool
	err := s.db.QueryRowContext(ctx, query, id, after).Scan(&done)
	return done, err
}

func (s *EventStore) Create_Audit(ctx context.Context, userID, action, resourceID string) error {
	return insertAudit(ctx, s.db, userID, action, resourceID)
}

func (s *EventStore) Create_AuditTx(ctx context.Context, tx *sql.Tx, userID, action, resourceID string) error {
	return insertAudit(ctx, tx, userID, action, resourceID)
}

func insertAudit(ctx context.Context, db eventWriter, userID, action, resourceID string) error {
	query := `INSERT INTO audit (user_id, action, resource_id) VALUES (?, ?, ?)`
	_, err := db.ExecContext(ctx, query, userID, action, resourceID)
	return err
}
