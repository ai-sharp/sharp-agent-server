package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAPIErrorLanguage(t *testing.T) {
	handler := newFixture(t, context.Background(), nil).router
	for _, tt := range []struct {
		header string
		lang   string
		path   string
		status int
		code   string
		text   string
	}{
		{"en-US", "en", "/api/v1/login", 400, "invalid_json", "The request body is not valid for this endpoint."},
		{"ru-RU,en;q=0.8", "ru", "/api/v1/login", 400, "invalid_json", "Тело запроса не соответствует ожидаемому формату JSON."},
		{"en;q=0.1,ru;q=0.9", "ru", "/api/v1/chats", 401, "invalid_token", "Токен сеанса отсутствует или недействителен."},
		{"de-DE", "en", "/api/v1/chats", 401, "invalid_token", "The session token is missing or invalid."},
		{"", "en", "/api/v1/login", 400, "invalid_json", "The request body is not valid for this endpoint."},
	} {
		t.Run(tt.header+"/"+tt.code, func(t *testing.T) {
			method := http.MethodPost
			if tt.path == "/api/v1/chats" {
				method = http.MethodGet
			}
			request := httptest.NewRequest(method, tt.path, nil)
			if tt.header != "" {
				request.Header.Set("Accept-Language", tt.header)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tt.status || response.Header().Get("Content-Language") != tt.lang ||
				response.Header().Get("Vary") != "Accept-Language" {
				t.Fatalf("got status %d and headers %v", response.Code, response.Header())
			}
			var body map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["error"] != tt.code || body["message"] != tt.text {
				t.Fatalf("unexpected error body: %v", body)
			}
		})
	}
}

func TestVersionedRoutes(t *testing.T) {
	handler := newFixture(t, context.Background(), nil).router
	for _, tt := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodGet, "/api/v1", http.StatusOK},
		{http.MethodGet, "/api/v1/", http.StatusOK},
		{http.MethodGet, "/api/v1/chats", http.StatusUnauthorized},
		{http.MethodPost, "/api/v1/login", http.StatusBadRequest},
		{http.MethodGet, "/api/v1/login", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/login", http.StatusNotFound},
		{http.MethodPost, "/api/v2/login", http.StatusNotFound},
		{http.MethodPost, "/api/v3/login", http.StatusNotFound},
		{http.MethodGet, "/health", http.StatusOK},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(tt.method, tt.path, nil))
			if response.Code != tt.status {
				t.Fatalf("got %d, want %d", response.Code, tt.status)
			}
		})
	}
}
