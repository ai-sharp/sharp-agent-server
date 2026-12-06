package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"sharp-agent-server/config"
	"sharp-agent-server/infra/store/sqlite/models"
)

func TestOneHundredUsersCanRegisterAndQueueWork(t *testing.T) {
	const accounts = 100
	ctx := context.Background()
	spaces := []config.Workspace{{ID: "default", Title: "Existing workspace", Origin: "http://127.0.0.1:8000", Key: "fixture"}}
	for i := range accounts {
		id := fmt.Sprintf("signup-%03d", i)
		spaces = append(spaces, config.Workspace{ID: id, Title: id, Origin: fmt.Sprintf("http://127.0.0.1:%d", 8100+i), Key: "fixture-" + id, OpenRegistration: true})
	}
	f := newFixtureWithLimits(t, ctx, spaces, config.LoadLimits{ConcurrentRuns: 16, QueuedRuns: 128, HTTPRequests: 256})
	f.addUser(t, ctx, "existing@example.org", "fixture-long-password", "default")
	post := func(path, body, token, key string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/"+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		f.router.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", path, response.Code, want, response.Body)
		}
		return response
	}
	used := make(map[string]bool)
	for i := range accounts {
		response := post("login", fmt.Sprintf(`{"email":"new-%d@example.org","password":"fixture-long-password"}`, i), "", "", http.StatusCreated)
		var session struct {
			Token string      `json:"access_token"`
			User  models.User `json:"user"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil || session.Token == "" ||
			!strings.HasPrefix(session.User.Workspace, "signup-") || used[session.User.Workspace] {
			t.Fatalf("account %d was not assigned a dedicated space: %v", i, err)
		}
		used[session.User.Workspace] = true
		chat := uuid.NewString()
		post("chats", `{"title":"Test capacity"}`, session.Token, chat, http.StatusCreated)
		post("chats/"+chat+"/runs", `{"input":"Test capacity"}`, session.Token, uuid.NewString(), http.StatusAccepted)
	}
}

func TestDesktopRegistrationAndChatLifecycle(t *testing.T) {
	const invitation = "fixture-invitation-0Mhg47qPu6"
	f := newFixture(t, context.Background(), []config.Workspace{
		{ID: "desktop", Title: "Workspace", Origin: "http://127.0.0.1:8642", Key: "fixture", RegistrationCode: invitation, ProviderRoot: t.TempDir()},
		{ID: "signup", Title: "New account", Origin: "http://127.0.0.1:8643", Key: "signup-fixture", OpenRegistration: true},
		{ID: "legacy", Title: "Existing account", Origin: "http://127.0.0.1:8644", Key: "legacy-fixture"},
	})
	legacyPassword := strings.Repeat("界", 5)
	f.addUser(t, context.Background(), "legacy@example.org", legacyPassword, "legacy")
	request := func(method, path, body, token, key string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		f.router.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, want, response.Body)
		}
		return response
	}
	credentials := `"email":"User@example.org","password":"fixture-long-password"`
	request(http.MethodPost, "login", fmt.Sprintf(`{"email":"legacy@example.org","password":%q}`, legacyPassword), "", "", http.StatusOK)
	request(http.MethodPost, "login", `{"username":"new@example.org","password":"fixture-long-password"}`, "", "", http.StatusUnauthorized)
	short := request(http.MethodPost, "login", fmt.Sprintf(`{"email":"new@example.org","password":%q}`, strings.Repeat("я", 5)), "", "", http.StatusBadRequest)
	if !strings.Contains(short.Body.String(), "registration_password_too_short") {
		t.Fatal("a short Unicode password must return the registration length error")
	}
	longEnough := strings.Repeat("я", 6)
	created := request(http.MethodPost, "login", fmt.Sprintf(`{"email":" New@example.org ","password":%q}`, longEnough), "", "", http.StatusCreated)
	loggedIn := request(http.MethodPost, "login", fmt.Sprintf(`{"email":"new@example.org","password":%q}`, longEnough), "", "", http.StatusOK)
	var first, second struct {
		Token string `json:"access_token"`
		User  struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if json.Unmarshal(created.Body.Bytes(), &first) != nil || json.Unmarshal(loggedIn.Body.Bytes(), &second) != nil ||
		first.Token == "" || second.Token == "" || first.Token == second.Token || first.User.ID == "" || first.User.ID != second.User.ID {
		t.Fatal("email sign-up and sign-in must return separate tokens for the same account")
	}
	request(http.MethodGet, "me", "", first.Token, "", http.StatusOK)
	request(http.MethodPost, "login", `{"email":"new@example.org","password":"other-long-password"}`, "", "", http.StatusUnauthorized)
	request(http.MethodPost, "login", `{"email":"full@example.org","password":"fixture-long-password"}`, "", "", http.StatusConflict)
	request(http.MethodPost, "register", "{"+credentials+`,"invitation":"wrong"}`, "", "", http.StatusForbidden)
	registered := request(http.MethodPost, "register", "{"+credentials+`,"invitation":"`+invitation+`"}`, "", "", http.StatusCreated)
	var session struct {
		Token string `json:"access_token"`
	}
	if err := json.Unmarshal(registered.Body.Bytes(), &session); err != nil || session.Token == "" {
		t.Fatalf("registration session: %v", err)
	}
	request(http.MethodPost, "register", `{"email":"second@example.org","password":"fixture-long-password","invitation":"`+invitation+`"}`,
		"", "", http.StatusConflict)
	request(http.MethodPost, "login", `{"username":"USER@example.org","password":"fixture-long-password"}`, "", "", http.StatusOK)
	token := session.Token
	if profile := request(http.MethodGet, "me", "", token, "", http.StatusOK); !strings.Contains(profile.Body.String(), `"provider_setup":true`) {
		t.Fatal("profile did not advertise provider setup")
	}
	request(http.MethodPut, "providers/gemini", `{"api_key":"fixture"}`, "", "", http.StatusUnauthorized)
	request(http.MethodPut, "providers/gemini", `{"api_key":""}`, token, "", http.StatusUnprocessableEntity)
	id := uuid.NewString()
	chat := "chats/" + id
	request(http.MethodPost, "chats", `{"title":"Draft","temporary":true,"work_mode":false}`, token, id, http.StatusCreated)
	request(http.MethodPost, "chats", `{"title":"Draft","temporary":true,"work_mode":false}`, token, id, http.StatusCreated)
	if list := request(http.MethodGet, "chats", "", token, "", http.StatusOK); strings.TrimSpace(list.Body.String()) != "[]" {
		t.Fatal("temporary chat appeared in the list")
	}
	if updated := request(http.MethodPatch, chat, `{"title":"Saved","temporary":false}`, token, "", http.StatusOK); !strings.Contains(updated.Body.String(), `"work_mode":false`) {
		t.Fatal("updating the title and temporary flag changed the chat mode")
	}
	if list := request(http.MethodGet, "chats", "", token, "", http.StatusOK); strings.Contains(list.Body.String(), id) {
		t.Fatal("saved chat without a run appeared in the list")
	}
	run := uuid.NewString()
	request(http.MethodPost, chat+"/runs", `{"input":"Hello","model":"test-model","provider":"test-provider"}`, token, run, http.StatusAccepted)
	if list := request(http.MethodGet, "chats", "", token, "", http.StatusOK); !strings.Contains(list.Body.String(), `"title":"Saved"`) {
		t.Fatal("saved chat with a run did not appear in the list")
	}
	request(http.MethodDelete, chat, "", token, "", http.StatusConflict)
	request(http.MethodPost, "runs/"+run+"/stop", "", token, "", http.StatusAccepted)
	if err := f.actions.Runs.Settle_Run(context.Background(), run, "cancelled", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if history := request(http.MethodGet, chat+"/runs", "", token, "", http.StatusOK); !strings.Contains(history.Body.String(), `"provider":"test-provider"`) {
		t.Fatal("history did not retain the selected provider")
	}
	request(http.MethodDelete, chat, "", token, "", http.StatusNoContent)
	request(http.MethodGet, chat, "", token, "", http.StatusNotFound)
	request(http.MethodGet, "runs/"+run, "", token, "", http.StatusNotFound)
	request(http.MethodPost, "logout", "", token, "", http.StatusNoContent)
	request(http.MethodGet, "me", "", token, "", http.StatusUnauthorized)
}
