package tests

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite/models"
)

func TestVoiceTextUsesLocalModel(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, ctx, nil)
	f.addUser(t, ctx, "voice-user", "fixture-password", "test")
	calls := make(chan map[string]string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model    string
			Messages []map[string]string
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Model != "qwen3.5:0.8b" || len(payload.Messages) != 2 {
			t.Error("voice request did not select the local model")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var input map[string]string
		if json.Unmarshal([]byte(payload.Messages[1]["content"]), &input) != nil {
			t.Error("voice input did not arrive as JSON data")
		}
		calls <- map[string]string{"prompt": payload.Messages[0]["content"], "input": input["text"]}
		if input["text"] == "broken" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"invalid"}}]}`))
			return
		}
		if input["text"] == "э запрос для постгрес" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"text\":\"Напиши запрос для PostgreSQL.\"}"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"text\":\"Обработанный текст.\"}"}}]}`))
	}))
	defer upstream.Close()
	f.base.VoiceText = hermes.NewMetadataWorker(f.db, upstream.URL, slog.Default()).VoiceText
	post := func(path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/"+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, req)
		return out
	}
	if out := post("audio/text", "", `{"text":"private"}`); out.Code != http.StatusUnauthorized {
		t.Fatalf("voice processing must require authentication: %d", out.Code)
	}
	login := post("login", "", `{"username":"voice-user","password":"fixture-password"}`)
	var auth struct {
		Token string `json:"access_token"`
	}
	if login.Code != http.StatusOK || json.Unmarshal(login.Body.Bytes(), &auth) != nil || auth.Token == "" {
		t.Fatalf("voice test login failed: %d", login.Code)
	}
	for _, tt := range []struct {
		body, input, instruction, want string
	}{
		{`{"text":"э запрос для постгрес"}`, "э запрос для постгрес", "dictation editor", "Напиши запрос для PostgreSQL."},
		{`{"text":"**Ответ**","spoken":true}`, "**Ответ**", "reading aloud", "Обработанный текст."},
		{`{"text":"**Ответ:** 410 строк, база не проверена.","spoken":true}`, "**Ответ:** 410 строк, база не проверена.", "reading aloud", ""},
		{`{"text":"broken"}`, "broken", "dictation editor", ""},
		{`{"text":"ничего не меняй"}`, "ничего не меняй", "dictation editor", ""},
		{`{"text":"проверь версию 3.2"}`, "проверь версию 3.2", "dictation editor", ""},
	} {
		out := post("audio/text", auth.Token, tt.body)
		var result map[string]string
		if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &result) != nil || result["text"] != tt.want {
			t.Fatalf("unexpected voice response: %d %s", out.Code, out.Body)
		}
		select {
		case call := <-calls:
			if call["input"] != tt.input || !strings.Contains(call["prompt"], tt.instruction) {
				t.Fatal("voice processing used the wrong input or mode", call)
			}
		default:
			t.Fatal("voice processing did not reach the local model")
		}
	}
}

func TestLocalMetadataQueue(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := newFixture(t, ctx, nil)
	f.actions.Runs.MetadataEnabled = true
	user := f.addUser(t, ctx, "metadata-user", "fixture-password", "test")
	var ids, chats []string
	for range 3 {
		chat, err := f.store.Chats.Create_Chat(ctx, models.Chat{
			ID: uuid.NewString(), Workspace: user.Workspace, WorkMode: true, Title: "Fallback", AutoTitle: true,
		}, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		run, err := f.actions.Runs.Create_Run(ctx, models.Run{ID: uuid.NewString(), ChatID: chat.ID, Input: "Inspect this project", Model: "primary"}, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.actions.Runs.Settle_Run(ctx, run.ID, "completed", "It contains a Go API.", "", nil); err != nil {
			t.Fatal(err)
		}
		chats = append(chats, chat.ID)
		ids = append(ids, run.ID)
	}
	run, err := f.store.Runs.Get_RunByUser(ctx, ids[2], user.ID)
	if err != nil || run.MetadataPending || run.Status != "completed" {
		t.Fatal("a full per-user metadata queue must leave the answer available", err)
	}
	manual := "Manual title"
	if _, err := f.store.Chats.Update_Chat(ctx, chats[1], user.ID, &manual, nil, nil); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Model != "qwen3.5:0.8b" {
			t.Error("metadata request did not select the local model")
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"Go API review\",\"next_actions\":[\"Review the API routes\",\"Review the API routes\"]}"}}]}`))
	}))
	defer upstream.Close()
	done := make(chan struct{})
	go func() { defer close(done); hermes.NewMetadataWorker(f.db, upstream.URL, slog.Default()).Run(ctx) }()
	defer func() { cancel(); <-done }()
	for i, id := range ids[:2] {
		for {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			run, err := f.store.Runs.Get_RunByUser(ctx, id, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			if run.MetadataReady {
				if len(run.NextActions) != 1 || run.NextActions[0] != "Review the API routes" {
					t.Fatal("next actions were not normalized", run.NextActions)
				}
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		chat, err := f.store.Chats.Get_Chat(ctx, chats[i], user.ID)
		if want := []string{"Go API review", manual}[i]; err != nil || chat.Title != want {
			t.Fatalf("unexpected chat title %q, want %q: %v", chat.Title, want, err)
		}
	}
}
