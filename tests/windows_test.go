package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"sharp-agent-server/config"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/pkg/authtoken"
)

func TestWorkspaceGatewayKeysMustBeDistinct(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, ctx, nil)
	spaces := []config.Workspace{
		{ID: "first", Title: "First", Origin: "http://127.0.0.1:8642", Key: "shared-secret"},
		{ID: "second", Title: "Second", Origin: "http://127.0.0.1:8643", Key: "shared-secret"},
	}
	workspaces, err := hermes.NewWorkspaces(ctx, spaces, f.store)
	if err == nil {
		workspaces.Close()
		t.Fatal("shared gateway keys make Desktop action routing ambiguous")
	}
	if strings.Contains(err.Error(), "shared-secret") {
		t.Fatal("gateway key appeared in an error")
	}
}

func TestWindowsActionOnlyReachesRunOwner(t *testing.T) {
	for _, workspace := range []string{"default", "signup-1", "user-100"} {
		t.Run(workspace, func(t *testing.T) { testWindowsAction(t, workspace) })
	}
}

func testWindowsAction(t *testing.T, workspace string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f := newFixture(t, ctx, []config.Workspace{
		{ID: workspace, Title: "Windows", Origin: "http://127.0.0.1:8642", Key: "windows-key"},
		{ID: "other", Title: "Other", Origin: "http://127.0.0.1:8643", Key: "other-key"},
	})
	user := f.addUser(t, ctx, "alice", "fixture-long-password", workspace)
	other := f.addUser(t, ctx, "bob", "another-long-password", "other")
	chat, err := f.store.Chats.Create_Chat(ctx, models.Chat{ID: uuid.NewString(), Workspace: user.Workspace, Title: "Windows"}, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	run := models.Run{ID: uuid.NewString(), ChatID: chat.ID, Workspace: user.Workspace, Input: "screen"}
	if _, err := f.actions.Runs.Create_Run(ctx, run, user.ID); err != nil {
		t.Fatal(err)
	}
	if changed, err := f.store.Runs.Update_RunDispatching(ctx, run.ID); err != nil || !changed {
		t.Fatalf("dispatch: %v, %v", changed, err)
	}
	token := func(id string) string {
		value, digest := authtoken.NewToken()
		if err := f.store.Users.Create_Token(ctx, digest, id, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return value
	}
	alice, bob := token(user.ID), token(other.ID)
	post := func(path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		f.router.ServeHTTP(res, req)
		return res
	}
	path := "/api/v1/runs/" + run.ID + "/windows/"
	const body = `{"kind":"computer","arguments":{"action":"windows"}}`
	if res := post("/internal/windows", alice, body); res.Code != 404 {
		t.Fatalf("public token was accepted by the gateway route: %d", res.Code)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	if res := post("/internal/windows", "windows-key", `{"kind":"computer","arguments":{"action":"unsupported"}}`); res.Code != 400 {
		t.Fatalf("unsupported computer action was accepted: %d", res.Code)
	}
	go func() { done <- post("/internal/windows", "windows-key", body) }()
	if res := post(path+"claim", bob, ""); res.Code != 404 {
		t.Fatalf("another user accessed action: %d", res.Code)
	}
	var action struct{ ID string }
	for action.ID == "" && ctx.Err() == nil {
		events, err := f.store.Events.Get_EventsAfter(ctx, run.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Kind == "windows.request" && json.Unmarshal(event.Data, &action) != nil {
				t.Fatalf("invalid Windows event: %s", event.Data)
			}
		}
		if action.ID == "" {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if action.ID == "" {
		t.Fatal("no action was dispatched")
	}
	if res := post(path+"claim?action="+uuid.NewString(), alice, ""); strings.Contains(res.Body.String(), action.ID) {
		t.Fatal("an unrelated event claimed the action")
	}
	claim := path + "claim?action=" + action.ID
	if res := post(claim, alice, ""); res.Code != 200 || !strings.Contains(res.Body.String(), `"action":"windows"`) {
		t.Fatalf("claim: %d %s", res.Code, res.Body)
	}
	if res := post(claim, alice, ""); strings.Contains(res.Body.String(), action.ID) {
		t.Fatal("action was dispatched twice")
	}
	if res := post(path+action.ID, alice, `{"status":"denied"}`); res.Code != 204 {
		t.Fatalf("complete: %d %s", res.Code, res.Body)
	}
	res := <-done
	if res.Code != 200 || !strings.Contains(res.Body.String(), "denied") {
		t.Fatalf("gateway result: %d %s", res.Code, res.Body)
	}
}
