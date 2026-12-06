package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/pkg/authtoken"
)

func TestVoiceConversationDoesNotCreateAgentRuns(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, ctx, nil)
	user := f.addUser(t, ctx, "voice-live-user", "fixture-password", "test")
	token, digest := authtoken.NewToken()
	if err := f.store.Users.Create_Token(ctx, digest, user.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	requests := []struct{ input, reply, want string }{
		{`{"text":"Как дела?","active":true}`, `{"intent":"social","reply":"Хорошо!","edited":""}`, "social"},
		{`{"text":"Что по задаче?","active":true}`, `{"intent":"status","reply":"","edited":""}`, "status"},
		{`{"text":"подожди","active":true}`, `{"intent":"pause","reply":"","edited":""}`, "pause"},
		{`{"text":"Нет, за вчера","active":true}`, `{"intent":"steer","reply":"","edited":""}`, "steer"},
		{`{"text":"проверь сервер","active":false}`, `{"intent":"steer","reply":"","edited":""}`, "agent"},
	}
	responses := make(chan string, len(requests))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Template map[string]bool `json:"chat_template_kwargs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Template == nil || payload.Template["enable_thinking"] {
			t.Error("voice model reasoning was enabled or the payload is invalid", err)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, <-responses)
	}))
	defer upstream.Close()
	f.base.LiveVoice = hermes.NewMetadataWorker(f.db, upstream.URL, slog.Default())
	for _, tt := range requests {
		responses <- tt.reply
		req := httptest.NewRequest(http.MethodPost, "/api/v1/audio/conversation", strings.NewReader(tt.input))
		req.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, req)
		var actual hermes.VoiceTurn
		if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &actual) != nil || actual.Intent != tt.want {
			t.Fatalf("got %d %s, expected %s", out.Code, out.Body, tt.want)
		}
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 0 {
		t.Fatal("speaking with Qwen created an agent run", count, err)
	}
}
