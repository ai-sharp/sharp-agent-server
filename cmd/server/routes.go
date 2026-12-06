package main

import (
	"net/http"

	"sharp-agent-server/handler"
	"sharp-agent-server/handler/v1"
)

func (s *httpServer) routes() http.Handler {
	router := handler.NewRouter(s.base, s.maxHTTP)
	if s.inference != nil {
		router.PathPrefix("/internal/qwen/").Handler(s.inference)
	}
	v1.RegisterRoutes(router, s.base)
	return router
}
