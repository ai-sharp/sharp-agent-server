package middleware

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gorilla/mux"

	"sharp-agent-server/infra/store/sqlite/models"
	"sharp-agent-server/infra/store/sqlite/store"
	"sharp-agent-server/pkg/authtoken"
	"sharp-agent-server/pkg/httpx"
)

type userKey struct{}

func CurrentUser(r *http.Request) models.User { return r.Context().Value(userKey{}).(models.User) }

func AuthenticatedMiddleware(storage store.Storage) mux.MiddlewareFunc {
	var limit RateLimiter
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			digest := authtoken.Bearer(r)
			if digest == nil {
				httpx.HttpResponseError(w, r, http.StatusUnauthorized, "invalid_token")
				return
			}
			user, err := storage.Users.Get_UserByToken(r.Context(), digest, time.Now())
			switch {
			case errors.Is(err, sql.ErrNoRows):
				httpx.HttpResponseError(w, r, http.StatusUnauthorized, "invalid_token")
			case err != nil:
				httpx.HttpResponseError(w, r, http.StatusServiceUnavailable, "database_unavailable")
			case !limit.Allow(user.ID, 240, time.Minute):
				httpx.HttpResponseError(w, r, http.StatusTooManyRequests, "try_again_later")
			default:
				ctx := context.WithValue(r.Context(), userKey{}, user)
				next.ServeHTTP(w, r.WithContext(ctx))
			}
		})
	}
}
