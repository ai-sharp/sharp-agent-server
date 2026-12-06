package hermes

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	catalogTTL      = time.Minute
	staleCatalogTTL = 5 * time.Minute
	maxCatalogBytes = 256 << 10
)

type CatalogCache interface {
	Get(context.Context, string) ([]byte, error)
	Set(context.Context, string, []byte, time.Duration) error
}

type modelCatalog struct {
	lock       chan struct{}
	key        string
	value      []ModelChoice
	freshUntil time.Time
	staleUntil time.Time
	retryAfter time.Time
	lastErr    error
}

func newModelCatalog(id, origin string) *modelCatalog {
	key := fmt.Sprintf("sharp:models:v2:%x", sha256.Sum256([]byte(id+"\x00"+origin)))
	return &modelCatalog{lock: make(chan struct{}, 1), key: key}
}

func (w Workspace) Models(ctx context.Context, shared CatalogCache) ([]ModelChoice, error) {
	models, err := w.cachedModels(ctx, shared)
	configured, configErr := w.configuredModels()
	if configErr != nil {
		return nil, configErr
	}
	if len(configured) == 0 {
		return models, err
	}
	managed := make(map[string]bool)
	catalog := make(map[[2]string]ModelChoice, len(models))
	for _, model := range models {
		catalog[[2]string{strings.TrimPrefix(model.Provider, "custom:"), model.Model}] = model
	}
	for i, model := range configured {
		name := strings.TrimPrefix(model.Provider, "custom:")
		managed[name] = true
		if info, ok := catalog[[2]string{name, model.Model}]; ok {
			info.Provider = model.Provider
			configured[i] = info
		}
	}
	for _, model := range models {
		if !managed[strings.TrimPrefix(model.Provider, "custom:")] {
			configured = append(configured, model)
		}
	}
	return configured, nil
}

func (w Workspace) cachedModels(ctx context.Context, shared CatalogCache) ([]ModelChoice, error) {
	catalog := w.catalog
	select {
	case catalog.lock <- struct{}{}:
		defer func() { <-catalog.lock }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	now := time.Now()
	if now.Before(catalog.freshUntil) {
		return catalog.value, nil
	}
	if now.Before(catalog.retryAfter) {
		return catalog.onError(now)
	}
	if shared != nil {
		data, err := shared.Get(ctx, catalog.key)
		var models []ModelChoice
		if err == nil && len(data) <= maxCatalogBytes && json.Unmarshal(data, &models) == nil && models != nil {
			catalog.store(models, 15*time.Second, staleCatalogTTL-catalogTTL)
			return models, nil
		}
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	models, err := w.Client.Models(call)
	if err != nil {
		now := time.Now()
		catalog.lastErr, catalog.retryAfter = err, now.Add(5*time.Second)
		return catalog.onError(now)
	}
	data, _ := json.Marshal(models)
	if len(data) <= maxCatalogBytes {
		catalog.store(models, catalogTTL, staleCatalogTTL)
		if shared != nil {
			_ = shared.Set(ctx, catalog.key, data, catalogTTL)
		}
	}
	return models, nil
}

func (c *modelCatalog) store(models []ModelChoice, fresh, stale time.Duration) {
	now := time.Now()
	c.value, c.freshUntil, c.staleUntil = models, now.Add(fresh), now.Add(stale)
	c.lastErr, c.retryAfter = nil, time.Time{}
}

func (c *modelCatalog) onError(now time.Time) ([]ModelChoice, error) {
	if now.Before(c.staleUntil) {
		return c.value, nil
	}
	return nil, c.lastErr
}
