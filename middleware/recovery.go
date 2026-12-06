package middleware

import (
	"log/slog"
	"net/http"

	"github.com/gorilla/mux"

	"sharp-agent-server/pkg/httpx"
)

func RecoveryMiddleware(log *slog.Logger) mux.MiddlewareFunc {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if failure := recover(); failure != nil {
					log.Error("http request failed", "request_id", w.Header().Get("X-Request-ID"))
					if written, ok := w.(*responseWriter); !ok || written.status == 0 {
						httpx.HttpResponseError(w, r, http.StatusInternalServerError, "internal_error")
					}
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
