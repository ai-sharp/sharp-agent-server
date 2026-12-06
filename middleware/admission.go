package middleware

import (
	"context"
	"net/http"
	"sync"

	"github.com/gorilla/mux"

	"sharp-agent-server/pkg/httpx"
)

type admissionKey struct{}

func AdmissionMiddleware(limit int) mux.MiddlewareFunc {
	slots := make(chan struct{}, limit)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if route := mux.CurrentRoute(r); route != nil && route.GetName() == "health" {
				next.ServeHTTP(w, r)
				return
			}
			select {
			case slots <- struct{}{}:
				release := sync.OnceFunc(func() { <-slots })
				defer release()
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), admissionKey{}, release)))
			default:
				w.Header().Set("Retry-After", "1")
				httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "http_capacity_exceeded")
			}
		})
	}
}

func ReleaseAdmission(ctx context.Context) {
	if release, ok := ctx.Value(admissionKey{}).(func()); ok {
		release()
	}
}

type StreamLimit struct {
	mu       sync.Mutex
	byUser   map[string]int
	total    int
	maxTotal int
	maxUser  int
}

func NewStreamLimit(total, perUser int) *StreamLimit {
	return &StreamLimit{byUser: make(map[string]int), maxTotal: total, maxUser: perUser}
}

func (s *StreamLimit) Acquire(user string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= s.maxTotal || s.byUser[user] >= s.maxUser {
		return false
	}
	s.total++
	s.byUser[user]++
	return true
}

func (s *StreamLimit) Release(user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.total--
	if s.byUser[user] == 1 {
		delete(s.byUser, user)
	} else {
		s.byUser[user]--
	}
}
