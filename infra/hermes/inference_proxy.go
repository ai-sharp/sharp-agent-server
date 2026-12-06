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
	"sync"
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
	var workspaceRequests sync.Map
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		workspace, authenticated := tokens[r.Header.Get("Authorization")]
		if !authenticated {
			http.Error(rw, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/internal/qwen/v1/models" {
			call, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			upstream.ServeHTTP(rw, r.WithContext(call))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/internal/qwen/v1/chat/completions" {
			http.NotFound(rw, r)
			return
		}
		// Primary-model calls are not short voice-helper jobs. Keep one
		// admitted proxy request per workspace, including queued requests.
		if _, loaded := workspaceRequests.LoadOrStore(workspace, struct{}{}); loaded {
			rw.Header().Set("Retry-After", "2")
			http.Error(rw, "local model is busy", http.StatusServiceUnavailable)
			return
		}
		defer workspaceRequests.Delete(workspace)
		wait, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		release, err := w.queue.acquire(wait, interactivePriority)
		cancel()
		if err != nil {
			if r.Context().Err() == nil {
				rw.Header().Set("Retry-After", "2")
				http.Error(rw, "local model is busy", http.StatusServiceUnavailable)
			}
			return
		}
		defer release()
		call, stop := context.WithTimeout(r.Context(), 2*time.Minute)
		defer stop()
		_ = http.NewResponseController(rw).SetWriteDeadline(time.Now().Add(2 * time.Minute))
		upstream.ServeHTTP(rw, r.WithContext(call))
	}), nil
}
