package common

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/pkg/config"
)

// rateLimited wraps a handler that answers 200 in a limiter with a store of its own, so no test sees counts another test or an earlier run left behind.
func rateLimited(limit int) http.HandlerFunc {
	cfg := &config.Config{}
	cfg.RateLimit.Enabled = true
	return withRateLimitStore(cfg, limit, 60, NewRateLimitStore())(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func sendFrom(h http.HandlerFunc, method, target, remoteAddr string) int {
	return sendAs(h, method, target, remoteAddr, nil)
}

func sendAs(h http.HandlerFunc, method, target, remoteAddr string, p auth.Principal) int {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = remoteAddr
	if p != nil {
		req = req.WithContext(setPrincipalContext(req.Context(), p))
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Code
}

// A service account is limited on its own credential, so two keys used from one address, or a key and an anonymous visitor behind the same address, do not use up each other's allowance.
func TestWithRateLimit_CountsServiceAccountsByCredential(t *testing.T) {
	h := rateLimited(1)
	ci := auth.NewServiceAccountPrincipal("sa-ci", "ci", nil, nil)
	agent := auth.NewServiceAccountPrincipal("sa-agent", "agent", nil, nil)
	const addr = "198.51.100.20:1"

	if got := sendAs(h, http.MethodGet, "/api/v1/search", addr, ci); got != http.StatusOK {
		t.Fatalf("first service account: status %d, want 200", got)
	}
	if got := sendAs(h, http.MethodGet, "/api/v1/search", addr, agent); got != http.StatusOK {
		t.Fatalf("second service account from the same address: status %d, want 200", got)
	}
	if got := sendFrom(h, http.MethodGet, "/api/v1/search", addr); got != http.StatusOK {
		t.Fatalf("anonymous caller from the same address: status %d, want 200", got)
	}
	if got := sendAs(h, http.MethodGet, "/api/v1/search", "198.51.100.21:1", ci); got != http.StatusTooManyRequests {
		t.Fatalf("first service account from another address: status %d, want 429", got)
	}
}

// A route with a path parameter is one endpoint, so asking for many different values draws on one allowance.
func TestWithRateLimit_TemplatedRouteSharesTheLimit(t *testing.T) {
	h := rateLimited(2)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/invites/{token}", h)
	mux.HandleFunc("/api/v1/invites/{token}/{$}", h)
	send := func(target string) int {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.RemoteAddr = "198.51.100.22:1"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	for _, target := range []string{"/api/v1/invites/first", "/api/v1/invites/second/"} {
		if got := send(target); got != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", target, got)
		}
	}
	for _, target := range []string{"/api/v1/invites/third", "/api/v1/invites/fourth/"} {
		if got := send(target); got != http.StatusTooManyRequests {
			t.Fatalf("%s after the limit: status %d, want 429", target, got)
		}
	}
}

// A client that opens a new connection for every request still counts as one client, because the limit follows its address and not the connection's source port.
func TestWithRateLimit_CountsAClientAcrossConnections(t *testing.T) {
	h := rateLimited(3)
	for i, port := range []string{"40001", "40002", "40003"} {
		if got := sendFrom(h, http.MethodPost, "/api/v1/users/login", "198.51.100.7:"+port); got != http.StatusOK {
			t.Fatalf("request %d: status %d, want 200", i+1, got)
		}
	}
	if got := sendFrom(h, http.MethodPost, "/api/v1/users/login", "198.51.100.7:40004"); got != http.StatusTooManyRequests {
		t.Fatalf("fourth request on a new connection: status %d, want 429", got)
	}
	if got := sendFrom(h, http.MethodPost, "/api/v1/users/login", "198.51.100.8:40001"); got != http.StatusOK {
		t.Fatalf("another client: status %d, want 200", got)
	}
	if got := sendFrom(h, http.MethodPost, "/api/v1/users/login", "[2001:db8::7]:40001"); got != http.StatusOK {
		t.Fatalf("an IPv6 client: status %d, want 200", got)
	}
}

// The router serves a route with and without a trailing slash, so both spellings draw on one allowance.
func TestWithRateLimit_TrailingSlashSharesTheLimit(t *testing.T) {
	h := rateLimited(2)
	for _, target := range []string{"/api/v1/users/login", "/api/v1/users/login/"} {
		if got := sendFrom(h, http.MethodPost, target, "198.51.100.9:1"); got != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", target, got)
		}
	}
	for _, target := range []string{"/api/v1/users/login/", "/api/v1/users/login"} {
		if got := sendFrom(h, http.MethodPost, target, "198.51.100.9:2"); got != http.StatusTooManyRequests {
			t.Fatalf("%s after the limit: status %d, want 429", target, got)
		}
	}
}

// Concurrent requests from one client are each counted once. The race detector, which make verify does not run, is what shows the count is read under the lock.
func TestWithRateLimit_ConcurrentRequestsAreCountedOnce(t *testing.T) {
	const limit = 20
	h := rateLimited(limit)
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code := sendFrom(h, http.MethodGet, "/api/v1/search", "198.51.100.10:"+string(rune('0'+i%10)))
			mu.Lock()
			codes[code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[http.StatusOK] != limit || codes[http.StatusTooManyRequests] != 50-limit {
		t.Fatalf("statuses = %v, want %d allowed and %d refused", codes, limit, 50-limit)
	}
}
