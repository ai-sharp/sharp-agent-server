package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"sharp-agent-server/config"
	"sharp-agent-server/infra/store/sqlite/models"
)

func TestRecoverRunWithoutSubmittingItAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	existingID, absentID := uuid.NewString(), uuid.NewString()
	var starts atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/run-receipt":
			switch r.Header.Get("Idempotency-Key") {
			case existingID:
				fmt.Fprint(w, `{"run_id":"run_original"}`)
			case absentID:
				fmt.Fprint(w, `{"status":"closed"}`)
			default:
				t.Error("recovery used a different key")
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/v1/runs/run_original/events":
			w.Header().Set("Content-Type", "text/event-stream")
		case "/v1/runs/run_original":
			fmt.Fprint(w, `{"run_id":"run_original","status":"completed","output":"Original result"}`)
		case "/v1/runs":
			starts.Add(1)
			w.WriteHeader(http.StatusConflict)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gateway.Close()
	f := newFixture(t, ctx, []config.Workspace{{ID: "test", Title: "Test", Origin: gateway.URL, Key: "test"}})
	user := f.addUser(t, ctx, "recovery-user", "fixture-password", "test")
	chat, err := f.store.Chats.Create_Chat(ctx, models.Chat{ID: uuid.NewString(), Workspace: user.Workspace, Title: "Recovery"}, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	create := func(id string) {
		t.Helper()
		if _, err := f.actions.Runs.Create_Run(ctx, models.Run{ID: id, ChatID: chat.ID, Input: "original request"}, user.ID); err != nil {
			t.Fatal(err)
		}
	}
	await := func(id, status string) models.Run {
		t.Helper()
		for ctx.Err() == nil {
			run, err := f.store.Runs.Get_RunByUser(ctx, id, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Status == status {
				return run
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("run did not reach %s", status)
		return models.Run{}
	}
	create(existingID)
	if err := f.actions.Runs.Mark_RunUnknown(ctx, existingID, "admission_conflict"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.worker.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	run := await(existingID, "completed")
	if run.Output != "Original result" || run.HermesID != "run_original" || starts.Load() != 0 {
		t.Fatal("recovery lost the original result or dispatched a second run")
	}
	create(absentID)
	await(absentID, "interrupted")
	if starts.Load() != 1 {
		t.Fatal("a conflicting execution was submitted more than once")
	}
	create(uuid.NewString())
}
