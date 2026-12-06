package hermes

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"sharp-agent-server/infra/store/sqlite/models"
)

type Client struct {
	base *url.URL
	key  string
	http *http.Client
}

func New(base, key string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid Hermes origin")
	}
	if strings.TrimSpace(key) == "" || strings.ContainsAny(key, " \t\r\n") {
		return nil, errors.New("invalid Hermes bearer key")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ResponseHeaderTimeout = 20 * time.Second
	return &Client{
		base: u, key: key,
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

type APIError struct{ Status int }

func (e *APIError) Error() string { return fmt.Sprintf("Hermes HTTP %d", e.Status) }

func StatusIs(err error, status int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == status
}

func (c *Client) request(ctx context.Context, method, path, key string, input any, lastEvent ...int64) (*http.Response, error) {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if len(lastEvent) > 0 && lastEvent[0] >= 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(lastEvent[0], 10))
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, &APIError{Status: res.StatusCode}
	}
	return res, nil
}

func (c *Client) json(ctx context.Context, method, path, key string, in, out any) error {
	res, err := c.request(ctx, method, path, key, in)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(res.Body, 65536))
		return err
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out)
}

func (c *Client) Capabilities(ctx context.Context) error {
	var caps struct {
		Endpoints map[string]struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"endpoints"`
	}
	if err := c.json(ctx, http.MethodGet, "/v1/capabilities", "", nil, &caps); err != nil {
		return err
	}
	for _, name := range []string{"runs", "run_status", "run_events", "run_stop", "run_approval"} {
		if caps.Endpoints[name].Path == "" {
			return fmt.Errorf("Hermes capability missing: %s", name)
		}
	}
	return nil
}

type ModelChoice struct {
	Model    string   `json:"model"`
	Provider string   `json:"provider"`
	Efforts  []string `json:"reasoning_efforts,omitempty"`
}

func (c *Client) Models(ctx context.Context) ([]ModelChoice, error) {
	var catalog struct {
		Providers []struct {
			Slug         string   `json:"slug"`
			Models       []string `json:"models"`
			Capabilities map[string]struct {
				Reasoning *bool    `json:"reasoning"`
				Efforts   []string `json:"supported_efforts"`
			} `json:"capabilities"`
		} `json:"providers"`
	}
	response, err := c.request(ctx, http.MethodGet, "/api/model/options?include_unconfigured=false", "", nil)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&catalog); err != nil {
		return nil, err
	}
	models := []ModelChoice{}
	for _, provider := range catalog.Providers {
		if provider.Slug == "" {
			continue
		}
		for _, model := range provider.Models {
			choice := ModelChoice{Model: model, Provider: provider.Slug}
			caps := provider.Capabilities[model]
			if caps.Reasoning == nil || *caps.Reasoning {
				choice.Efforts = caps.Efforts
				if len(choice.Efforts) == 0 {
					choice.Efforts = defaultReasoningEfforts(provider.Slug, model)
				}
			}
			models = append(models, choice)
		}
	}
	return models, nil
}

func defaultReasoningEfforts(provider, model string) []string {
	switch strings.TrimPrefix(provider, "custom:") {
	case "openai-codex":
		return codexReasoningEfforts(model)
	case "sharp-tooken":
		switch model {
		case "gpt-6.2-astra", "gpt-6.2-sol":
			return codexReasoningEfforts(model)
		}
	}
	return nil
}

func codexReasoningEfforts(model string) []string {
	switch {
	case model == "gpt-5.6" || strings.HasPrefix(model, "gpt-5.6-") || model == "gpt-6.2-sol" || model == "gpt-6.2-luna" || model == "gpt-6.2-astra":
		return []string{"low", "medium", "high", "xhigh", "max"}
	case model == "gpt-5.2" || model == "gpt-5.3-codex" || model == "gpt-5.4" || model == "gpt-5.5":
		return []string{"low", "medium", "high", "xhigh"}
	}
	return nil
}

type Input struct {
	Input     string               `json:"input"`
	SessionID string               `json:"session_id"`
	Model     string               `json:"model,omitempty"`
	Provider  string               `json:"provider,omitempty"`
	Options   *models.ModelOptions `json:"model_options,omitempty"`
}

type Run struct {
	ID      string          `json:"run_id"`
	Status  string          `json:"status"`
	Output  string          `json:"output"`
	Error   string          `json:"error"`
	Usage   json.RawMessage `json:"usage,omitempty"`
	Pending json.RawMessage `json:"pending_controls,omitempty"`
	AdmissionID string `json:"admission_id,omitempty"`
	ExecutionGeneration *int `json:"execution_generation,omitempty"`
}

type UnknownResolution struct {
	AdmissionID string `json:"admission_id"`
	Generation int `json:"execution_generation"`
}

// Only the canonical Hermes admission projection proves that execution is paused.
func (r Run) UnknownResolution() *UnknownResolution {
	if r.Status != "unknown" || strings.TrimSpace(r.AdmissionID) == "" || len(r.AdmissionID) > 256 ||
		r.ExecutionGeneration == nil || *r.ExecutionGeneration < 0 {
		return nil
	}
	return &UnknownResolution{AdmissionID: r.AdmissionID, Generation: *r.ExecutionGeneration}
}

func (r Run) Terminal() bool {
	switch r.Status {
	case "completed", "failed", "cancelled", "interrupted", "incomplete":
		return true
	}
	return false
}

func (c *Client) Start(ctx context.Context, key string, input Input) (Run, error) {
	var run Run
	if err := c.json(ctx, http.MethodPost, "/v1/runs", key, input, &run); err != nil {
		return run, err
	}
	if !validRunID(run.ID) {
		return run, errors.New("Hermes returned an invalid run id")
	}
	return run, nil
}

func validRunID(id string) bool {
	return strings.HasPrefix(id, "run_") && len(id) <= 160 && !strings.ContainsAny(id, "/\\%?#\r\n")
}

func (c *Client) RecoverRun(ctx context.Context, key string) (Run, error) {
	var receipt Run
	if err := c.json(ctx, http.MethodPost, "/v1/run-receipt", key, nil, &receipt); err != nil {
		return receipt, err
	}
	if !validRunID(receipt.ID) && !(receipt.ID == "" && receipt.Status == "closed") {
		return receipt, errors.New("Hermes returned an invalid run receipt")
	}
	return receipt, nil
}

func (c *Client) Status(ctx context.Context, id string) (Run, error) {
	var run Run
	err := c.json(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(id), "", nil, &run)
	return run, err
}

func (c *Client) Stop(ctx context.Context, id string) error {
	return c.json(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(id)+"/stop", "", nil, nil)
}

func (c *Client) ResolveUnknown(ctx context.Context, id string, resolution UnknownResolution) error {
	return c.json(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(id)+"/resolve-unknown", "", resolution, nil)
}

type Decision struct {
	RequestID  string `json:"request_id"`
	Generation int    `json:"execution_generation"`
	Choice     string `json:"choice"`
}

func (c *Client) Approve(ctx context.Context, id string, decision Decision) error {
	return c.json(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(id)+"/approval", "", decision, nil)
}

type Clarification struct {
	RequestID  string `json:"request_id"`
	Generation int    `json:"execution_generation"`
	Answer     string `json:"answer"`
}

func (c *Client) Clarify(ctx context.Context, id string, answer Clarification) error {
	return c.json(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(id)+"/clarify", "", answer, nil)
}

func (c *Client) Steer(ctx context.Context, id, text string) error {
	return c.json(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(id)+"/steer", "", map[string]string{"text": text}, nil)
}

type Event struct {
	Type string
	Data json.RawMessage
	Seq  *int64
}

func (c *Client) Events(ctx context.Context, id string, emit func(Event) error) error {
	return c.EventsAfter(ctx, id, -1, emit)
}

// EventsAfter resumes the Hermes stream after the last successfully stored sequence.
func (c *Client) EventsAfter(ctx context.Context, id string, after int64, emit func(Event) error) error {
	res, err := c.request(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(id)+"/events", "", nil, after)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return readEvents(res.Body, emit)
}

func readEvents(stream io.Reader, emit func(Event) error) error {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var event Event
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if len(event.Data) != 0 && !json.Valid(event.Data) {
				return errors.New("invalid Hermes event JSON")
			}
			if len(event.Data) != 0 {
				if event.Type == "" || event.Type == "message" {
					var body struct {
						Event string `json:"event"`
					}
					_ = json.Unmarshal(event.Data, &body)
					event.Type = body.Event
				}
				if event.Type != "" {
					if err := emit(event); err != nil {
						return err
					}
				}
			}
			event = Event{}
		case strings.HasPrefix(line, "id:"):
			value := strings.TrimSpace(line[len("id:"):])
			if value == "" {
				event.Seq = nil
				continue
			}
			seq, err := strconv.ParseInt(value, 10, 64)
			if err != nil || seq < 0 {
				return errors.New("invalid Hermes event sequence")
			}
			event.Seq = &seq
		case strings.HasPrefix(line, "event:"):
			event.Type = strings.TrimSpace(line[len("event:"):])
		case strings.HasPrefix(line, "data:"):
			if len(event.Data) > 0 {
				event.Data = append(event.Data, '\n')
			}
			event.Data = append(event.Data, strings.TrimPrefix(line[len("data:"):], " ")...)
			if len(event.Data) > 1<<20 {
				return errors.New("Hermes event exceeds the size limit")
			}
		}
	}
	return scanner.Err()
}
