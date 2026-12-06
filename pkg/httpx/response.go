package httpx

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"sharp-agent-server/infra/locale"
)

var idPattern = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func ValidID(id string) bool { return idPattern.MatchString(id) }

func HttpParse(w http.ResponseWriter, r *http.Request, payload any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(payload); err != nil || decoder.Decode(new(any)) != io.EOF {
		HttpResponseError(w, r, http.StatusBadRequest, "invalid_json")
		return false
	}
	return true
}

func HttpResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func HttpResponseError(w http.ResponseWriter, r *http.Request, status int, code string) {
	message, lang := locale.Translate(strings.Join(r.Header.Values("Accept-Language"), ","), code)
	w.Header().Add("Vary", "Accept-Language")
	if lang != "" {
		w.Header().Set("Content-Language", lang)
	}
	HttpResponse(w, status, map[string]string{"error": code, "message": message})
}
