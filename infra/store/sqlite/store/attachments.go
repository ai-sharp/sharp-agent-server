package store

import (
	"context"
	"database/sql"

	"sharp-agent-server/infra/store/sqlite/models"
)

type FileStore struct {
	db *sql.DB
}

func (s *FileStore) Create_Attachment(ctx context.Context, user models.User, file models.Attachment) error {
	query := `
		INSERT INTO attachments (id, user_id, workspace_id, name, size_bytes)
		VALUES (?, ?, ?, ?, ?)
	`
	_, err := s.db.ExecContext(ctx, query, file.ID, user.ID, user.Workspace, file.Name, file.Bytes)
	return err
}

func (s *FileStore) Get_AttachmentName(ctx context.Context, id, userID string) (string, error) {
	query := `SELECT name FROM attachments WHERE id = ? AND user_id = ?`
	var name string
	err := s.db.QueryRowContext(ctx, query, id, userID).Scan(&name)
	return name, err
}
