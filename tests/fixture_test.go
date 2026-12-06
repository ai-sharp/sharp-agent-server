package tests

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"sharp-agent-server/config"
	"sharp-agent-server/handler"
	"sharp-agent-server/handler/v1"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
	"sharp-agent-server/infra/store/sqlite/usecase"
	"sharp-agent-server/pkg/authtoken"
)

type fixture struct {
	db      *sql.DB
	path    string
	store   store.Storage
	actions usecase.UseCase
	worker  *hermes.Worker
	router  http.Handler
	base    *handler.BaseHandler
}

func newFixture(t *testing.T, ctx context.Context, spaces []config.Workspace) *fixture {
	t.Helper()
	return newFixtureWithLimits(t, ctx, spaces, config.LoadLimits{ConcurrentRuns: 2, QueuedRuns: 12, HTTPRequests: 48})
}

func newFixtureWithLimits(t *testing.T, ctx context.Context, spaces []config.Workspace, limits config.LoadLimits) *fixture {
	t.Helper()
	if len(spaces) == 0 {
		spaces = []config.Workspace{{ID: "test", Title: "Test", Origin: "http://127.0.0.1:8642", Key: "test"}}
	}

	path := filepath.Join(t.TempDir(), "local store.sqlite")
	db, err := sqlite.New(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	storage := store.NewStorage(db)
	workspaces, err := hermes.NewWorkspaces(ctx, spaces, storage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workspaces.Close)
	actions := usecase.NewUseCase(db, storage, limits.QueuedRuns, workspaces.IDs())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	base := &handler.BaseHandler{Db: db, Store: storage, UseCase: actions, Workspaces: workspaces, Log: log}
	base.WindowsKeys = make(map[string]string)
	for _, space := range spaces {
		base.WindowsKeys[space.ID] = space.Key
	}
	router := handler.NewRouter(base, limits.HTTPRequests)
	v1.RegisterRoutes(router, base)
	return &fixture{db, path, storage, actions, hermes.NewWorker(workspaces, storage, actions.Runs, path, log, limits.ConcurrentRuns), router, base}
}

func (f *fixture) addUser(t *testing.T, ctx context.Context, name, password, workspace string) models.User {
	t.Helper()
	hash, err := authtoken.NewPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	user := models.User{ID: uuid.NewString(), Username: name, Workspace: workspace}
	if err := f.store.Users.Create_User(ctx, user, hash); err != nil {
		t.Fatal(err)
	}
	return user
}
