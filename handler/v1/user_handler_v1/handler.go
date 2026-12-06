package user_handler_v1

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/infra/hermes"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

type Handler struct {
	*handler.BaseHandler
	providerUpdates middleware.RateLimiter
}

func NewHandler(base *handler.BaseHandler) *Handler { return &Handler{BaseHandler: base} }

func (h *Handler) RegisterRoutes(router *mux.Router) {
	router.HandleFunc("/me", h.profile).Methods(http.MethodGet, http.MethodHead)
	router.HandleFunc("/settings", h.settings).Methods(http.MethodPatch)
	router.HandleFunc("/models", h.models).Methods(http.MethodGet, http.MethodHead)
	router.HandleFunc("/providers/{provider}", h.configureProvider).Methods(http.MethodPut)
}

func (h *Handler) profile(w http.ResponseWriter, r *http.Request) {
	user := middleware.CurrentUser(r)
	profile, err := h.Store.Users.Get_Profile(r.Context(), user)
	if err != nil {
		h.InternalError(w, r, "read_settings", err)
		return
	}
	workspace, found := h.Workspaces.Get(user.Workspace)
	profile.WorkspaceFiles = found && workspace.Files != nil
	profile.ProviderSetup = found && workspace.CanConfigureProviders()
	profile.LocalProject = h.SupportsLocalProject(user.Workspace)
	profile.Audio = map[string]bool{"transcription": h.Audio.GroqKey != "", "speech": h.Audio.OpenAIKey != ""}
	httpx.HttpResponse(w, http.StatusOK, profile)
}

func (h *Handler) configureProvider(w http.ResponseWriter, r *http.Request) {
	user := middleware.CurrentUser(r)
	workspace, found := h.Workspaces.Get(user.Workspace)
	if !found || !workspace.CanConfigureProviders() {
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "provider_setup_disabled")
		return
	}
	if !h.providerUpdates.Allow(user.ID, 8, time.Minute) {
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	var payload struct {
		Key string `json:"api_key"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if !httpx.HttpParse(w, r, &payload) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	models, err := workspace.ConfigureProvider(ctx, mux.Vars(r)["provider"], strings.TrimSpace(payload.Key))
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		httpx.HttpResponse(w, http.StatusOK, models)
	case errors.Is(err, hermes.ErrInvalidProviderKey), errors.Is(err, hermes.ErrProviderKeyRejected), errors.Is(err, hermes.ErrProviderNoModels):
		httpx.HttpResponseError(w, r, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, hermes.ErrProviderUnavailable):
		httpx.HttpResponseError(w, r, http.StatusBadGateway, err.Error())
	default:
		h.InternalError(w, r, "configure_provider", err)
	}
}

func (h *Handler) settings(w http.ResponseWriter, r *http.Request) {
	var preferences models.Preferences
	if !httpx.HttpParse(w, r, &preferences) {
		return
	}
	if len(preferences.Model) > 200 || len(preferences.Provider) > 80 || len(preferences.Language) > 20 {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_settings")
		return
	}
	if err := h.Store.Users.Update_Settings(r.Context(), middleware.CurrentUser(r).ID, preferences); err != nil {
		h.InternalError(w, r, "save_settings", err)
		return
	}
	httpx.HttpResponse(w, http.StatusOK, preferences)
}

func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	workspace, found := h.Workspaces.Get(middleware.CurrentUser(r).Workspace)
	if !found {
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "workspace_unavailable")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	options, err := workspace.Models(ctx, h.CatalogCache)
	if err != nil {
		httpx.HttpResponseError(w, r, http.StatusBadGateway, "hermes_models_unavailable")
		return
	}
	httpx.HttpResponse(w, http.StatusOK, options)
}
