package audio_handler_v1

import (
	"bytes"

	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

const audioLimit = 4 << 20

var audioClient = &http.Client{Timeout: 45 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type Handler struct {
	*handler.BaseHandler
	slots chan struct{}
	rate  middleware.RateLimiter
}

func NewHandler(base *handler.BaseHandler) *Handler {
	return &Handler{BaseHandler: base, slots: make(chan struct{}, 4)}
}

func (h *Handler) RegisterRoutes(router *mux.Router) {
	router.HandleFunc("/audio/transcriptions", h.transcribe).Methods(http.MethodPost)
	router.HandleFunc("/audio/text", h.voiceText).Methods(http.MethodPost)
	router.HandleFunc("/audio/conversation", h.conversation).Methods(http.MethodPost)
	router.HandleFunc("/runs/{run}/speech", h.speech).Methods(http.MethodPost)
}

func (h *Handler) conversation(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Text    string                    `json:"text"`
		Active  bool                      `json:"active"`
		Improve bool                      `json:"improve"`
		Recent  []models.ConversationTurn `json:"recent"`
	}
	if !httpx.HttpParse(w, r, &request) {
		return
	}
	result := hermes.VoiceTurn{}
	if h.LiveVoice != nil && len(request.Recent) <= 3 && h.rate.Allow(middleware.CurrentUser(r).ID+":voice-turn", 30, time.Minute) {
		for _, turn := range request.Recent {
			if utf8.RuneCountInString(turn.Input) > 500 || utf8.RuneCountInString(turn.Output) > 500 {
				httpx.HttpResponse(w, http.StatusOK, result)
				return
			}
		}
		result = h.LiveVoice.LiveVoice(r.Context(), request.Text, request.Recent, request.Active, request.Improve)
	}
	httpx.HttpResponse(w, http.StatusOK, result)
}

func (h *Handler) voiceText(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Text   string `json:"text"`
		Spoken bool   `json:"spoken"`
	}
	if !httpx.HttpParse(w, r, &request) {
		return
	}
	text := ""
	if request.Text != "" && h.VoiceText != nil &&
		h.rate.Allow(middleware.CurrentUser(r).ID+":voice-text", 20, time.Minute) {
		text = h.VoiceText(r.Context(), request.Text, request.Spoken)
	}
	httpx.HttpResponse(w, http.StatusOK, map[string]string{"text": text})
}

func (h *Handler) transcribe(w http.ResponseWriter, r *http.Request) {
	if h.Audio.GroqKey == "" {
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "transcription_not_configured")
		return
	}
	if !h.rate.Allow(middleware.CurrentUser(r).ID+":stt", 10, time.Minute) {
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "audio_capacity_exceeded")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, audioLimit)
	wav, err := io.ReadAll(r.Body)
	if err != nil {
		httpx.HttpResponseError(w, r, http.StatusRequestEntityTooLarge, "audio_too_large")
		return
	}
	if len(wav) < 44 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "wav_required")
		return
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "recording.wav")
	if err != nil {
		h.InternalError(w, r, "encode_transcription_request", err)
		return
	}
	_, _ = part.Write(wav)
	_ = writer.WriteField("model", "whisper-large-v3-turbo")
	_ = writer.Close()
	response, ok := audioRequest(w, r, "https://api.groq.com/openai/v1/audio/transcriptions", h.Audio.GroqKey, writer.FormDataContentType(), &body)
	if !ok {
		return
	}
	defer response.Body.Close()
	var result struct {
		Text string `json:"text"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result) != nil {
		httpx.HttpResponseError(w, r, http.StatusBadGateway, "invalid_transcription_response")
		return
	}
	httpx.HttpResponse(w, http.StatusOK, result)
}

func (h *Handler) speech(w http.ResponseWriter, r *http.Request) {
	v, ok := h.OwnedRun(w, r)
	if !ok {
		return
	}
	if h.Audio.OpenAIKey == "" {
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "speech_not_configured")
		return
	}
	if !h.rate.Allow(middleware.CurrentUser(r).ID+":tts", 10, time.Minute) {
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	if v.Status != "completed" || strings.TrimSpace(v.Output) == "" || utf8.RuneCountInString(v.Output) > 4000 {
		httpx.HttpResponseError(w, r, http.StatusConflict, "speech_requires_short_completed_answer")
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.Header().Set("Retry-After", "5")
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "audio_capacity_exceeded")
		return
	}
	body, _ := json.Marshal(map[string]string{
		"model": "gpt-4o-mini-tts", "voice": "alloy", "input": v.Output, "response_format": "wav",
	})
	response, ok := audioRequest(w, r, "https://api.openai.com/v1/audio/speech", h.Audio.OpenAIKey, "application/json", bytes.NewReader(body))
	if !ok {
		return
	}
	defer response.Body.Close()
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "audio/") {
		httpx.HttpResponseError(w, r, http.StatusBadGateway, "invalid_speech_response")
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(45 * time.Second))
	_, _ = io.Copy(w, io.LimitReader(response.Body, 16<<20))
}

func audioRequest(w http.ResponseWriter, r *http.Request, endpoint, key, contentType string, body io.Reader) (*http.Response, bool) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, body)
	if err != nil {
		httpx.HttpResponseError(w, r, http.StatusBadGateway, "audio_provider_unavailable")
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", contentType)
	response, err := audioClient.Do(req)
	if err != nil {
		httpx.HttpResponseError(w, r, http.StatusBadGateway, "audio_provider_unavailable")
		return nil, false
	}
	if response.StatusCode != 200 {
		response.Body.Close()
		if response.StatusCode == 429 {
			httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "audio_provider_rate_limited")
		} else {
			httpx.HttpResponseError(w, r, http.StatusBadGateway, "audio_provider_error")
		}
		return nil, false
	}
	return response, true
}
