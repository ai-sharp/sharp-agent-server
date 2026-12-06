package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"sharp-agent-server/infra/store/sqlite/models"
)

type Storage struct {
	Users interface {
		Create_User(context.Context, models.User, string) error
		Register(context.Context, *sql.Tx, *models.User, []string, string, []byte, time.Time) (bool, error)
		Get_UserByUsername(context.Context, string) (models.User, string, error)
		Get_UserByToken(context.Context, []byte, time.Time) (models.User, error)
		Get_Profile(context.Context, models.User) (models.Profile, error)
		Update_Settings(context.Context, string, models.Preferences) error
		Create_Token(context.Context, []byte, string, time.Time) error
		Delete_Token(context.Context, []byte) error
		Delete_ExpiredTokens(context.Context, time.Time) error
	}
	Chats interface {
		Create_Chat(context.Context, models.Chat, string) (models.Chat, error)
		Get_ChatsByUser(context.Context, string, string) ([]models.Chat, error)
		Get_Chat(context.Context, string, string) (models.Chat, error)
		Update_Chat(context.Context, string, string, *string, *bool, *bool) (models.Chat, error)
		Delete_Chat(context.Context, string, string) (bool, error)
		Has_Chat(context.Context, string, string) (bool, error)
	}
	Runs interface {
		Create_Run(context.Context, *sql.Tx, models.Run, string) (models.Run, error)
		Get_RunByUser(context.Context, string, string) (models.Run, error)
		Get_RunForReplay(context.Context, *sql.Tx, string, string) (models.Run, error)
		Get_RunsByChat(context.Context, string, string, int) ([]models.Run, error)
		Get_DispatchQueue(context.Context) ([]models.DispatchRun, error)
		Get_DispatchRun(context.Context, string) (models.Run, error)
		Get_QueuedCount(context.Context, *sql.Tx, string) (int, error)
		Has_ActiveRun(context.Context, *sql.Tx, string) (bool, error)
		Update_RunDispatching(context.Context, string) (bool, error)
		Update_RunReceipt(context.Context, string, string) error
		Get_StopRequested(context.Context, string) (bool, error)
		RecentConversation(context.Context, string) ([]models.ConversationTurn, error)
		Update_StopRequested(context.Context, *sql.Tx, string, string) (bool, error)
		Update_RunUnknown(context.Context, *sql.Tx, string) (bool, error)
		Update_RunUnknownState(context.Context, *sql.Tx, string, bool) (bool, error)
		Update_RunTerminal(context.Context, *sql.Tx, string, string, string, json.RawMessage) error
	}
	Events interface {
		Create_Event(context.Context, string, string, json.RawMessage) error
		Create_HermesEvent(context.Context, string, string, json.RawMessage, *int64) error
		Get_HermesCursor(context.Context, string) (int64, error)
		Create_EventTx(context.Context, *sql.Tx, string, string, json.RawMessage) error
		Get_EventsAfter(context.Context, string, int64) ([]models.Event, error)
		Is_StreamDone(context.Context, string, int64) (bool, error)
		Create_Audit(context.Context, string, string, string) error
		Create_AuditTx(context.Context, *sql.Tx, string, string, string) error
	}
	Files interface {
		Create_Attachment(context.Context, models.User, models.Attachment) error
		Create_AttachmentWithQuota(context.Context, models.User, models.Attachment, int64) error
		Check_AttachmentQuota(context.Context, string, int64, int64) error
		Get_AttachmentName(context.Context, string, string) (string, error)
	}
	Workspaces interface {
		Upsert_Workspace(context.Context, string, string) error
	}
}

func NewStorage(db *sql.DB) Storage {
	return Storage{
		Users: &UserStore{db: db}, Chats: &ChatStore{db: db}, Runs: &RunStore{db: db},
		Events: &EventStore{db: db}, Files: &FileStore{db: db}, Workspaces: &WorkspaceStore{db: db},
	}
}

type scanner interface {
	Scan(...any) error
}

func collectRows[T any](rows *sql.Rows, scan func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()

	result := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
