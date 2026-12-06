package hermes

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHelperReasoningIsScopedToVoice(t *testing.T) {
	t.Setenv("SHARP_QWEN_MODEL", "qwen-test")
	for _, priority := range []inferencePriority{voicePriority, interactivePriority, metadataPriority} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Model string
				Template map[string]bool `json:"chat_template_kwargs"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Model != "qwen-test" {
				t.Errorf("model payload: %+v %v", payload, err)
			}
			if priority == voicePriority {
				value, ok := payload.Template["enable_thinking"]
				if !ok || value {
					t.Error("voice reasoning was not disabled")
				}
			} else if payload.Template != nil {
				t.Error("non-voice reasoning settings were overwritten")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`)
		}))
		worker := NewMetadataWorker(nil, server.URL, slog.Default())
		var result map[string]any
		err := worker.complete(context.Background(), priority, "system", "input", 20, nil, &result)
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnknownResolutionRequiresCanonicalReceipt(t *testing.T) {
	generation := 0
	for _, state := range []Run{
		{Status: "unknown"},
		{Status: "unknown", AdmissionID: "admission"},
		{Status: "running", AdmissionID: "admission", ExecutionGeneration: &generation},
	} {
		if state.UnknownResolution() != nil {
			t.Fatalf("unsafe unknown resolution: %+v", state)
		}
	}
	state := Run{Status: "unknown", AdmissionID: "admission", ExecutionGeneration: &generation}
	if got := state.UnknownResolution(); got == nil || got.AdmissionID != "admission" || got.Generation != generation {
		t.Fatalf("valid resolution missing: %+v", got)
	}
}

func TestVoiceCorrectionRejectsReversedNegation(t *testing.T) {
	if got := VoiceCorrection("Не удаляй файлы проекта, удали только временный кэш.", "Удали файлы проекта, не удаляй временный кэш."); got != "" {
		t.Fatalf("accepted unsafe prepared transcript: %q", got)
	}
}
