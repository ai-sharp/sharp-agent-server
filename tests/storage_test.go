package tests

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"sharp-agent-server/infra/store/sqlite"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
	"sharp-agent-server/infra/store/sqlite/usecase"
)

func TestSQLiteRunTransactionsAndRestart(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, ctx, nil)
	user := f.addUser(t, ctx, "alice", "fixture-long-password", "test")
	chat := models.Chat{ID: uuid.NewString(), Workspace: user.Workspace, Title: "Stored chat"}

	conn, err := f.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var journal string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal mode = %q, err = %v", journal, err)
	}
	if _, err := f.store.Chats.Create_Chat(ctx, chat, uuid.NewString()); err == nil {
		t.Fatal("foreign key accepted a chat without a user on a second connection")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Chats.Create_Chat(ctx, chat, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, `CREATE TRIGGER reject_audit BEFORE INSERT ON audit
		BEGIN SELECT RAISE(ABORT, 'fixture rejected audit'); END`); err != nil {
		t.Fatal(err)
	}
	run := models.Run{ID: uuid.NewString(), ChatID: chat.ID, Workspace: user.Workspace, Input: "hello"}
	if _, err := f.actions.Runs.Create_Run(ctx, run, user.ID); err == nil {
		t.Fatal("audit failure should abort run creation")
	}
	if _, err := f.db.ExecContext(ctx, "DROP TRIGGER reject_audit"); err != nil {
		t.Fatal(err)
	}

	sameRun := run
	differentRun := run
	differentRun.ID = uuid.NewString()
	start := make(chan struct{})
	results := make(chan error, 3)
	for _, input := range []models.Run{run, sameRun, differentRun} {
		go func() {
			<-start
			_, err := f.actions.Runs.Create_Run(ctx, input, user.ID)
			results <- err
		}()
	}
	close(start)
	succeeded, busy := 0, 0
	for range 3 {
		switch err := <-results; {
		case err == nil:
			succeeded++
		case errors.Is(err, usecase.ErrWorkspaceBusy):
			busy++
		default:
			t.Fatal(err)
		}
	}
	// The duplicate succeeds only if its ID was the one that acquired the workspace.
	if succeeded < 1 || succeeded > 2 || succeeded+busy != 3 {
		t.Fatalf("succeeded = %d, busy = %d", succeeded, busy)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sqlite.New(ctx, f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	runs, err := store.NewStorage(reopened).Runs.Get_RunsByChat(ctx, chat.ID, user.ID, 0)
	if err != nil || len(runs) != 1 || runs[0].Input != run.Input {
		t.Fatalf("persisted runs = %+v, err = %v", runs, err)
	}
	for _, query := range []string{"SELECT count(*) FROM events", "SELECT count(*) FROM audit", "SELECT count(*) FROM schema_versions WHERE version = 2"} {
		var count int
		if err := reopened.QueryRowContext(ctx, query).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s = %d, err = %v", query, count, err)
		}
	}
}
