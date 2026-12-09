package common

import (
	"context"
	"net/http"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// AuthenticateToken applies WithAuth to a credential that arrives outside HTTP headers, such as the token in a websocket connect frame, as though it were the bearer token of a request to path, so the same credential types, account checks and forced password change apply as on REST. An empty token is a request without credentials, which is the anonymous visitor when anonymous access is on. It returns the context WithAuth gives a handler and http.StatusOK, or nil and the status REST would have answered with.
func AuthenticateToken(ctx context.Context, userService user.Service, authService auth.Service, cfg *config.Config, path, token string) (context.Context, int) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, http.StatusBadRequest
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}

	var authed context.Context
	w := &statusWriter{status: http.StatusOK}
	WithAuth(userService, authService, cfg)(func(_ http.ResponseWriter, r *http.Request) {
		authed = r.Context()
	})(w, r)
	if authed == nil {
		return nil, refusedStatus(w.status, http.StatusUnauthorized)
	}
	return authed, http.StatusOK
}

// notActivityKey marks a context whose authentication is a background check rather than something the member did.
type notActivityKey struct{}

// NotActivity marks ctx so that authenticating with it, as AuthenticateToken does for a periodic re-check of an open connection, does not count as the member's activity for last seen.
func NotActivity(ctx context.Context) context.Context {
	return context.WithValue(ctx, notActivityKey{}, true)
}

func isNotActivity(ctx context.Context) bool {
	v, _ := ctx.Value(notActivityKey{}).(bool)
	return v
}

// CheckPermission applies RequirePermission to a context from AuthenticateToken, returning http.StatusOK when its principal holds resourceType:action and otherwise the status REST would have answered with.
func CheckPermission(ctx context.Context, userService user.Service, resourceType, action string) int {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return http.StatusBadRequest
	}

	allowed := false
	w := &statusWriter{status: http.StatusOK}
	RequirePermission(userService, resourceType, action)(func(http.ResponseWriter, *http.Request) {
		allowed = true
	})(w, r)
	if !allowed {
		return refusedStatus(w.status, http.StatusForbidden)
	}
	return http.StatusOK
}

// refusedStatus is the status a refusal answered with, or fallback if it somehow wrote none, so a refusal is never read as success.
func refusedStatus(written, fallback int) int {
	if written == http.StatusOK {
		return fallback
	}
	return written
}

// statusWriter keeps only the status of a response nobody reads.
type statusWriter struct {
	header http.Header
	status int
}

func (w *statusWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *statusWriter) Write(b []byte) (int, error) { return len(b), nil }

func (w *statusWriter) WriteHeader(status int) { w.status = status }
