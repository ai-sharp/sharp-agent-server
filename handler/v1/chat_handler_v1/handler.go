package chat_handler_v1

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

type Handler struct {
	*handler.BaseHandler
}

func NewHandler(base *handler.BaseHandler) *Handler { return &Handler{BaseHandler: base} }

func (h *Handler) RegisterRoutes(router *mux.Router) {
	router.HandleFunc("/chats", h.getChats).Methods(http.MethodGet, http.MethodHead)
	router.HandleFunc("/chats", h.createChat).Methods(http.MethodPost)
	router.HandleFunc("/chats/{chat}", h.getChat).Methods(http.MethodGet)
	router.HandleFunc("/chats/{chat}/tasks", h.getChats).Methods(http.MethodGet)
	router.HandleFunc("/chats/{chat}", h.updateChat).Methods(http.MethodPatch)
	router.HandleFunc("/chats/{chat}", h.deleteChat).Methods(http.MethodDelete)
}

type chatPreferences struct {
	Title      *string          `json:"title"`
	Temporary  *bool            `json:"temporary"`
	WorkMode   *bool            `json:"work_mode"`
	ParentChat string           `json:"parent_chat_id"`
	AutoTitle  bool             `json:"auto_title"`
	Settings   *json.RawMessage `json:"settings"`
}

func validTitle(title *string) bool {
	if title == nil {
		return false
	}
	*title = strings.TrimSpace(*title)
	return *title != "" && len(*title) <= 320
}

func (h *Handler) createChat(w http.ResponseWriter, r *http.Request) {
	var payload chatPreferences
	if !httpx.HttpParse(w, r, &payload) {
		return
	}
	if !validTitle(payload.Title) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_title")
		return
	}

	user := middleware.CurrentUser(r)
	id := r.Header.Get("Idempotency-Key")
	if id == "" {
		id = uuid.NewString()
	} else if !httpx.ValidID(id) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "idempotency_key_must_be_uuid")
		return
	}
	chat := models.Chat{ID: id, Workspace: user.Workspace, Title: *payload.Title, ParentChat: payload.ParentChat,
		AutoTitle: payload.AutoTitle && payload.ParentChat == "",
		Temporary: payload.Temporary != nil && *payload.Temporary, WorkMode: payload.WorkMode == nil || *payload.WorkMode}
	chat, err := h.Store.Chats.Create_Chat(r.Context(), chat, user.ID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.HttpResponseError(w, r, http.StatusConflict, "chat_unavailable")
		return
	}
	if err != nil {
		h.InternalError(w, r, "create_chat", err)
		return
	}
	httpx.HttpResponse(w, http.StatusCreated, chat)
}

func (h *Handler) getChat(w http.ResponseWriter, r *http.Request) {
	chat, err := h.Store.Chats.Get_Chat(r.Context(), mux.Vars(r)["chat"], middleware.CurrentUser(r).ID)
	h.chatResponse(w, r, chat, err)
}

func (h *Handler) updateChat(w http.ResponseWriter, r *http.Request) {
	var payload chatPreferences
	if !httpx.HttpParse(w, r, &payload) {
		return
	}
	if payload.Title != nil && !validTitle(payload.Title) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_title")
		return
	}
	if payload.Settings != nil {
		var settings map[string]string
		if len(*payload.Settings) > 4096 || json.Unmarshal(*payload.Settings, &settings) != nil {
			httpx.HttpResponseError(w, r, 400, "invalid_chat_settings")
			return
		}
		for key := range settings {
			if key != "project_folder" && key != "provider" && key != "model" {
				httpx.HttpResponseError(w, r, 400, "invalid_chat_settings")
				return
			}
		}
		if _, err := h.Db.ExecContext(r.Context(), `UPDATE chats SET settings = ? WHERE id = ? AND user_id = ?`, string(*payload.Settings), mux.Vars(r)["chat"], middleware.CurrentUser(r).ID); err != nil {
			h.InternalError(w, r, "update_chat_settings", err)
			return
		}
	}
	chat, err := h.Store.Chats.Update_Chat(r.Context(), mux.Vars(r)["chat"], middleware.CurrentUser(r).ID,
		payload.Title, payload.Temporary, payload.WorkMode)
	h.chatResponse(w, r, chat, err)
}

func (h *Handler) chatResponse(w http.ResponseWriter, r *http.Request, chat models.Chat, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.HttpResponseError(w, r, http.StatusNotFound, "chat_not_found")
	case err != nil:
		h.InternalError(w, r, "read_chat", err)
	default:
		httpx.HttpResponse(w, http.StatusOK, chat)
	}
}

func (h *Handler) deleteChat(w http.ResponseWriter, r *http.Request) {
	changed, err := h.Store.Chats.Delete_Chat(r.Context(), mux.Vars(r)["chat"], middleware.CurrentUser(r).ID)
	switch {
	case err != nil:
		h.InternalError(w, r, "delete_chat", err)
	case !changed:
		httpx.HttpResponseError(w, r, http.StatusConflict, "chat_unavailable")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Handler) getChats(w http.ResponseWriter, r *http.Request) {
	parent := mux.Vars(r)["chat"]
	if parent != "" && !httpx.ValidID(parent) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "chat_not_found")
		return
	}
	chats, err := h.Store.Chats.Get_ChatsByUser(r.Context(), middleware.CurrentUser(r).ID, parent)
	if err != nil {
		h.InternalError(w, r, "read_chats", err)
		return
	}
	httpx.HttpResponse(w, http.StatusOK, chats)
}
