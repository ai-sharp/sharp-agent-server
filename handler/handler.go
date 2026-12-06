package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/gorilla/mux"

	"sharp-agent-server/config"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
	"sharp-agent-server/infra/store/sqlite/usecase"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

type BaseHandler struct {
	Db           *sql.DB
	Store        store.Storage
	UseCase      usecase.UseCase
	Workspaces   *hermes.Workspaces
	Audio        config.Audio
	VoiceText    func(context.Context, string, bool) string
	LiveVoice    *hermes.MetadataWorker
	CatalogCache hermes.CatalogCache
	WindowsKeys  map[string]string
	Log          *slog.Logger
	AttachmentQuotaBytes int64
}

func (h *BaseHandler) SupportsLocalProject(workspace string) bool {
	return h.WindowsKeys[workspace] != ""
}

func (h *BaseHandler) InternalError(w http.ResponseWriter, r *http.Request, operation string, err error) {
	h.Log.Error("request failed", "operation", operation, "error_type", fmt.Sprintf("%T", err))
	httpx.HttpResponseError(w, r, http.StatusInternalServerError, "internal_error")
}

func (h *BaseHandler) OwnedRun(w http.ResponseWriter, r *http.Request) (models.Run, bool) {
	id := mux.Vars(r)["run"]
	if !httpx.ValidID(id) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "run_not_found")
		return models.Run{}, false
	}
	run, err := h.Store.Runs.Get_RunByUser(r.Context(), id, middleware.CurrentUser(r).ID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.HttpResponseError(w, r, http.StatusNotFound, "run_not_found")
	case err != nil:
		h.InternalError(w, r, "read_run", err)
	default:
		return run, true
	}
	return models.Run{}, false
}
