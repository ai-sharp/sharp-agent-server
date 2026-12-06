package attachment_handler_v1

import (
	"database/sql"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"sharp-agent-server/handler"
	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
	"sharp-agent-server/middleware"
	"sharp-agent-server/pkg/httpx"
)

const fileLimit = 20 << 20

var fileNamePattern = regexp.MustCompile(`^[\pL\pN][\pL\pN ._()-]{0,119}$`)

type Handler struct {
	*handler.BaseHandler
	slots chan struct{}
	rate  middleware.RateLimiter
}

func NewHandler(base *handler.BaseHandler) *Handler {
	return &Handler{BaseHandler: base, slots: make(chan struct{}, 4)}
}

func (h *Handler) RegisterRoutes(router *mux.Router) {
	router.HandleFunc("/attachments", h.upload).Methods(http.MethodPost)
	router.HandleFunc("/attachments/{file}", h.downloadAttachment).Methods(http.MethodGet, http.MethodHead)
	router.HandleFunc("/artifacts/{name}", h.downloadArtifact).Methods(http.MethodGet, http.MethodHead)
}

func (h *Handler) fileRoot(w http.ResponseWriter, r *http.Request) *os.Root {
	workspace, found := h.Workspaces.Get(middleware.CurrentUser(r).Workspace)
	if !found || workspace.Files == nil {
		httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "workspace_files_not_configured")
		return nil
	}
	return workspace.Files
}

func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	root := h.fileRoot(w, r)
	if root == nil {
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "upload_capacity_exceeded")
		return
	}
	user := middleware.CurrentUser(r)
	if !h.rate.Allow(user.ID, 10, time.Minute) {
		httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
		return
	}
	name := r.URL.Query().Get("name")
	if !fileNamePattern.MatchString(name) || strings.TrimSpace(name) != name {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "invalid_file_name")
		return
	}
	if r.ContentLength <= 0 || r.ContentLength > fileLimit {
		httpx.HttpResponseError(w, r, http.StatusRequestEntityTooLarge, "file_size_required_or_too_large")
		return
	}
	quota := h.AttachmentQuotaBytes
	if quota <= 0 {
		quota = 512 << 20
	}
	if err := h.Store.Files.Check_AttachmentQuota(r.Context(), user.ID, r.ContentLength, quota); err != nil {
		if errors.Is(err, store.ErrAttachmentQuota) {
			httpx.HttpResponseError(w, r, http.StatusRequestEntityTooLarge, "attachment_quota_exceeded")
		} else {
			h.InternalError(w, r, "upload_quota", err)
		}
		return
	}
	a := models.Attachment{ID: uuid.NewString(), Name: name}
	dir := path.Join("sharp-uploads", a.ID)
	a.Path = path.Join(dir, a.Name)
	if err := root.MkdirAll(dir, 0750); err != nil {
		h.InternalError(w, r, "upload_directory", err)
		return
	}
	keep := false
	defer func() {
		if !keep {
			_ = root.Remove(a.Path)
			_ = root.Remove(dir)
		}
	}()
	file, err := root.OpenFile(a.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		h.InternalError(w, r, "upload_open", err)
		return
	}
	a.Bytes, err = io.Copy(file, http.MaxBytesReader(w, r.Body, fileLimit))
	closeErr := file.Close()
	if err != nil || closeErr != nil || a.Bytes != r.ContentLength {
		httpx.HttpResponseError(w, r, http.StatusBadRequest, "upload_incomplete")
		return
	}
	if err := h.Store.Files.Create_AttachmentWithQuota(r.Context(), user, a, quota); err != nil {
		if errors.Is(err, store.ErrAttachmentQuota) {
			httpx.HttpResponseError(w, r, http.StatusRequestEntityTooLarge, "attachment_quota_exceeded")
		} else {
			h.InternalError(w, r, "upload_record", err)
		}
		return
	}
	keep = true
	httpx.HttpResponse(w, http.StatusCreated, a)
}

func (h *Handler) downloadAttachment(w http.ResponseWriter, r *http.Request) {
	root := h.fileRoot(w, r)
	if root == nil {
		return
	}
	id := mux.Vars(r)["file"]
	if !httpx.ValidID(id) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "file_not_found")
		return
	}
	name, err := h.Store.Files.Get_AttachmentName(r.Context(), id, middleware.CurrentUser(r).ID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "file_not_found")
		return
	}
	if err != nil {
		h.InternalError(w, r, "read_attachment", err)
		return
	}
	sendFile(w, r, root, path.Join("sharp-uploads", id, name), name)
}

func (h *Handler) downloadArtifact(w http.ResponseWriter, r *http.Request) {
	root := h.fileRoot(w, r)
	if root == nil {
		return
	}
	name := mux.Vars(r)["name"]
	if !fileNamePattern.MatchString(name) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "file_not_found")
		return
	}
	sendFile(w, r, root, path.Join("sharp-exports", name), name)
}

func sendFile(w http.ResponseWriter, r *http.Request, root *os.Root, relative, name string) {
	info, err := root.Lstat(relative)
	if err != nil || !info.Mode().IsRegular() {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "file_not_found")
		return
	}
	file, err := openFileForDownload(root, relative)
	if err != nil {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "file_not_found")
		return
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > fileLimit || !os.SameFile(info, stat) {
		httpx.HttpResponseError(w, r, http.StatusNotFound, "file_unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	http.ServeContent(w, r, name, time.Time{}, io.NewSectionReader(file, 0, stat.Size()))
}
