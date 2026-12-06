package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"sharp-agent-server/infra/hermes"
)

func TestHermesSSE(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": keepalive\r\n\r\ndata: {\"event\":\"message.delta\",\r\ndata: \"delta\":\"word\"}\r\n\r\n"+
			"event: tool.completed\ndata: {\"tool\":\"terminal\"}\n\n")
	}))
	defer upstream.Close()

	client, err := hermes.New(upstream.URL, "key")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	err = client.Events(context.Background(), "run_test", func(event hermes.Event) error {
		names = append(names, event.Type)
		return nil
	})
	if err != nil || !reflect.DeepEqual(names, []string{"message.delta", "tool.completed"}) {
		t.Fatalf("events %v, error %v", names, err)
	}
}

func TestDeployedHermesCapabilities(t *testing.T) {
	origin := os.Getenv("SHARP_TEST_HERMES_ORIGIN")
	if origin == "" {
		t.Skip("set SHARP_TEST_HERMES_ORIGIN and SHARP_TEST_HERMES_KEY for a real gateway")
	}
	client, err := hermes.New(origin, os.Getenv("SHARP_TEST_HERMES_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Capabilities(ctx); err != nil {
		t.Fatal(err)
	}
}
