package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"sharp-agent-server/infra/store/sqlite/models"
)

type UserStore struct {
	db *sql.DB
}

func (s *UserStore) Create_User(ctx context.Context, user models.User, hash string) error {
	query := `
		INSERT INTO app_users (id, username, password_hash, workspace_id)
		VALUES (?, ?, ?, ?)
	`
	_, err := s.db.ExecContext(ctx, query, user.ID, user.Username, hash, user.Workspace)
	return err
}

func (s *UserStore) Register(ctx context.Context, tx *sql.Tx, user *models.User, workspaces []string, hash string, digest []byte, expires time.Time) (bool, error) {
	candidates, err := json.Marshal(workspaces)
	if err != nil {
		return false, err
	}
	query := `
		INSERT INTO app_users (id, username, password_hash, workspace_id)
		SELECT ?, ?, ?, workspace.id
		FROM json_each(?) AS candidate
		JOIN workspaces AS workspace ON workspace.id = candidate.value
		WHERE NOT EXISTS (SELECT 1 FROM app_users WHERE workspace_id = workspace.id)
		ORDER BY candidate.key
		LIMIT 1
		ON CONFLICT DO NOTHING
		RETURNING workspace_id
	`
	err = tx.QueryRowContext(ctx, query, user.ID, user.Username, hash, string(candidates)).Scan(&user.Workspace)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO access_tokens (digest, user_id, expires_at) VALUES (?, ?, ?)`, digest, user.ID, expires.UnixMilli())
	return true, err
}

func (s *UserStore) Get_UserByUsername(ctx context.Context, username string) (models.User, string, error) {
	query := `
		SELECT id, username, workspace_id, password_hash
		FROM app_users
		WHERE username = ?
	`
	var user models.User
	var hash string
	err := s.db.QueryRowContext(ctx, query, username).Scan(&user.ID, &user.Username, &user.Workspace, &hash)
	return user, hash, err
}

func (s *UserStore) Get_UserByToken(ctx context.Context, digest []byte, now time.Time) (models.User, error) {
	query := `
		SELECT u.id, u.username, u.workspace_id
		FROM access_tokens t
		JOIN app_users u ON u.id = t.user_id
		WHERE t.digest = ? AND t.expires_at > ?
	`
	var user models.User
	err := s.db.QueryRowContext(ctx, query, digest, now.UnixMilli()).Scan(&user.ID, &user.Username, &user.Workspace)
	return user, err
}

func (s *UserStore) Get_Profile(ctx context.Context, user models.User) (models.Profile, error) {
	query := `
		SELECT u.settings, w.title
		FROM app_users u
		JOIN workspaces w ON w.id = u.workspace_id
		WHERE u.id = ?
	`
	profile := models.Profile{User: user}
	var settings []byte
	err := s.db.QueryRowContext(ctx, query, user.ID).Scan(&settings, &profile.WorkspaceTitle)
	profile.Settings = settings
	return profile, err
}

func (s *UserStore) Update_Settings(ctx context.Context, id string, preferences models.Preferences) error {
	settings, err := json.Marshal(preferences)
	if err != nil {
		return err
	}
	query := `UPDATE app_users SET settings = ? WHERE id = ?`
	_, err = s.db.ExecContext(ctx, query, string(settings), id)
	return err
}

func (s *UserStore) Create_Token(ctx context.Context, digest []byte, id string, expires time.Time) error {
	query := `INSERT INTO access_tokens (digest, user_id, expires_at) VALUES (?, ?, ?)`
	_, err := s.db.ExecContext(ctx, query, digest, id, expires.UnixMilli())
	return err
}

func (s *UserStore) Delete_Token(ctx context.Context, digest []byte) error {
	query := `DELETE FROM access_tokens WHERE digest = ?`
	_, err := s.db.ExecContext(ctx, query, digest)
	return err
}

func (s *UserStore) Delete_ExpiredTokens(ctx context.Context, now time.Time) error {
	query := `DELETE FROM access_tokens WHERE expires_at <= ?`
	_, err := s.db.ExecContext(ctx, query, now.UnixMilli())
	return err
}

type WorkspaceStore struct {
	db *sql.DB
}

func (s *WorkspaceStore) Upsert_Workspace(ctx context.Context, id, title string) error {
	query := `
		INSERT INTO workspaces (id, title) VALUES (?, ?)
		ON CONFLICT (id) DO UPDATE SET title = excluded.title
	`
	_, err := s.db.ExecContext(ctx, query, id, title)
	return err
}
