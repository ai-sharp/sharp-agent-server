package hermes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
)

var (
	ErrProviderSetupDisabled = errors.New("provider_setup_disabled")
	ErrInvalidProviderKey    = errors.New("invalid_provider_key")
	ErrProviderKeyRejected   = errors.New("provider_key_rejected")
	ErrProviderNoModels      = errors.New("provider_no_models")
	ErrProviderUnavailable   = errors.New("provider_unavailable")
	providerModelID          = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,199}$`)
)

type providerEndpoint struct {
	name, api, transport string
}

var providerEndpoints = map[string]providerEndpoint{
	"tooken":     {"Tooken Club", "https://tooken.club/v1", "openai_chat"},
	"groq":       {"Groq", "https://api.groq.com/openai/v1", "openai_chat"},
	"gemini":     {"Google Gemini", "https://generativelanguage.googleapis.com/v1beta/openai", "openai_chat"},
	"openrouter": {"OpenRouter", "https://openrouter.ai/api/v1", "openai_chat"},
	"mistral":    {"Mistral AI", "https://api.mistral.ai/v1", "openai_chat"},
	"openai-api": {"OpenAI API", "https://api.openai.com/v1", "codex_responses"},
	"anthropic":  {"Claude API", "https://api.anthropic.com/v1", "anthropic_messages"},
	"deepseek":   {"DeepSeek API", "https://api.deepseek.com", "openai_chat"},
}

var providerHTTP = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Transport: transport, Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}()

type providerConfig struct {
	root *os.Root
	mu   sync.Mutex
}

type managedProvider struct {
	Name      string              `json:"name"`
	API       string              `json:"api"`
	Key       string              `json:"api_key"`
	Transport string              `json:"transport"`
	Models    map[string]struct{} `json:"models"`
}

type managedProviderConfig struct {
	Providers map[string]managedProvider `json:"providers"`
}

func (w Workspace) CanConfigureProviders() bool { return w.providers != nil }

func (w Workspace) ConfigureProvider(ctx context.Context, id, key string) ([]ModelChoice, error) {
	if w.providers == nil {
		return nil, ErrProviderSetupDisabled
	}
	endpoint, ok := providerEndpoints[id]
	if !ok || key == "" || len(key) > 1024 || strings.ContainsRune(key, '$') ||
		strings.ContainsFunc(key, func(c rune) bool { return c > unicode.MaxASCII || unicode.IsControl(c) || unicode.IsSpace(c) }) {
		return nil, ErrInvalidProviderKey
	}

	ids, err := discoverProviderModels(ctx, id, key, endpoint)
	if err != nil {
		return nil, err
	}
	models := make(map[string]struct{}, len(ids))
	for _, model := range ids {
		models[model] = struct{}{}
	}
	name := "sharp-" + id
	w.providers.mu.Lock()
	defer w.providers.mu.Unlock()
	cfg, err := w.providers.read()
	if err != nil {
		return nil, err
	}
	cfg.Providers[name] = managedProvider{endpoint.name, endpoint.api, key, endpoint.transport, models}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	if err = w.providers.write(cfg); err != nil {
		return nil, err
	}
	return modelChoices(name, models), nil
}

func discoverProviderModels(ctx context.Context, id, key string, endpoint providerEndpoint) ([]string, error) {
	url := endpoint.api + "/models"
	headers := map[string]string{"Authorization": "Bearer " + key}
	if id == "gemini" {
		url = "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000"
		headers = map[string]string{"x-goog-api-key": key}
	}
	if id == "anthropic" {
		headers = map[string]string{"x-api-key": key, "anthropic-version": "2023-06-01"}
	}
	if id == "openrouter" {
		if err := providerGet(ctx, endpoint.api+"/key", headers, nil); err != nil {
			return nil, err
		}
	}
	var response struct {
		Data   []struct{ ID string } `json:"data"`
		Models []struct {
			Name    string
			Methods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := providerGet(ctx, url, headers, &response); err != nil {
		return nil, err
	}
	var models []string
	for _, entry := range response.Data {
		models = append(models, entry.ID)
	}
	for _, entry := range response.Models {
		model := strings.TrimPrefix(entry.Name, "models/")
		if strings.HasPrefix(model, "gemini-") && slices.Contains(entry.Methods, "generateContent") {
			models = append(models, model)
		}
	}
	models = slices.DeleteFunc(models, func(id string) bool {
		if !providerModelID.MatchString(id) {
			return true
		}
		for _, kind := range []string{"embedding", "moderation", "whisper", "transcribe", "realtime", "dall-e", "-image", "-audio", "-tts"} {
			if strings.Contains(strings.ToLower(id), kind) {
				return true
			}
		}
		return false
	})
	slices.Sort(models)
	models = slices.Compact(models)
	if len(models) == 0 {
		return nil, ErrProviderNoModels
	}
	return models[:min(len(models), 1000)], nil
}

func providerGet(ctx context.Context, url string, headers map[string]string, payload any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ErrProviderUnavailable
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	response, err := providerHTTP.Do(req)
	if err != nil {
		return ErrProviderUnavailable
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
		if payload == nil || json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(payload) == nil {
			return nil
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrProviderKeyRejected
	case http.StatusBadRequest:
		if headers["x-goog-api-key"] != "" {
			return ErrProviderKeyRejected
		}
	}
	return ErrProviderUnavailable
}

func (w Workspace) configuredModels() ([]ModelChoice, error) {
	if w.providers == nil {
		return nil, nil
	}
	w.providers.mu.Lock()
	defer w.providers.mu.Unlock()
	cfg, err := w.providers.read()
	if err != nil {
		return nil, err
	}
	var models []ModelChoice
	for name, provider := range cfg.Providers {
		models = append(models, modelChoices(name, provider.Models)...)
	}
	slices.SortFunc(models, func(a, b ModelChoice) int {
		if a.Provider != b.Provider {
			return strings.Compare(a.Provider, b.Provider)
		}
		return strings.Compare(a.Model, b.Model)
	})
	return models, nil
}

func modelChoices(name string, models map[string]struct{}) []ModelChoice {
	ids := make([]string, 0, len(models))
	for model := range models {
		ids = append(ids, model)
	}
	slices.Sort(ids)
	choices := make([]ModelChoice, 0, len(ids))
	for _, model := range ids {
		choices = append(choices, ModelChoice{Model: model, Provider: "custom:" + name, Efforts: defaultReasoningEfforts(name, model)})
	}
	return choices
}

func (p *providerConfig) read() (managedProviderConfig, error) {
	cfg := managedProviderConfig{Providers: make(map[string]managedProvider)}
	data, err := p.root.ReadFile("config.yaml")
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err = json.Unmarshal(data, &cfg); err != nil || cfg.Providers == nil {
		return cfg, errors.New("invalid managed provider configuration")
	}
	return cfg, nil
}

func (p *providerConfig) write(cfg managedProviderConfig) error {
	name := ".providers-" + uuid.NewString()
	file, err := p.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		return err
	}
	defer p.root.Remove(name)
	err = file.Chmod(0640)
	if err == nil {
		err = json.NewEncoder(file).Encode(cfg)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return os.Rename(filepath.Join(p.root.Name(), name), filepath.Join(p.root.Name(), "config.yaml"))
	}
	return p.root.Rename(name, "config.yaml")
}
