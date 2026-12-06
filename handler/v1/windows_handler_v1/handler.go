package windows_handler_v1

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/pkg/httpx"
)

type action struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Text      string          `json:"text"`
	Path      string          `json:"path,omitempty"`
	Offset    int             `json:"offset,omitempty"`
	Seconds   int             `json:"seconds,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type job struct {
	action
	run     string
	claimed   bool
	completed bool
	done    chan json.RawMessage
	expires time.Time
}

func isProject(kind string) bool {
	switch kind {
	case "project_list", "project_read", "project_patch", "project_command":
		return true
	default:
		return false
	}
}

type Handler struct {
	*handler.BaseHandler
	mu      sync.Mutex
	current map[string]*job
}

func Register(root, private *mux.Router, base *handler.BaseHandler) {
	if len(base.WindowsKeys) == 0 {
		return
	}
	h := &Handler{BaseHandler: base, current: make(map[string]*job)}
	root.HandleFunc("/internal/windows", h.invoke).Methods(http.MethodPost)
	private.HandleFunc("/runs/{run}/windows/claim", h.claim).Methods(http.MethodPost)
	private.HandleFunc("/runs/{run}/windows/{action}", h.complete).Methods(http.MethodPost)
}

func (h *Handler) invoke(w http.ResponseWriter, r *http.Request) {
	header := []byte(r.Header.Get("Authorization"))
	workspace := ""
	for id, key := range h.WindowsKeys {
		if subtle.ConstantTimeCompare(header, []byte("Bearer "+key)) == 1 {
			workspace = id
		}
	}
	if workspace == "" {
		http.NotFound(w, r)
		return
	}
	var input action
	if !httpx.HttpParse(w, r, &input) {
		return
	}
	project := isProject(input.Kind)
	timeout := 75 * time.Second
	switch input.Kind {
	case "computer":
		var args struct {
			Action string `json:"action"`
		}
		if len(input.Arguments) > 8<<10 || json.Unmarshal(input.Arguments, &args) != nil {
			httpx.HttpResponseError(w, r, 400, "invalid_windows_action")
			return
		}
		switch args.Action {
		case "launch", "windows", "tree", "screenshot", "click", "type", "keys", "scroll", "wait", "close":
		default:
			httpx.HttpResponseError(w, r, 400, "invalid_windows_action")
			return
		}
		timeout = 200 * time.Second
	case "project_list", "project_read":
		if len(input.Path) > 1024 || input.Offset < 0 || input.Offset > 256<<10 {
			httpx.HttpResponseError(w, r, 400, "invalid_project_request")
			return
		}
	case "project_patch", "project_command":
		limit := 32 << 10
		if input.Kind == "project_command" {
			limit = 8 << 10
		}
		if input.Text == "" || len(input.Text) > limit || len(input.Path) > 1024 || input.Seconds < 0 || input.Seconds > 120 {
			httpx.HttpResponseError(w, r, 400, "invalid_project_request")
			return
		}
		timeout = 200 * time.Second
	default:
		httpx.HttpResponseError(w, r, 400, "invalid_windows_action")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	queue, err := h.Store.Runs.Get_DispatchQueue(ctx)
	if err != nil {
		h.InternalError(w, r, "windows_run", err)
		return
	}
	var run string
	for _, entry := range queue {
		if entry.Workspace == workspace && entry.Status == "running" && !entry.Stop {
			run = entry.ID
			break
		}
	}
	if run == "" {
		httpx.HttpResponseError(w, r, 409, "windows_run_unavailable")
		return
	}
	if project {
		active, err := h.Store.Runs.Get_DispatchRun(ctx, run)
		if err != nil || !active.LocalProject {
			httpx.HttpResponseError(w, r, 409, "local_project_unavailable")
			return
		}
	}
	input.ID = uuid.NewString()
	expires, _ := ctx.Deadline()
	item := &job{action: input, run: run, done: make(chan json.RawMessage, 1), expires: expires}
	h.mu.Lock()
	if h.current[workspace] != nil {
		h.mu.Unlock()
		httpx.HttpResponseError(w, r, 409, "windows_busy")
		return
	}
	h.current[workspace] = item
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.current, workspace)
		h.mu.Unlock()
	}()
	eventKind := "windows.request"
	if project {
		eventKind = "project.request"
	}
	event := json.RawMessage(`{"id":"` + input.ID + `"}`)
	if err := h.Store.Events.Create_Event(ctx, run, eventKind, event); err != nil {
		h.InternalError(w, r, "windows_request", err)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(expires.Add(5 * time.Second))
	select {
	case result := <-item.done:
		httpx.HttpResponse(w, 200, result)
	case <-ctx.Done():
		httpx.HttpResponseError(w, r, 504, "windows_desktop_unavailable_or_timed_out")
	}
}

func (h *Handler) claim(w http.ResponseWriter, r *http.Request) {
	run, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	h.mu.Lock()
	item := h.current[run.Workspace]
	if run.Status != "running" || run.Stop || item == nil || item.run != run.ID {
		h.mu.Unlock()
		httpx.HttpResponse(w, 200, struct{}{})
		return
	}
	project := isProject(item.Kind)
	parameter := "action"
	if project {
		parameter = "project"
	}
	if item.claimed || time.Until(item.expires) <= time.Second || r.URL.Query().Get(parameter) != item.ID {
		h.mu.Unlock()
		httpx.HttpResponse(w, 200, struct{}{})
		return
	}
	item.claimed = true
	claimed, lease := item.action, time.Until(item.expires).Milliseconds()
	h.mu.Unlock()
	httpx.HttpResponse(w, 200, struct {
		action
		Lease int64 `json:"lease_ms"`
	}{claimed, lease})
}

func (h *Handler) complete(w http.ResponseWriter, r *http.Request) {
	run, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	var result struct {
		Status  string `json:"status"`
		Title   string `json:"title,omitempty"`
		Width   int    `json:"width,omitempty"`
		Height  int    `json:"height,omitempty"`
		Image   string `json:"image,omitempty"`
		Content string `json:"content,omitempty"`
		Next    *int   `json:"next_offset,omitempty"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 250<<10)
	if err := json.NewDecoder(r.Body).Decode(&result); err != nil || len(result.Image) > 225<<10 || len(result.Content) > 48<<10 ||
		(result.Status != "ok" && result.Status != "denied" && result.Status != "failed") {
		httpx.HttpResponseError(w, r, 400, "invalid_windows_result")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	item := h.current[run.Workspace]
	if run.Status != "running" || run.Stop || item == nil || item.run != run.ID ||
		!item.claimed || item.completed || !time.Now().Before(item.expires) || item.ID != mux.Vars(r)["action"] {
		httpx.HttpResponseError(w, r, 409, "windows_action_expired")
		return
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		h.InternalError(w, r, "windows_result", err)
		return
	}
	select {
	case item.done <- encoded:
		item.completed = true
		w.WriteHeader(204)
	default:
		httpx.HttpResponseError(w, r, 409, "windows_action_expired")
	}
}
