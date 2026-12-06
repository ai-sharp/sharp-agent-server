package v1

import (
	"net/http"

	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/handler/v1/attachment_handler_v1"
	"sharp-agent-server/handler/v1/audio_handler_v1"
	"sharp-agent-server/handler/v1/auth_handler_v1"
	"sharp-agent-server/handler/v1/chat_handler_v1"
	"sharp-agent-server/handler/v1/run_handler_v1"
	"sharp-agent-server/handler/v1/user_handler_v1"
	"sharp-agent-server/handler/v1/windows_handler_v1"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

func RegisterRoutes(router *mux.Router, base *handler.BaseHandler) {
	version := func(w http.ResponseWriter, _ *http.Request) {
		httpx.HttpResponse(w, http.StatusOK, map[string]string{"version": "v1"})
	}
	router.HandleFunc("/api/v1", version).Methods(http.MethodGet, http.MethodHead)
	v1 := router.PathPrefix("/api/v1/").Subrouter()
	v1.HandleFunc("/", version).Methods(http.MethodGet, http.MethodHead)
	private := v1.NewRoute().Subrouter()
	private.Use(middleware.AuthenticatedMiddleware(base.Store))

	auth_handler_v1.NewHandler(base).RegisterRoutes(v1, private)
	chat_handler_v1.NewHandler(base).RegisterRoutes(private)
	run_handler_v1.NewHandler(base).RegisterRoutes(private)
	user_handler_v1.NewHandler(base).RegisterRoutes(private)
	attachment_handler_v1.NewHandler(base).RegisterRoutes(private)
	audio_handler_v1.NewHandler(base).RegisterRoutes(private)
	windows_handler_v1.Register(router, private, base)

}
