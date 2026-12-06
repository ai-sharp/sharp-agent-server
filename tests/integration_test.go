package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"sharp-agent-server/config"
	"sharp-agent-server/infra/store/sqlite/models"
)

func TestSQLiteAndRunProtocol(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var starts, approvals, stops atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/runs":
			starts.Add(1)
			if r.Header.Get("Idempotency-Key") == "" || r.Header.Get("Authorization") != "Bearer gateway-a" {
				t.Error("Hermes authorization or idempotency key missing")
			}
			var body struct {
				Options models.ModelOptions `json:"model_options"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Options != (models.ModelOptions{Effort: "high", Fast: true}) {
				t.Errorf("model options lost: %+v, %v", body.Options, err)
			}
			fmt.Fprint(w, `{"run_id":"run_protocol_test","status":"started"}`)
		case r.URL.Path == "/v1/runs/run_protocol_test/approval":
			approvals.Add(1)
			var fields map[string]any
			_ = json.NewDecoder(r.Body).Decode(&fields)
			if fields["choice"] != "once" || fields["request_id"] != "prompt-1" || fields["execution_generation"] != float64(3) {
				t.Errorf("wrong approval request: %v", fields)
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"status":"approved"}`)
		case r.URL.Path == "/v1/runs/run_protocol_test/stop":
			stops.Add(1)
			fmt.Fprint(w, `{"status":"stopping"}`)
		case r.URL.Path == "/v1/runs/run_protocol_test/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"event\":\"message.delta\",\ndata: \"delta\":\"checking\"}\n\n"+
				"data: {\"event\":\"reasoning.delta\",\"delta\":\"Plan the check\"}\n\n"+
				"data: {\"event\":\"reasoning.available\",\"text\":\"Reviewing the project\"}\n\n"+
				"data: {\"event\":\"tool.started\",\"tool\":\"terminal\",\"tool_call_id\":\"inspect\"}\n\n"+
				"data: {\"event\":\"message.interim\",\"text\":\"Now checking the build\"}\n\n"+
				"data: {\"event\":\"approval.request\",\"prompt_id\":\"prompt-1\",\"execution_generation\":3}\n\n"+
				"data: {\"event\":\"run.cancelled\",\"usage\":{\"input_tokens\":120,\"output_tokens\":30,\"cache_read_tokens\":50}}\n\n")
		case r.URL.Path == "/v1/runs/run_protocol_test":
			if stops.Load() != 0 {
				fmt.Fprint(w, `{"run_id":"run_protocol_test","status":"cancelled"}`)
			} else {
				fmt.Fprint(w, `{"run_id":"run_protocol_test","status":"waiting_for_approval"}`)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	suffix := uuid.NewString()[:8]
	spaces := []config.Workspace{
		{ID: "test-a-" + suffix, Title: "A", Origin: upstream.URL, Key: "gateway-a", FilesRoot: t.TempDir()},
		{ID: "test-b-" + suffix, Title: "B", Origin: upstream.URL + "/unused", Key: "gateway-b", FilesRoot: t.TempDir()},
	}
	server := newFixture(t, ctx, spaces)
	userA, userB := "test-a-"+suffix, "test-b-"+suffix
	const pwd = "random-test-password"
	for i, name := range []string{userA, userB} {
		server.addUser(t, ctx, name, pwd, spaces[i].ID)
	}
	workers, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- server.worker.Run(workers) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}()
	api := httptest.NewServer(server.router)
	defer api.Close()
	call := func(method, path, token, key, body string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, api.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		r, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		data, err := io.ReadAll(r.Body)
		if err != nil || r.StatusCode != want {
			t.Fatalf("%s %s: status=%d want=%d, body=%s, read=%v", method, path, r.StatusCode, want, data, err)
		}
		return data
	}
	login := func(name string) string {
		var data struct {
			Token string `json:"access_token"`
		}
		if err := json.Unmarshal(call("POST", "/api/v1/login", "", "", fmt.Sprintf(`{"username":%q,"password":%q}`, name, pwd), 200), &data); err != nil || data.Token == "" {
			t.Fatalf("invalid token response: %v", err)
		}
		return data.Token
	}
	a, b := login(userA), login(userB)
	call("GET", "/api/v1/chats", "", "", "", 401)
	call("GET", "/api/v1/me", a, "", "", 200)
	call("PATCH", "/api/v1/settings", a, "", `{"model":"test-model","language":"ru"}`, 200)
	if profile := call("GET", "/api/v1/me", a, "", "", 200); !bytes.Contains(profile, []byte(`"model":"test-model"`)) {
		t.Fatalf("profile did not retain settings: %s", profile)
	}
	call("POST", "/api/v1/audio/transcriptions", a, "", "", 503)
	uploader, _, err := server.store.Users.Get_UserByUsername(ctx, userA)
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		if err := server.store.Files.Create_Attachment(ctx, uploader, models.Attachment{ID: uuid.NewString(), Name: "existing.zip", Bytes: 20 << 20}); err != nil {
			t.Fatal(err)
		}
	}
	var file models.Attachment
	if err := json.Unmarshal(call("POST", "/api/v1/attachments?name=project.zip", a, "", "file data", 201), &file); err != nil {
		t.Fatal(err)
	}
	if data := call("GET", "/api/v1/attachments/"+file.ID, a, "", "", 200); string(data) != "file data" {
		t.Fatalf("unexpected attachment data: %s", data)
	}
	call("GET", "/api/v1/attachments/"+file.ID, b, "", "", 404)
	call("POST", "/api/v1/attachments?name=..%2Fproject.zip", a, "", "file data", 400)
	export := filepath.Join(spaces[0].FilesRoot, "sharp-exports")
	if err := os.Mkdir(export, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(export, "result.zip"), []byte("result"), 0600); err != nil {
		t.Fatal(err)
	}
	call("GET", "/api/v1/artifacts/result.zip", a, "", "", 200)
	call("GET", "/api/v1/artifacts/result.zip", b, "", "", 404)
	var chat models.Chat
	if err := json.Unmarshal(call("POST", "/api/v1/chats", a, "", `{"title":"Project"}`, 201), &chat); err != nil {
		t.Fatal(err)
	}
	if got := call("GET", "/api/v1/chats", a, "", "", 200); bytes.Contains(got, []byte(chat.ID)) {
		t.Fatalf("empty chat appeared in history: %s", got)
	}
	runID := uuid.NewString()
	path := "/api/v1/chats/" + chat.ID + "/runs"
	runPath := "/api/v1/runs/" + runID
	call("GET", path, b, "", "", 404)
	const runBody = `{"input":"inspect project","model_options":{"reasoning_effort":"high","fast":true}}`
	call("POST", path, a, runID, runBody, 202)
	if got := call("GET", "/api/v1/chats", a, "", "", 200); !bytes.Contains(got, []byte(chat.ID)) {
		t.Fatalf("chat with an accepted run is missing from history: %s", got)
	}
	call("POST", path, a, runID, runBody, 202)
	call("POST", path, a, runID, `{"input":"inspect project","model_options":{"reasoning_effort":"low"}}`, 409)
	call("POST", path, a, runID, `{"input":"different"}`, 409)
	if data := call("POST", path, a, uuid.NewString(), `{"input":"second active run"}`, 409); !bytes.Contains(data, []byte("workspace_busy")) {
		t.Fatalf("expected workspace busy: %s", data)
	}
	extraID, queuedID := uuid.NewString(), uuid.NewString()
	call("POST", "/api/v1/chats", a, extraID, fmt.Sprintf(`{"title":"Background check","temporary":true,"parent_chat_id":%q}`, chat.ID), 201)
	if got := call("POST", "/api/v1/chats/"+extraID+"/runs", a, queuedID, `{"input":"additional work"}`, 202); !bytes.Contains(got, []byte(`"status":"pending"`)) {
		t.Fatalf("extra task must be queued: %s", got)
	}
	if got := call("GET", "/api/v1/chats/"+chat.ID+"/tasks", a, "", "", 200); !bytes.Contains(got, []byte(extraID)) {
		t.Fatalf("extra task must survive reopening the chat: %s", got)
	}
	if got := call("GET", "/api/v1/chats/"+chat.ID+"/tasks", b, "", "", 200); bytes.Contains(got, []byte(extraID)) {
		t.Fatalf("extra task leaked to another user: %s", got)
	}
	call("POST", "/api/v1/runs/"+queuedID+"/stop", a, "", "", 202)
	call("GET", runPath, b, "", "", 404)
	call("POST", runPath+"/stop", b, "", "", 404)
	for starts.Load() == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("run was not dispatched")
		case <-time.After(100 * time.Millisecond):
		}
	}
	for {
		data := call("GET", runPath, a, "", "", 200)
		if !bytes.Contains(data, []byte(`"status":"running"`)) {
			t.Fatalf("run must be running: %s", data)
		}
		var hasHermesID bool
		if err := server.db.QueryRowContext(ctx, `SELECT hermes_run_id IS NOT NULL FROM runs WHERE id=?`, runID).Scan(&hasHermesID); err != nil {
			t.Fatal(err)
		}
		if hasHermesID {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	approval := `{"request_id":"prompt-1","execution_generation":3,"choice":"once"}`
	call("POST", runPath+"/approval", b, "", approval, 404)
	call("POST", runPath+"/approval", a, "", approval, 204)
	call("POST", runPath+"/stop", a, "", "", 202)
	stream := string(call("GET", runPath+"/events", a, "", "", 200))
	delta := strings.Index(stream, "event: reasoning.delta")
	reasoning, tool, interim := strings.Index(stream, "event: reasoning.available"), strings.Index(stream, "event: tool.started"), strings.Index(stream, "event: message.interim")
	if delta < 0 || reasoning <= delta || tool <= reasoning || interim <= tool {
		t.Fatalf("progress events lost or reordered: %s", stream)
	}
	if !strings.Contains(stream, "event: approval.request") || !strings.Contains(stream, "event: message.delta") ||
		!strings.Contains(stream, "event: run.cancelled") || approvals.Load() != 1 || starts.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("wrong run lifecycle: %s (starts=%d approvals=%d stops=%d)", stream, starts.Load(), approvals.Load(), stops.Load())
	}
	first := strings.SplitN(stream, "\n", 2)[0]
	id, ok := strings.CutPrefix(first, "id: ")
	if !ok {
		t.Fatal("event cursor is missing")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", api.URL+runPath+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+a)
	req.Header.Set("Last-Event-ID", id)
	res, err := api.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || bytes.Contains(replayed, []byte(first+"\n")) ||
		!bytes.Contains(replayed, []byte("event: run.cancelled")) {
		t.Fatalf("invalid replay %d %v: %s", res.StatusCode, err, replayed)
	}
	if data := call("GET", path, a, "", "", 200); !bytes.Contains(data, []byte(`"status":"cancelled"`)) || !bytes.Contains(data, []byte(`"input_tokens":120`)) {
		t.Fatalf("history did not retain terminal status and stream usage: %s", data)
	}
	call("POST", "/api/v1/logout", a, "", "", 204)
	call("GET", "/api/v1/me", a, "", "", 401)
}
