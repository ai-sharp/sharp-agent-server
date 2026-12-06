package auth_handler_v1

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/authtoken"
	"sharp-agent-server/pkg/httpx"
)

type Handler struct {
	*handler.BaseHandler
	dummyHash    string
	login        middleware.RateLimiter
	loginPeer    middleware.RateLimiter
	registration middleware.RateLimiter
	slots        chan struct{}
}

func NewHandler(base *handler.BaseHandler) *Handler {
	dummy, _ := authtoken.NewPassword(rand.Text())
	return &Handler{BaseHandler: base, dummyHash: dummy, slots: make(chan struct{}, 4)}
}

func (h *Handler) RegisterRoutes(public, private *mux.Router) {
	public.HandleFunc("/login", h.signIn).Methods(http.MethodPost)
	public.HandleFunc("/register", h.register).Methods(http.MethodPost)
	methodNotAllowed := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
	public.HandleFunc("/login", methodNotAllowed)
	public.HandleFunc("/register", methodNotAllowed)
	private.HandleFunc("/logout", h.signOut).Methods(http.MethodPost)
}

func (h *Handler) signIn(w http.ResponseWriter, r *http.Request) {
	// Limit password hashing across rotating usernames as well as by account.
	// Do not trust caller-controlled forwarded-IP headers. Behind Caddy this
	// is a shared proxy-peer budget, which is deliberately conservative.
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if !h.loginPeer.Allow(peer, 60, time.Minute) {
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	var payload struct {
		Email    *string `json:"email"`
		Username string  `json:"username"`
		Password string  `json:"password"`
	}
	if !httpx.HttpParse(w, r, &payload) {
		return
	}
	identity := payload.Username
	if payload.Email != nil {
		if payload.Username != "" {
			httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_json")
			return
		}
		identity = *payload.Email
	}
	username := strings.ToLower(strings.TrimSpace(identity))
	if !authtoken.ValidUsername(username) && !authtoken.ValidEmail(username) {
		httpx.HttpResponseError(w, r, http.StatusUnauthorized, "invalid_credentials")
		return
	}
	length := utf8.RuneCountInString(payload.Password)
	if length > authtoken.MaxPasswordLength {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "password_too_long")
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	if !h.login.Allow(username, 8, time.Minute) {
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}

	user, hash, err := h.Store.Users.Get_UserByUsername(r.Context(), username)
	if errors.Is(err, sql.ErrNoRows) && payload.Email != nil && authtoken.ValidEmail(username) {
		if length < authtoken.MinPasswordLength {
			httpx.HttpResponseError(w, r, http.StatusBadRequest, "registration_password_too_short")
			return
		}
		workspaces := h.Workspaces.OpenRegistrationIDs()
		if len(workspaces) == 0 {
			httpx.HttpResponseError(w, r, http.StatusConflict, "registration_no_workspace")
			return
		}
		if !h.registration.Allow(":open", max(8, len(workspaces)), time.Minute) {
			httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
			return
		}
		if h.createAccount(w, r, username, payload.Password, workspaces) {
			return
		}
		user, hash, err = h.Store.Users.Get_UserByUsername(r.Context(), username)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.HttpResponseError(w, r, http.StatusConflict, "registration_no_workspace")
			return
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		hash = h.dummyHash
	} else if err != nil {
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "database_unavailable")
		return
	}
	if !authtoken.CheckPassword(hash, payload.Password) || err != nil {
		httpx.HttpResponseError(w, r, http.StatusUnauthorized, "invalid_credentials")
		return
	}

	token, digest := authtoken.NewToken()
	expires := time.Now().UTC().Add(24 * time.Hour)
	if err := h.Store.Users.Create_Token(r.Context(), digest, user.ID, expires); err != nil {
		h.InternalError(w, r, "insert_token", err)
		return
	}
	httpx.HttpResponse(w, http.StatusOK, map[string]any{"access_token": token, "expires_at": expires, "user": user})
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Email      string `json:"email"`
		Password   string `json:"password"`
		Invitation string `json:"invitation"`
	}
	if !httpx.HttpParse(w, r, &payload) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(payload.Email))
	if !authtoken.ValidEmail(email) {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_registration")
		return
	}
	switch length := utf8.RuneCountInString(payload.Password); {
	case length < authtoken.MinPasswordLength:
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "registration_password_too_short")
		return
	case length > authtoken.MaxPasswordLength:
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "password_too_long")
		return
	}
	workspace := h.Workspaces.Invitation(payload.Invitation)
	if workspace == "" {
		httpx.HttpResponseError(w, r, http.StatusForbidden, "invalid_invitation")
		return
	}
	if !h.registration.Allow(workspace, 8, time.Minute) {
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	if !h.createAccount(w, r, email, payload.Password, []string{workspace}) {
		httpx.HttpResponseError(w, r, http.StatusConflict, "registration_unavailable")
	}
}

// createAccount returns false when every candidate is occupied or another request created this email.
func (h *Handler) createAccount(w http.ResponseWriter, r *http.Request, email, password string, workspaces []string) bool {
	hash, err := authtoken.NewPassword(password)
	if err != nil {
		h.InternalError(w, r, "hash_password", err)
		return true
	}
	ctx := r.Context()
	tx, err := h.Db.BeginTx(ctx, nil)
	if err != nil {
		h.InternalError(w, r, "begin_registration", err)
		return true
	}
	defer tx.Rollback()
	user := models.User{ID: uuid.NewString(), Username: email}
	token, digest := authtoken.NewToken()
	expires := time.Now().UTC().Add(24 * time.Hour)
	created, err := h.Store.Users.Register(ctx, tx, &user, workspaces, hash, digest, expires)
	if err != nil {
		h.InternalError(w, r, "create_account", err)
		return true
	}
	if !created {
		return false
	}
	if err := tx.Commit(); err != nil {
		h.InternalError(w, r, "commit_registration", err)
		return true
	}
	httpx.HttpResponse(w, http.StatusCreated, map[string]any{"access_token": token, "expires_at": expires, "user": user})
	return true
}

func (h *Handler) signOut(w http.ResponseWriter, r *http.Request) {
	if err := h.Store.Users.Delete_Token(r.Context(), authtoken.Bearer(r)); err != nil {
		h.InternalError(w, r, "revoke_token", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
