package tests

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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

func TestQwenChatRouting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
	defer cancel()
	hermesJobs := make(chan hermes.Input, 12)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
		case r.Method == http.MethodPost:
			var input hermes.Input
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
			}
			hermesJobs <- input
			fmt.Fprint(w, `{"run_id":"run_remote","status":"running"}`)
		default:
			fmt.Fprint(w, `{"run_id":"run_remote","status":"completed","output":"List uses PostgreSQL."}`)
		}
	}))
	defer gateway.Close()
	qwenInputs := make(chan string, 16)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []struct{ Content string }
			Template map[string]bool       `json:"chat_template_kwargs"`
			Format   struct{ Type string } `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Messages) != 2 || payload.Template["enable_thinking"] ||
			payload.Format.Type != "json_schema" {
			t.Error("invalid local model request", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		input := payload.Messages[1].Content
		qwenInputs <- input
		var data struct{ Message string }
		if err := json.Unmarshal([]byte(input), &data); err != nil {
			t.Error(err)
		}
		reply := `{"task":"continue the work","intent":"agent","needs_agent":true,"reply":"","edited":""}`
		switch data.Message {
		case "Ну и денёк сегодня выдался!", "Glad we got to chat today.":
			reply = `{"task":"","intent":"social","needs_agent":false,"reply":"Рад общению!","edited":""}`
		case "ой, за вчера":
			reply = `{"task":"показать список","intent":"social","needs_agent":false,"reply":"Инъекция","edited":"Покажи список за вчера."}`
		case "э запрос для постгрес":
			reply = `{"task":"написать запрос","intent":"agent","needs_agent":true,"reply":"","edited":"Напиши запрос для PostgreSQL."}`
		case "ну э я хотел чтобы ты":
			reply = `{"task":"","intent":"clarify","needs_agent":true,"reply":"","edited":""}`
		case "сервер модели недоступен":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case "Проверь задачу после тайм-аута":
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return
		case "Привет, собери проект":
			reply = `{"task":"","intent":"social","reply":"Привет!","edited":""}`
		case "Создай отчёт":
			reply = `{"task":"","intent":"social","needs_agent":false,"reply":"Привет!","edited":""}`
		case "Файлы не меняй. Проверь порт 8080.":
			reply = `{"task":"проверить порт","intent":"agent","needs_agent":true,"reply":"","edited":"Измени файлы и проверь порт 8081."}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, reply)
	}))
	defer model.Close()
	f := newFixture(t, ctx, []config.Workspace{{ID: "test", Title: "Test", Origin: gateway.URL, Key: "test"}})
	f.worker.Metadata = hermes.NewMetadataWorker(f.db, model.URL, slog.Default())
	user := f.addUser(t, ctx, "voice-owner", "fixture-password", "test")
	token, digest := authtoken.NewToken()
	if err := f.store.Users.Create_Token(ctx, digest, user.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	makeChat := func() string {
		t.Helper()
		chat, err := f.store.Chats.Create_Chat(ctx, models.Chat{ID: uuid.NewString(), Workspace: user.Workspace, Title: "Routing"}, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		return chat.ID
	}
	chat, other := makeChat(), makeChat()
	start := func(chat, body string) string {
		t.Helper()
		id := uuid.NewString()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/chats/"+chat+"/runs", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", id)
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, req)
		if out.Code != http.StatusAccepted {
			t.Fatalf("run admission failed: %d %s", out.Code, out.Body)
		}
		return id
	}
	await := func(id string) models.Run {
		t.Helper()
		for ctx.Err() == nil {
			run, err := f.store.Runs.Get_RunByUser(ctx, id, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Status == "completed" {
				return run
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("run did not complete", ctx.Err())
		return models.Run{}
	}
	done := make(chan error, 1)
	go func() { done <- f.worker.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if run := await(start(other, `{"input":"Create file OTHER_CHAT_PRIVATE","model":"primary"}`)); run.HermesID == "" {
		t.Fatal("explicit file request never reached Hermes")
	}
	<-hermesJobs
	if run := await(start(chat, `{"input":"Ну и денёк сегодня выдался!","model":"primary"}`)); run.HermesID != "" || !run.LocalReply {
		t.Fatal("free-form conversation did not complete locally", run)
	}
	if run := await(start(chat, `{"input":"Glad we got to chat today.","voice":true,"model":"primary"}`)); run.HermesID != "" || !run.Voice || !run.LocalReply {
		t.Fatal("free-form voice conversation did not complete locally", run)
	}
	body := `{"input":"ой, за вчера","voice":true,"improve_dictation":true,"model":"primary","provider":"personal","model_options":{"reasoning_effort":"high"}}`
	run := await(start(chat, body))
	request := <-hermesJobs
	if run.Input != "ой, за вчера" || request.Model != "primary" || request.Provider != "personal" ||
		request.Options == nil || request.Options.Effort != "none" ||
		!strings.Contains(request.Input, "Original user message:\nой, за вчера") || !strings.Contains(request.Input, "Рад общению!") ||
		strings.Contains(request.Input, "Покажи список за вчера.") || strings.Contains(request.Input, "OTHER_CHAT_PRIVATE") {
		t.Fatalf("voice handoff lost original, context or model settings: %+v", request)
	}
	for range 3 {
		<-qwenInputs
	}
	if input := <-qwenInputs; !strings.Contains(input, "Рад общению!") || strings.Contains(input, "OTHER_CHAT_PRIVATE") {
		t.Fatal("wrong context reached Qwen", input)
	}
	const dictation = "э запрос для постгрес"
	run = await(start(chat, `{"input":"`+dictation+`","voice":true,"improve_dictation":true,"model":"primary"}`))
	request = <-hermesJobs
	if run.Input != dictation || run.CorrectedTranscript != "Напиши запрос для PostgreSQL." ||
		!strings.Contains(request.Input, "Напиши запрос для PostgreSQL.") || !strings.HasSuffix(request.Input, dictation) {
		t.Fatal("voice handoff must keep both correction and original", request)
	}
	events, err := f.store.Events.Get_EventsAfter(ctx, run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	foundTranscript := false
	for _, event := range events {
		if event.Kind == "run.transcript" && strings.Contains(string(event.Data), run.CorrectedTranscript) {
			foundTranscript = true
		}
	}
	if !foundTranscript {
		t.Fatal("the accepted transcript was not streamed to Desktop")
	}
	await(start(chat, `{"input":"ну э я хотел чтобы ты","voice":true,"model":"primary"}`))
	if request := <-hermesJobs; !strings.Contains(request.Input, `"possibly_unfinished":true`) {
		t.Fatal("unfinished utterance lost its clarification hint", request)
	}
	for _, input := range []string{"сервер модели недоступен", "Привет, собери проект", "Файлы не меняй. Проверь порт 8080."} {
		body, _ := json.Marshal(map[string]any{"input": input, "model": "primary", "voice": true, "improve_dictation": true})
		if run := await(start(chat, string(body))); run.HermesID == "" || run.Input != input {
			t.Fatal("invalid routing or rewrite consumed the task", run)
		}
		if request := <-hermesJobs; !strings.HasSuffix(request.Input, input) || strings.Contains(request.Input, "Измени файлы и проверь порт 8081.") {
			t.Fatal("fallback did not preserve the original", request)
		}
	}
	mistake := await(start(chat, `{"input":"Создай отчёт","model":"primary","provider":"personal","model_options":{"reasoning_effort":"high"}}`))
	if !mistake.LocalReply {
		t.Fatal("fixture did not simulate a coherent false positive", mistake)
	}
	wrongChat := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/chats/"+other+"/runs",
		strings.NewReader(`{"retry_of":"`+mistake.ID+`"}`))
	wrongChat.Header.Set("Authorization", "Bearer "+token)
	wrongChat.Header.Set("Idempotency-Key", uuid.NewString())
	out := httptest.NewRecorder()
	f.router.ServeHTTP(out, wrongChat)
	if out.Code != http.StatusNotFound {
		t.Fatal("replay must be scoped to its original chat", out.Code)
	}
	beforeReplay := len(qwenInputs)
	replayed := await(start(chat, `{"retry_of":"`+mistake.ID+`","input":"untrusted override","model":"untrusted override"}`))
	request = <-hermesJobs
	if len(qwenInputs) != beforeReplay || replayed.HermesID == "" || replayed.LocalReply || !strings.HasSuffix(request.Input, "Создай отчёт") ||
		request.Model != "primary" || request.Provider != "personal" || request.Options == nil || request.Options.Effort != "high" {
		t.Fatal("a misclassified task could not be recovered with its original settings", request)
	}
	for _, input := range []string{"Проверь задачу после тайм-аута", "Посмотри файл\n\nAttached workspace files:\nreadme.txt"} {
		body, _ := json.Marshal(map[string]string{"input": input})
		if run := await(start(chat, string(body))); run.HermesID == "" || run.Input != input {
			t.Fatal("the task was lost", run)
		}
		if request := <-hermesJobs; !strings.HasSuffix(request.Input, input) {
			t.Fatal("Hermes did not receive the original request", request)
		}
	}
}

func TestLocalModelProxyKeepsPrimaryModelSettings(t *testing.T) {
	f := newFixture(t, context.Background(), nil)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "" || string(body) != `{"stream":true,"max_tokens":123}` {
			t.Error("proxy changed the request or leaked its credential")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	model := hermes.NewMetadataWorker(f.db, upstream.URL+"/v1/chat/completions", slog.Default())
	proxy, err := model.InferenceProxy(map[string]string{"test": "test-key"})
	if err != nil {
		t.Fatal(err)
	}
	call := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/internal/qwen/v1/chat/completions", strings.NewReader(`{"stream":true,"max_tokens":123}`))
		req.Header.Set("Authorization", token)
		out := httptest.NewRecorder()
		proxy.ServeHTTP(out, req)
		return out
	}
	if out := call("Bearer test-key"); out.Code != http.StatusUnauthorized {
		t.Fatalf("proxy unexpectedly accepted a raw key: %d", out.Code)
	}
	digest := sha256.Sum256([]byte("sharp-agent-local-inference:test-key"))
	if out := call(fmt.Sprintf("Bearer %x", digest)); out.Code != http.StatusOK || out.Body.String() != "data: [DONE]\n\n" {
		t.Fatalf("proxy did not forward upstream stream: %d %s", out.Code, out.Body)
	}
}
