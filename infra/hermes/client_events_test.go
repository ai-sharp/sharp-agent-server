package hermes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHermesSSESequenceAndResume(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Last-Event-ID"); got != "0" {
			t.Errorf("Last-Event-ID = %q; want 0", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "id: 1\ndata: {\"event\":\"message.delta\",\"delta\":\"next\"}\n\n")
	}))
	defer server.Close()
	client, err := New(server.URL, "key")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := client.EventsAfter(context.Background(), "run_test", 0, func(event Event) error {
		calls++
		if event.Seq == nil || *event.Seq != 1 || event.Type != "message.delta" {
			t.Errorf("unexpected event: %+v", event)
		}
		return nil
	}); err != nil || calls != 1 {
		t.Fatalf("resume: calls=%d err=%v", calls, err)
	}
}

func TestHermesSSEMalformedFrameIsNotSilentlySkipped(t *testing.T) {
	err := readEvents(strings.NewReader("id: 2\ndata: broken\n\n"), func(Event) error {
		t.Fatal("invalid event delivered")
		return nil
	})
	if err == nil {
		t.Fatal("malformed frame did not fail")
	}
}
