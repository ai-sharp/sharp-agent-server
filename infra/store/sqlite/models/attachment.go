package models

type Attachment struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Bytes int64  `json:"size_bytes"`
	Path  string `json:"workspace_path"`
}
