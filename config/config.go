package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	Listen       string
	DatabasePath string
	Workspaces   []Workspace
	Audio        Audio
	Load         LoadLimits
	RedisURL     string
	AttachmentQuotaBytes int64
}

type LoadLimits struct {
	ConcurrentRuns int
	QueuedRuns     int
	HTTPRequests   int
}

type Workspace struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Origin           string `json:"hermes_origin"`
	Key              string `json:"hermes_api_key"`
	FilesRoot        string `json:"files_root,omitempty"`
	ProviderRoot     string `json:"provider_config_root,omitempty"`
	RegistrationCode string `json:"registration_code,omitempty"`
	OpenRegistration bool   `json:"open_registration,omitempty"`
}

type Audio struct {
	GroqKey   string
	OpenAIKey string
}

func Load() (Config, error) {
	cfg := Config{Listen: envOr("SHARP_LISTEN", "127.0.0.1:8080")}
	var err error
	if cfg.Load.ConcurrentRuns, err = envLimit("SHARP_CONCURRENT_RUNS", 2, 128); err != nil {
		return cfg, err
	}
	if cfg.Load.QueuedRuns, err = envLimit("SHARP_QUEUED_RUNS", 12, 256); err != nil {
		return cfg, err
	}
	if cfg.Load.HTTPRequests, err = envLimit("SHARP_HTTP_IN_FLIGHT", 48, 512); err != nil {
		return cfg, err
	}
	quota, err := envLimit("SHARP_ATTACHMENT_QUOTA_MIB", 512, 65536)
	if err != nil {
		return cfg, err
	}
	cfg.AttachmentQuotaBytes = int64(quota) << 20
	if cfg.RedisURL, err = ReadSecret("SHARP_REDIS_URL"); err != nil {
		return cfg, err
	}
	cfg.DatabasePath, err = filepath.Abs(envOr("SHARP_SQLITE_PATH", "data/sharp-agent.sqlite"))
	if err != nil {
		return cfg, err
	}
	workspaces, err := ReadSecret("SHARP_WORKSPACES")
	if err != nil {
		return cfg, err
	}
	if strings.TrimSpace(workspaces) == "" || json.Unmarshal([]byte(workspaces), &cfg.Workspaces) != nil {
		return cfg, errors.New("configure SHARP_WORKSPACES_FILE with workspace JSON")
	}
	cfg.Audio.GroqKey, err = ReadSecret("SHARP_GROQ_KEY")
	if err != nil {
		return cfg, err
	}
	cfg.Audio.OpenAIKey, err = ReadSecret("SHARP_OPENAI_SPEECH_KEY")
	return cfg, err
}

func envLimit(name string, fallback, max int) (int, error) {
	value, err := strconv.Atoi(envOr(name, strconv.Itoa(fallback)))
	if err != nil || value < 1 || value > max {
		return 0, fmt.Errorf("%s must be between 1 and %d", name, max)
	}
	return value, nil
}

func ReadSecret(name string) (string, error) {
	value := os.Getenv(name)
	path := os.Getenv(name + "_FILE")
	if path == "" {
		return value, nil
	}
	if value != "" {
		return "", fmt.Errorf("set only one form of %s", name)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 1<<20 {
		return "", fmt.Errorf("cannot read %s secret file", name)
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
