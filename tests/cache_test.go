package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"sharp-agent-server/config"
	"sharp-agent-server/infra/cache"
	"sharp-agent-server/infra/hermes"
)

func TestModelCatalogCoalescesRequests(t *testing.T) {
	testModelCatalog(t, "")
}

func TestRedisModelCatalogAndFallback(t *testing.T) {
	address := os.Getenv("SHARP_TEST_REDIS_URL")
	if address == "" {
		t.Skip("set SHARP_TEST_REDIS_URL to test with a Redis server")
	}
	testModelCatalog(t, address)
}

func testModelCatalog(t *testing.T, address string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		fmt.Fprint(w, `{"providers":[{"slug":"fixture","models":["test-model"]}]}`)
	}))
	defer upstream.Close()
	spaces := []config.Workspace{{ID: "test", Title: "Catalog", Origin: upstream.URL, Key: "fixture"}}
	f := newFixture(t, ctx, spaces)
	newWorkspace := func() hermes.Workspace {
		t.Helper()
		workspaces, err := hermes.NewWorkspaces(ctx, spaces, f.store)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(workspaces.Close)
		workspace, _ := workspaces.Get("test")
		return workspace
	}

	var shared hermes.CatalogCache
	var redisCache *cache.Redis
	if address != "" {
		var err error
		redisCache, err = cache.NewRedis(address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = redisCache.Close() })
		shared = redisCache
		var probeErr error
		for range 20 {
			probeErr = redisCache.Set(ctx, "sharp:probe:"+upstream.URL, []byte("ok"), time.Second)
			if probeErr == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if probeErr != nil {
			t.Fatal(probeErr)
		}
	}
	workspace := newWorkspace()
	read := func(workspace hermes.Workspace) error {
		models, err := workspace.Models(ctx, shared)
		if err != nil {
			return err
		}
		if len(models) != 1 || models[0].Model != "test-model" {
			return fmt.Errorf("unexpected model catalog: %v", models)
		}
		return nil
	}
	start := make(chan struct{})
	results := make(chan error, 12)
	for range cap(results) {
		go func() {
			<-start
			results <- read(workspace)
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("concurrent cache miss called Hermes %d times", calls)
	}
	if redisCache != nil {
		if err := read(newWorkspace()); err != nil {
			t.Fatal(err)
		}
		if calls := upstreamCalls.Load(); calls != 1 {
			t.Fatalf("a fresh workspace missed the Redis cache: %d calls", calls)
		}
		if err := redisCache.Close(); err != nil {
			t.Fatal(err)
		}
		if err := read(newWorkspace()); err != nil {
			t.Fatal(err)
		}
		if calls := upstreamCalls.Load(); calls != 2 {
			t.Fatalf("Redis failure did not fall back to Hermes: %d calls", calls)
		}
	}
}
