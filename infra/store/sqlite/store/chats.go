package store

import (
	"context"
	"database/sql"
	"time"

	"sharp-agent-server/infra/store/sqlite/models"
)

type ChatStore struct {
	db *sql.DB
}

const chatColumns = `id, workspace_id, title, created_at, temporary, work_mode,
	coalesce((SELECT max(created_at) FROM runs WHERE chat_id = chats.id), created_at), coalesce(parent_chat_id, ''), settings`

func scanChat(row scanner) (models.Chat, error) {
	var chat models.Chat
	var created, updated int64
	var settings []byte
	err := row.Scan(&chat.ID, &chat.Workspace, &chat.Title, &created, &chat.Temporary, &chat.WorkMode, &updated, &chat.ParentChat, &settings)
	chat.Settings = settings
	chat.CreatedAt, chat.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return chat, err
}

func (s *ChatStore) Create_Chat(ctx context.Context, chat models.Chat, userID string) (models.Chat, error) {
	query := `
		INSERT INTO chats (id, user_id, workspace_id, title, temporary, work_mode, parent_chat_id, auto_title)
		SELECT ?, ?, ?, ?, ?, ?, nullif(?, ''), ?
		WHERE ? = '' OR EXISTS (SELECT 1 FROM chats WHERE id = ? AND user_id = ? AND workspace_id = ? AND parent_chat_id IS NULL)
		ON CONFLICT (id) DO UPDATE SET id = excluded.id WHERE user_id = excluded.user_id AND parent_chat_id IS excluded.parent_chat_id
		RETURNING ` + chatColumns
	return scanChat(s.db.QueryRowContext(ctx, query, chat.ID, userID, chat.Workspace, chat.Title, chat.Temporary, chat.WorkMode,
		chat.ParentChat, chat.AutoTitle, chat.ParentChat, chat.ParentChat, userID, chat.Workspace))
}

func (s *ChatStore) Get_ChatsByUser(ctx context.Context, userID, parent string) ([]models.Chat, error) {
	query := `
		SELECT ` + chatColumns + `
		FROM chats
		WHERE user_id = ? AND ((? = '' AND temporary = 0 AND parent_chat_id IS NULL
			AND EXISTS (SELECT 1 FROM runs WHERE chat_id = chats.id)) OR parent_chat_id = ?)
		ORDER BY 7 DESC, id DESC
	`
	rows, err := s.db.QueryContext(ctx, query, userID, parent, parent)
	if err != nil {
		return nil, err
	}

	return collectRows(rows, scanChat)
}

func (s *ChatStore) Get_Chat(ctx context.Context, id, userID string) (models.Chat, error) {
	return scanChat(s.db.QueryRowContext(ctx, `SELECT `+chatColumns+` FROM chats WHERE id = ? AND user_id = ?`, id, userID))
}

func (s *ChatStore) Update_Chat(ctx context.Context, id, userID string, title *string, temporary, workMode *bool) (models.Chat, error) {
	query := `UPDATE chats SET title = coalesce(?, title), temporary = coalesce(?, temporary), work_mode = coalesce(?, work_mode),
		auto_title = CASE WHEN ? IS NULL THEN auto_title ELSE 0 END
		WHERE id = ? AND user_id = ? RETURNING ` + chatColumns
	return scanChat(s.db.QueryRowContext(ctx, query, title, temporary, workMode, title, id, userID))
}

func (s *ChatStore) Delete_Chat(ctx context.Context, id, userID string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE (chat_id = ? OR chat_id IN (SELECT id FROM chats WHERE parent_chat_id = ?)) AND user_id = ? AND `+activeRuns+`)`, id, id, userID).Scan(&active); err != nil || active {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE (chat_id = ? OR chat_id IN (SELECT id FROM chats WHERE parent_chat_id = ?)) AND user_id = ?`, id, id, userID); err != nil {
		return false, err
	}
	changed, err := rowsChanged(tx.ExecContext(ctx, `DELETE FROM chats WHERE id = ? AND user_id = ?`, id, userID))
	if err != nil {
		return false, err
	}
	return changed, tx.Commit()
}

func (s *ChatStore) Has_Chat(ctx context.Context, chatID, userID string) (bool, error) {
	query := `SELECT EXISTS (SELECT 1 FROM chats WHERE id = ? AND user_id = ?)`
	var exists bool
	err := s.db.QueryRowContext(ctx, query, chatID, userID).Scan(&exists)
	return exists, err
}
