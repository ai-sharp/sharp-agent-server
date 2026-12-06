package tests

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"sharp-agent-server/config"
	"sharp-agent-server/handler"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/authtoken"
)

func TestRunQueueAdmissionAndOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started := make(chan string, 16)
	var finishFirst atomic.Bool
	var observedFirst atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.Split(r.URL.Path, "/")[1]
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
		case r.Method == http.MethodPost:
			started <- name
			fmt.Fprintf(w, `{"run_id":"run_%s","status":"running"}`, name)
		default:
			status := "completed"
			if name == "alpha" && !finishFirst.Load() {
				status = "running"
				observedFirst.Store(true)
			}
			fmt.Fprintf(w, `{"run_id":"run_%s","status":%q}`, name, status)
		}
	}))
	defer upstream.Close()

	spaces := []config.Workspace{}
	for _, id := range []string{"alpha", "bravo", "charlie", "delta"} {
		spaces = append(spaces, config.Workspace{ID: id, Title: id, Origin: upstream.URL + "/" + id, Key: id})
	}
	f := newFixtureWithLimits(t, ctx, spaces, config.LoadLimits{ConcurrentRuns: 1, QueuedRuns: 2, HTTPRequests: 8})
	type request struct{ token, chat, run, user string }
	jobs := map[string]request{}
	for _, space := range spaces {
		u := f.addUser(t, ctx, space.ID, "fixture-long-password", space.ID)
		chat, err := f.store.Chats.Create_Chat(ctx, models.Chat{ID: uuid.NewString(), Workspace: space.ID, Title: space.ID}, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		token, digest := authtoken.NewToken()
		if err := f.store.Users.Create_Token(ctx, digest, u.ID, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		jobs[space.ID] = request{token, chat.ID, uuid.NewString(), u.ID}
	}
	call := func(name string, stop bool, status int, errorCode string) {
		t.Helper()
		job := jobs[name]
		path := "/api/v1/chats/" + job.chat + "/runs"
		if stop {
			path = "/api/v1/runs/" + job.run + "/stop"
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(`{"input":"queued work"}`))
		r.Header.Set("Authorization", "Bearer "+job.token)
		r.Header.Set("Idempotency-Key", job.run)
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, r)
		if out.Code != status || !strings.Contains(out.Body.String(), errorCode) {
			t.Fatalf("%s: status=%d, body=%s", name, out.Code, out.Body)
		}
		if status == http.StatusServiceUnavailable && out.Header().Get("Retry-After") == "" {
			t.Fatal("queue rejection missing Retry-After")
		}
	}
	awaitStart := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("started %s, expected %s", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("never started %s", want)
		}
	}
	startWorker := func() func() {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- f.worker.Run(workerCtx) }()
		return func() {
			stop()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
	call("alpha", false, 202, "")
	call("bravo", false, 202, "")
	call("charlie", false, 503, "run_queue_full")
	call("alpha", false, 202, "")
	stop := startWorker()
	defer func() { stop() }()
	awaitStart("alpha")
	for !observedFirst.Load() {
		select {
		case <-ctx.Done():
			t.Fatal("missing upstream receipt")
		case <-time.After(20 * time.Millisecond):
		}
	}
	call("charlie", false, 202, "")
	call("charlie", true, 202, "")
	call("delta", false, 202, "")
	for {
		job := jobs["charlie"]
		run, err := f.store.Runs.Get_RunByUser(ctx, job.run, job.user)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == "cancelled" {
			break
		}
		select {
		case unexpected := <-started:
			t.Fatalf("exceeded parallel limit: %s", unexpected)
		case <-ctx.Done():
			t.Fatal("queued cancellation did not settle")
		case <-time.After(20 * time.Millisecond):
		}
	}

	stop()
	stop = startWorker()
	finishFirst.Store(true)
	awaitStart("bravo")
	awaitStart("delta")
}

func TestHTTPAdmissionAndStreamLimits(t *testing.T) {
	router := handler.NewRouter(&handler.BaseHandler{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, 1)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	router.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	})
	router.HandleFunc("/fast", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	go func() {
		defer close(done)
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/slow", nil))
	}()
	defer func() {
		close(release)
		<-done
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("initial request did not reach the handler")
	}
	capacity := httptest.NewRecorder()
	router.ServeHTTP(capacity, httptest.NewRequest(http.MethodGet, "/fast", nil))
	if capacity.Code != http.StatusServiceUnavailable || capacity.Header().Get("Retry-After") == "" {
		t.Fatalf("unexpected overload response: %d %v", capacity.Code, capacity.Header())
	}
	health := httptest.NewRecorder()
	router.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/health", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("health probe consumed an HTTP slot: %d", health.Code)
	}

	streams := middleware.NewStreamLimit(2, 1)
	if !streams.Acquire("alice") || streams.Acquire("alice") || !streams.Acquire("bob") || streams.Acquire("charlie") {
		t.Fatal("stream admission limits failed")
	}
	streams.Release("alice")
	if !streams.Acquire("charlie") {
		t.Fatal("stream slot did not become available after release")
	}
}
