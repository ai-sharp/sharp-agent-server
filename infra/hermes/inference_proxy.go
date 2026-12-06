package hermes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

func (w *MetadataWorker) InferenceProxy(keys map[string]string) (http.Handler, error) {
	target, err := url.Parse(w.endpoint)
	if err != nil || target.Host == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") {
		return nil, errors.New("invalid local model proxy upstream")
	}
	basePath, ok := strings.CutSuffix(target.Path, "/v1/chat/completions")
	if !ok {
		return nil, errors.New("local model proxy upstream must end in /v1/chat/completions")
	}
	target.Path, target.RawPath = basePath, ""
	tokens := make(map[string]string, len(keys))
	for workspace, key := range keys {
		if key != "" {
			digest := sha256.Sum256([]byte("sharp-agent-local-inference:" + key))
			tokens["Bearer "+hex.EncodeToString(digest[:])] = workspace
		}
	}
	proxy := &httputil.ReverseProxy{
		Transport: w.client.Transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Header.Del("Authorization")
		},
	}
	upstream := http.StripPrefix("/internal/qwen", proxy)
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		workspace, authenticated := tokens[r.Header.Get("Authorization")]
		if !authenticated {
			http.Error(rw, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/internal/qwen/v1/models" {
			upstream.ServeHTTP(rw, r)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/internal/qwen/v1/chat/completions" {
			http.NotFound(rw, r)
			return
		}
		priority := interactivePriority
		var voice bool
		if w.db.QueryRowContext(r.Context(), `SELECT EXISTS (SELECT 1 FROM runs
			WHERE workspace_id = ? AND status = 'running' AND voice = 1)`, workspace).Scan(&voice) == nil && voice {
			priority = voicePriority
		}
		wait, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		release, err := w.queue.acquire(wait, priority)
		cancel()
		if err != nil {
			if r.Context().Err() == nil {
				rw.Header().Set("Retry-After", "2")
				http.Error(rw, "local model is busy", http.StatusServiceUnavailable)
			}
			return
		}
		defer release()
		_ = http.NewResponseController(rw).SetWriteDeadline(time.Now().Add(5 * time.Minute))
		upstream.ServeHTTP(rw, r)
	}), nil
}
