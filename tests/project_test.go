package tests

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"sharp-agent-server/config"
)

func TestProjectRequestIsScopedToRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	const key, name, password = "fixture-gateway-key", "test@example.com", "fixture-project-password"
	f := newFixture(t, ctx, []config.Workspace{
		{ID: "default", Title: "Default", Origin: "http://127.0.0.1:8642", Key: "other-gateway-key"},
		{ID: "signup-1", Title: "Signup", Origin: "http://127.0.0.1:8643", Key: key},
	})
	f.addUser(t, ctx, name, password, "signup-1")
	call := func(path, token, id, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", id)
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, req)
		return out
	}
	value := func(out *httptest.ResponseRecorder, status int, field string) string {
		t.Helper()
		var data map[string]any
		if out.Code != status || json.Unmarshal(out.Body.Bytes(), &data) != nil {
			t.Fatalf("expected status %d, got %d: %s", status, out.Code, out.Body)
		}
		result, _ := data[field].(string)
		return result
	}
	const api = "/api/v1"
	token := value(call(api+"/login", "", "", `{"username":"`+name+`","password":"`+password+`"}`), 200, "access_token")
	chat := value(call(api+"/chats", token, uuid.NewString(), `{"title":"Project"}`), 201, "id")
	run := uuid.NewString()
	path := api + "/chats/" + chat + "/runs"
	value(call(path, token, run, `{"input":"describe the project","local_project":true}`), 202, "id")
	if changed, err := f.store.Runs.Update_RunDispatching(ctx, run); err != nil || !changed {
		t.Fatalf("could not dispatch run: %v", err)
	}
	if out := call(path, token, run, `{"input":"describe the project"}`); out.Code != 409 {
		t.Fatalf("run changed its project permission: %d", out.Code)
	}
	if out := call("/internal/windows", "other-gateway-key", "", `{"kind":"project_read","path":"README.md"}`); out.Code != 409 {
		t.Fatalf("another gateway must not reach the signup workspace run: %d", out.Code)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- call("/internal/windows", key, "", `{"kind":"project_command","path":"project","text":"Get-Location","seconds":30}`)
	}()
	var action struct{ ID string }
	for action.ID == "" {
		events, err := f.store.Events.Get_EventsAfter(ctx, run, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Kind == "project.request" && json.Unmarshal(event.Data, &action) != nil {
				t.Fatalf("invalid project event: %s", event.Data)
			}
		}
		if action.ID == "" {
			select {
			case out := <-done:
				t.Fatalf("project request ended early: %d %s", out.Code, out.Body)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	bridge := api + "/runs/" + run + "/windows/"
	if got := value(call(bridge+"claim", token, "", ""), 200, "id"); got != "" {
		t.Fatal("an unrelated Windows claim received a project action")
	}
	if got := value(call(bridge+"claim?project="+action.ID, token, "", ""), 200, "path"); got != "project" {
		t.Fatalf("wrong project path: %q", got)
	}
	if got := value(call(bridge+"claim?project="+action.ID, token, "", ""), 200, "id"); got != "" {
		t.Fatal("a Windows command must not be delivered twice")
	}
	if out := call(bridge+action.ID, token, "", `{"status":"ok","content":"source fixture"}`); out.Code != 204 {
		t.Fatalf("failed to return project text: %d %s", out.Code, out.Body)
	}
	if got := value(<-done, 200, "content"); got != "source fixture" {
		t.Fatalf("wrong project content: %q", got)
	}
}
