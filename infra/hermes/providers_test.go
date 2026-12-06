package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

type providerTransport func(*http.Request) (*http.Response, error)

func sameModelChoice(a, b ModelChoice) bool {
	return a.Provider == b.Provider && a.Model == b.Model && slices.Equal(a.Efforts, b.Efforts)
}

func (f providerTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestTookenCatalogKeepsRouteAndAstraEfforts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"providers":[{"slug":"sharp-tooken","models":["gpt-6.2-astra","gpt-6.2-sol","other-model"],
			"capabilities":{"gpt-6.2-astra":{"reasoning":true},"gpt-6.2-sol":{"reasoning":false}}}]}`)
	}))
	defer server.Close()
	client, err := New(server.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	workspace := Workspace{Client: client, catalog: newModelCatalog("fixture", server.URL), providers: &providerConfig{root: root}}
	cfg := managedProviderConfig{Providers: map[string]managedProvider{
		"sharp-tooken": {Models: map[string]struct{}{"gpt-6.2-astra": {}, "gpt-6.2-sol": {}, "other-model": {}}},
	}}
	if err := workspace.providers.write(cfg); err != nil {
		t.Fatal(err)
	}
	got, err := workspace.Models(context.Background(), nil)
	want := []ModelChoice{
		{Model: "gpt-6.2-astra", Provider: "custom:sharp-tooken", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
		{Model: "gpt-6.2-sol", Provider: "custom:sharp-tooken"},
		{Model: "other-model", Provider: "custom:sharp-tooken"},
	}
	if err != nil || !slices.EqualFunc(got, want, sameModelChoice) {
		t.Fatalf("Tooken catalog: %v, %v", got, err)
	}
}

func TestConfigureProviderKeepsKeysScopedAndFiltersGeminiModels(t *testing.T) {
	first, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	workspace := Workspace{providers: &providerConfig{root: first}}
	other := Workspace{providers: &providerConfig{root: second}}
	original := providerHTTP
	t.Cleanup(func() { providerHTTP = original })
	providerHTTP = &http.Client{Transport: providerTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000" {
			t.Fatalf("unexpected provider endpoint: %s", req.URL)
		}
		switch req.Header.Get("x-goog-api-key") {
		case "fixture-valid":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[
				{"name":"models/gemini-text","supportedGenerationMethods":["generateContent"]},
				{"name":"models/gemini-image","supportedGenerationMethods":["generateContent"]},
				{"name":"models/gemini-embedding","supportedGenerationMethods":["embedContent"]}]}`))}, nil
		case "fixture-rejected":
			return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		default:
			t.Fatal("wrong API-key header")
			return nil, nil
		}
	})}
	ctx := context.Background()
	want := []ModelChoice{{Provider: "custom:sharp-gemini", Model: "gemini-text"}}
	got, err := workspace.ConfigureProvider(ctx, "gemini", "fixture-valid")
	if err != nil || !slices.EqualFunc(got, want, sameModelChoice) {
		t.Fatalf("configured model list: %v, %v", got, err)
	}
	public, err := json.Marshal(got)
	if err != nil || strings.Contains(string(public), "fixture-valid") {
		t.Fatal("provider key must not be in catalog JSON")
	}
	if _, err := workspace.ConfigureProvider(ctx, "gemini", "fixture-rejected"); !errors.Is(err, ErrProviderKeyRejected) {
		t.Fatalf("invalid key: %v", err)
	}
	if _, err := workspace.ConfigureProvider(ctx, "gemini", "${APP_SECRET}"); !errors.Is(err, ErrInvalidProviderKey) {
		t.Fatalf("managed environment reference was accepted: %v", err)
	}
	saved, err := workspace.providers.read()
	if err != nil || saved.Providers["sharp-gemini"].Key != "fixture-valid" {
		t.Fatal("a rejected key replaced the working provider")
	}
	got, err = (Workspace{providers: &providerConfig{root: first}}).configuredModels()
	if err != nil || !slices.EqualFunc(got, want, sameModelChoice) {
		t.Fatalf("could not restore the catalog: %v, %v", got, err)
	}
	if models, err := other.configuredModels(); err != nil || len(models) != 0 {
		t.Fatal("managed provider leaked into another workspace")
	}
}
