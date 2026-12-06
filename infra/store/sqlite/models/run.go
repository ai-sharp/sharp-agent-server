package models

import (
	"encoding/json"
	"time"
)

type ModelOptions struct {
	Effort string `json:"reasoning_effort,omitempty"`
	Fast   bool   `json:"fast,omitempty"`
}

type Run struct {
	ID                  string          `json:"id"`
	ChatID              string          `json:"chat_id"`
	Workspace           string          `json:"workspace_id"`
	Input               string          `json:"input"`
	Model               string          `json:"model,omitempty"`
	Provider            string          `json:"provider,omitempty"`
	Status              string          `json:"status"`
	HermesID            string          `json:"-"`
	Stop                bool            `json:"stop_requested"`
	Output              string          `json:"output,omitempty"`
	Usage               json.RawMessage `json:"usage,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`
	WorkMode            bool            `json:"-"`
	Options             ModelOptions    `json:"-"`
	LocalProject        bool            `json:"-"`
	Voice               bool            `json:"voice,omitempty"`
	ImproveDictation    bool            `json:"-"`
	CorrectedTranscript string          `json:"corrected_transcript,omitempty"`
	VoicePrepared       bool            `json:"-"`
	VoiceContext        string          `json:"-"`
	QwenContext         *string         `json:"-"`
	LocalReply          bool            `json:"local_reply,omitempty"`
	RetryOf             string          `json:"-"`
	MetadataPending     bool            `json:"metadata_pending,omitempty"`
	MetadataReady       bool            `json:"metadata_ready,omitempty"`
	NextActions         []string        `json:"next_actions,omitempty"`
}

type Event struct {
	Seq  int64
	Kind string
	Data json.RawMessage
}

type DispatchRun struct {
	ID        string
	Workspace string
	Status    string
	Stop      bool
	Prepared         bool
	ConfirmedUnknown bool
}

type ConversationTurn struct {
	Input  string `json:"user"`
	Output string `json:"assistant"`
	Local  bool   `json:"-"`
}
