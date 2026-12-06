package store

import (
	"context"
	"database/sql"
	"errors"

	"sharp-agent-server/infra/store/sqlite/models"
)

var ErrAttachmentQuota = errors.New("attachment_quota_exceeded")

const maxAttachmentsPerUser = 2048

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

// Check_AttachmentQuota avoids unnecessary uploads. The final INSERT repeats
// the same condition atomically, so concurrent requests cannot exceed it.
func (s *FileStore) Check_AttachmentQuota(ctx context.Context, userID string, bytes, quota int64) error {
	var allowed bool
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(size_bytes), 0) + ? <= ? AND count(*) < ?
		FROM attachments WHERE user_id = ?`, bytes, quota, maxAttachmentsPerUser, userID).Scan(&allowed)
	if err == nil && !allowed {
		return ErrAttachmentQuota
	}
	return err
}

func (s *FileStore) Create_AttachmentWithQuota(ctx context.Context, user models.User, file models.Attachment, quota int64) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO attachments (id, user_id, workspace_id, name, size_bytes)
		SELECT ?, ?, ?, ?, ? WHERE
		(SELECT coalesce(sum(size_bytes), 0) + ? <= ? AND count(*) < ?
		 FROM attachments WHERE user_id = ?)`, file.ID, user.ID, user.Workspace, file.Name, file.Bytes,
		file.Bytes, quota, maxAttachmentsPerUser, user.ID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return ErrAttachmentQuota
	}
	return err
}

func (s *FileStore) Get_AttachmentName(ctx context.Context, id, userID string) (string, error) {
	query := `SELECT name FROM attachments WHERE id = ? AND user_id = ?`
	var name string
	err := s.db.QueryRowContext(ctx, query, id, userID).Scan(&name)
	return name, err
}
