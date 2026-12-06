package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"sharp-agent-server/config"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/pkg/authtoken"
)

func TestSharedGatewayReadinessProbesOneBackend(t *testing.T) {
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"endpoints":{"runs":{"path":"/v1/runs"},"run_status":{"path":"/v1/runs/{id}"},"run_events":{"path":"/v1/runs/{id}/events"},"run_stop":{"path":"/v1/runs/{id}/stop"},"run_approval":{"path":"/v1/runs/{id}/approval"}}}`)
	}))
	defer gateway.Close()
	ctx := context.Background()
	spaces := []config.Workspace{
		{ID: "first", Title: "First", Origin: gateway.URL + "/p/first", Key: "first-key"},
		{ID: "second", Title: "Second", Origin: gateway.URL + "/p/second", Key: "second-key"},
	}
	f := newFixture(t, ctx, spaces)
	workspaces, err := hermes.NewWorkspaces(ctx, spaces, f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer workspaces.Close()
	if err := workspaces.Ready(ctx); err != nil || calls.Load() != 1 {
		t.Fatalf("readiness: %v, probes=%d", err, calls.Load())
	}
}

func TestChatSettingsAndQueueAreOwnedByChat(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, ctx, []config.Workspace{
		{ID: "alice", Title: "Alice", Origin: "http://127.0.0.1:8642/p/alice", Key: "alice-key"},
		{ID: "bob", Title: "Bob", Origin: "http://127.0.0.1:8642/p/bob", Key: "bob-key"},
	})
	alice := f.addUser(t, ctx, "alice@example.com", "fixture-password", "alice")
	bob := f.addUser(t, ctx, "bob@example.com", "fixture-password", "bob")
	token := func(user models.User) string {
		value, digest := authtoken.NewToken()
		if err := f.store.Users.Create_Token(ctx, digest, user.ID, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return value
	}
	aliceToken, bobToken := token(alice), token(bob)
	call := func(method, path, body, token string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s: %d %s", path, out.Code, out.Body)
		}
	}
	for i := range 5 {
		chat, err := f.store.Chats.Create_Chat(ctx, models.Chat{ID: uuid.NewString(), Workspace: "alice", Title: "Chat"}, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		folder := []string{`D:\one`, `D:\one`, `D:\two`, `D:\three`, `D:\four`}[i]
		settings, _ := json.Marshal(map[string]any{"settings": map[string]string{"project_folder": folder, "provider": "provider-" + string(rune('a'+i)), "model": "model-" + string(rune('a'+i))}})
		call("PATCH", "chats/"+chat.ID, string(settings), aliceToken, 200)
		call("PATCH", "chats/"+chat.ID, `{"settings":{"project_folder":"stolen"}}`, bobToken, 404)
		saved, err := f.store.Chats.Get_Chat(ctx, chat.ID, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if json.Unmarshal(saved.Settings, &got) != nil || got["project_folder"] != folder {
			t.Fatal("chat settings crossed owners or chats")
		}
		input := models.Run{ID: uuid.NewString(), ChatID: chat.ID, Workspace: "alice", Input: "queued", Provider: got["provider"], Model: got["model"]}
		run, err := f.actions.Runs.Create_Run(ctx, input, alice.ID)
		if err != nil || run.Provider != input.Provider || run.Model != input.Model {
			t.Fatalf("chat %d queue: %v", i, err)
		}
		input.ID = uuid.NewString()
		if _, err = f.actions.Runs.Create_Run(ctx, input, alice.ID); err == nil {
			t.Fatal("same chat admitted two active turns")
		}
	}
}
