package usecase

import (
	"database/sql"
	"encoding/json"

	"sharp-agent-server/infra/store/sqlite/store"
)

type UseCase struct {
	Runs *RunUseCase
}

func NewUseCase(db *sql.DB, storage store.Storage, maxQueued int, workspaceIDs []string) UseCase {
	workspaceIDsJSON, _ := json.Marshal(workspaceIDs)
	return UseCase{
		Runs: &RunUseCase{
			db: db, store: storage, maxQueued: maxQueued, workspaceIDsJSON: string(workspaceIDsJSON),
			changes: make(chan struct{}, 1),
		},
	}
}
