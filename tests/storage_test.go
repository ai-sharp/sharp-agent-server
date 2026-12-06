package tests

import (
	"context"
	"encoding/json"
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

func TestAttachmentQuotaIsAtomic(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, ctx, nil)
	user := f.addUser(t, ctx, "quota-user", "fixture-password", "test")
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- f.store.Files.Create_AttachmentWithQuota(ctx, user,
				models.Attachment{ID: uuid.NewString(), Name: "small.txt", Bytes: 6}, 10)
		}()
	}
	close(start)
	accepted, rejected := 0, 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			accepted++
		case errors.Is(err, store.ErrAttachmentQuota):
			rejected++
		default:
			t.Fatal(err)
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("quota race: accepted=%d rejected=%d", accepted, rejected)
	}
	if err := f.store.Files.Check_AttachmentQuota(ctx, user.ID, 5, 10); !errors.Is(err, store.ErrAttachmentQuota) {
		t.Fatalf("quota preflight = %v", err)
	}
}

func TestHermesEventCursorAndConfirmedUnknownAreDurable(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, ctx, nil)
	user := f.addUser(t, ctx, "event-user", "fixture-password", "test")
	chat, err := f.store.Chats.Create_Chat(ctx, models.Chat{ID: uuid.NewString(), Workspace: user.Workspace, Title: "Cursor"}, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.actions.Runs.Create_Run(ctx, models.Run{ID: uuid.NewString(), ChatID: chat.ID, Input: "original"}, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	seq := int64(0)
	for range 2 {
		if err := f.store.Events.Create_HermesEvent(ctx, run.ID, "message.delta", json.RawMessage(`{"delta":"word"}`), &seq); err != nil {
			t.Fatal(err)
		}
	}
	if cursor, err := f.store.Events.Get_HermesCursor(ctx, run.ID); err != nil || cursor != 0 {
		t.Fatalf("cursor=%d err=%v", cursor, err)
	}
	var count int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE run_id = ? AND hermes_seq = 0", run.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate upstream events: count=%d err=%v", count, err)
	}
	if err := f.actions.Runs.Mark_RunUnknownState(ctx, run.ID, "execution_uncertain", true); err != nil {
		t.Fatal(err)
	}
	queue, err := f.store.Runs.Get_DispatchQueue(ctx)
	if err != nil || len(queue) != 1 || !queue[0].ConfirmedUnknown {
		t.Fatalf("confirmed unknown was not persisted: %+v %v", queue, err)
	}
	if err := f.actions.Runs.Mark_RunUnknown(ctx, run.ID, "hermes_run_missing"); err != nil {
		t.Fatal(err)
	}
	queue, err = f.store.Runs.Get_DispatchQueue(ctx)
	if err != nil || len(queue) != 1 || queue[0].ConfirmedUnknown {
		t.Fatalf("missing receipt must reserve the global slot: %+v %v", queue, err)
	}
}
