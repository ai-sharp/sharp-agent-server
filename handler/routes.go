package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/gorilla/mux"

	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

func NewRouter(base *BaseHandler, maxRequests int) *mux.Router {
	router := mux.NewRouter()
	router.Use(
		middleware.XRequestIdMiddleware(),
		middleware.SecurityMiddleware(),
		middleware.AdmissionMiddleware(maxRequests),
		middleware.LoggingMiddleware(base.Log),
		middleware.RecoveryMiddleware(base.Log),
	)
	router.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		httpx.HttpResponse(w, http.StatusOK, map[string]string{"status": "ok"})
	}).Methods(http.MethodGet, http.MethodHead).Name("health")
	readiness := make(chan struct{}, 2)
	router.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		select {
		case readiness <- struct{}{}:
			defer func() { <-readiness }()
		default:
			w.Header().Set("Retry-After", "1")
			httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "probe_capacity_exceeded")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := base.Db.PingContext(ctx); err != nil {
			httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "database_unavailable")
			return
		}
		if err := base.Workspaces.Ready(ctx); err != nil {
			httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "hermes_unavailable")
			return
		}
		httpx.HttpResponse(w, http.StatusOK, map[string]string{"status": "ready"})
	}).Methods(http.MethodGet, http.MethodHead)
	return router
}
