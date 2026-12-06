package models

import "encoding/json"

type User struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	Workspace string `json:"workspace_id"`
}

type Profile struct {
	User           User            `json:"user"`
	Settings       json.RawMessage `json:"settings"`
	WorkspaceTitle string          `json:"workspace_title"`
	Audio          map[string]bool `json:"audio"`
	WorkspaceFiles bool            `json:"workspace_files"`
	ProviderSetup  bool            `json:"provider_setup"`
	LocalProject   bool            `json:"local_project"`
}

type Preferences struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Language string `json:"language,omitempty"`
}
