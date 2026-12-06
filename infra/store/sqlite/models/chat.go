package models

import (
	"encoding/json"
	"time"
)

type Chat struct {
	ID         string          `json:"id"`
	Workspace  string          `json:"workspace_id"`
	Title      string          `json:"title"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Temporary  bool            `json:"temporary"`
	WorkMode   bool            `json:"work_mode"`
	ParentChat string          `json:"parent_chat_id,omitempty"`
	AutoTitle  bool            `json:"-"`
	Settings   json.RawMessage `json:"settings"`
}
