package middleware

import (
	"sync"
	"time"
)

type rateWindow struct {
	count int
	until time.Time
}

type RateLimiter struct {
	mu      sync.Mutex
	entries map[string]rateWindow
}

func (l *RateLimiter) Allow(key string, limit int, period time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.entries == nil {
		l.entries = make(map[string]rateWindow)
	}
	now := time.Now()
	if len(l.entries) >= 4096 {
		for key, window := range l.entries {
			if !now.Before(window.until) {
				delete(l.entries, key)
			}
		}
		if _, exists := l.entries[key]; !exists && len(l.entries) >= 4096 {
			return false
		}
	}
	window := l.entries[key]
	if !now.Before(window.until) {
		window = rateWindow{until: now.Add(period)}
	}
	window.count++
	l.entries[key] = window
	return window.count <= limit
}
