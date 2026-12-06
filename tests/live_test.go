package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"sharp-agent-server/config"
	"sharp-agent-server/infra/store/sqlite/models"
)

func TestRealHermesThroughServer(t *testing.T) {
	if os.Getenv("SHARP_TEST_MODEL") == "" {
		t.Skip("requires a real configured model")
	}
	proof := os.Getenv("SHARP_TEST_FILE_PROOF")
	if proof == "" {
		t.Fatal("the model test requires a fixture file with a unique marker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	id := "live-" + uuid.NewString()[:8]
	s := newFixture(t, ctx, []config.Workspace{{
		ID: id, Title: "Live Hermes", Origin: os.Getenv("SHARP_TEST_HERMES_ORIGIN"), Key: os.Getenv("SHARP_TEST_HERMES_KEY"),
	}})
	s.addUser(t, ctx, id, "live-test-password", id)
	worker, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.worker.Run(worker) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	api := httptest.NewServer(s.router)
	defer api.Close()
	var token string
	call := func(method, path, body, runID string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, api.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if runID != "" {
			req.Header.Set("Idempotency-Key", runID)
		}
		res, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s: %d %v %s", method, path, res.StatusCode, err, data)
		}
		return string(data)
	}
	var login struct {
		Token string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(call("POST", "/api/v1/login", `{"username":"`+id+`","password":"live-test-password"}`, "", 200)), &login); err != nil {
		t.Fatal(err)
	}
	token = login.Token
	var chat models.Chat
	if err := json.Unmarshal([]byte(call("POST", "/api/v1/chats", `{"title":"Live Hermes"}`, "", 201)), &chat); err != nil {
		t.Fatal(err)
	}
	runID := uuid.NewString()
	history := "/api/v1/chats/" + chat.ID + "/runs"
	call("POST", history, `{"input":"Read the file /tmp/sharp-live-proof.txt using a file or terminal tool. Return the exact contents of the file."}`, runID, 202)
	stream := call("GET", "/api/v1/runs/"+runID+"/events", "", "", 200)
	if !strings.Contains(stream, "event: run.completed") || !strings.Contains(stream, "event: message.delta") ||
		!strings.Contains(stream, proof) {
		t.Fatalf("real Hermes did not complete with a tool: %s", stream)
	}
	if data := call("GET", history, "", "", 200); !strings.Contains(data, `"status":"completed"`) ||
		!strings.Contains(data, proof) {
		t.Fatalf("real output was not stored: %s", data)
	}
}
