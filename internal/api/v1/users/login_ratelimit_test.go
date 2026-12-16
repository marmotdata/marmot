package users

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/pkg/config"
)

// Password sign-in keeps its limit when general rate limiting is off, the default, because the limit is what stops passwords being guessed.
func TestLoginIsRateLimitedWhenRateLimitingIsOff(t *testing.T) {
	cfg := &config.Config{}
	cfg.RateLimit.Enabled = false
	h := NewHandler(nil, nil, cfg)

	var login http.HandlerFunc
	for _, rt := range h.Routes() {
		if rt.Path == "/api/v1/users/login" && rt.Method == http.MethodPost {
			login = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
			for i := len(rt.Middleware) - 1; i >= 0; i-- {
				login = rt.Middleware[i](login)
			}
		}
	}
	if login == nil {
		t.Fatal("login route not found")
	}

	last := 0
	for i := 0; i < 11; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/login", nil)
		req.RemoteAddr = "203.0.113.77:1234"
		rec := httptest.NewRecorder()
		login(rec, req)
		last = rec.Code
		if i < 10 && last != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status %d, want the handler's 401", i+1, last)
		}
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("eleventh attempt in a minute: status %d, want 429", last)
	}
}
