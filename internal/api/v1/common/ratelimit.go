package common

import (
	"fmt"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
)

// RateLimitStore manages rate limit counters in memory
type RateLimitStore struct {
	mu      sync.RWMutex
	buckets map[string]*bucket
}

type bucket struct {
	count      int
	resetTime  time.Time
	windowSize time.Duration
}

// NewRateLimitStore creates a new in-memory rate limit store
func NewRateLimitStore() *RateLimitStore {
	store := &RateLimitStore{
		buckets: make(map[string]*bucket),
	}

	// Start cleanup goroutine to remove expired buckets
	go store.cleanup()

	return store
}

// cleanup removes expired buckets every minute
func (s *RateLimitStore) cleanup() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		s.mu.Lock()
		now := time.Now()
		for key, b := range s.buckets {
			if now.After(b.resetTime) {
				delete(s.buckets, key)
			}
		}
		s.mu.Unlock()
	}
}

// allow checks if a request should be allowed with custom limit/window, and returns the count and reset time as they stood under the lock so the caller never reads a bucket another request is changing.
func (s *RateLimitStore) allow(key string, limit int, window int) (allowed bool, count int, resetTime time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	windowSize := time.Duration(window) * time.Second

	b, exists := s.buckets[key]
	if !exists || now.After(b.resetTime) {
		b = &bucket{
			count:      1,
			resetTime:  now.Add(windowSize),
			windowSize: windowSize,
		}
		s.buckets[key] = b
		return true, b.count, b.resetTime
	}

	// Check if limit exceeded
	if b.count >= limit {
		return false, b.count, b.resetTime
	}

	b.count++
	return true, b.count, b.resetTime
}

// clientAddress is the address a request came from without its source port, which changes with every connection and so cannot identify a client.
func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// endpointKey names the route a request matched, without the trailing-slash variant the server also registers, so a trailing slash or a different path parameter value is the same endpoint; a request that reached the handler without the router falls back to its cleaned path.
func endpointKey(r *http.Request) string {
	if r.Pattern != "" {
		p := strings.TrimSuffix(r.Pattern, "/{$}")
		if p != "/" {
			p = strings.TrimSuffix(p, "/")
		}
		return p
	}
	return path.Clean("/" + r.URL.Path)
}

// ClientAddress is the address a request came from, for what counts visitors apart.
func ClientAddress(r *http.Request) string { return clientAddress(r) }

// callerKey is who a request counts against: a signed-in member or other credential by its identity, and a request without credentials by the address it came from.
func callerKey(r *http.Request) string {
	if u, ok := GetAuthenticatedUser(r.Context()); ok {
		if u.Username != "anonymous" {
			return "user:" + u.ID
		}
		return "ip:" + clientAddress(r)
	}
	if p, ok := PrincipalFromContext(r.Context()); ok {
		return fmt.Sprintf("%s:%s", p.Type(), p.ID())
	}
	return "ip:" + clientAddress(r)
}

var (
	globalRateLimitStore *RateLimitStore
	rateLimitOnce        sync.Once
)

// initRateLimitStore initializes the global rate limit store
func initRateLimitStore() *RateLimitStore {
	rateLimitOnce.Do(func() {
		globalRateLimitStore = NewRateLimitStore()
	})
	return globalRateLimitStore
}

// WithRateLimit enforces a limit per caller and route: members and service accounts are counted by identity, requests without credentials by client address, and a route counts once whatever its path parameters or trailing slash
func WithRateLimit(cfg *config.Config, limit int, window int) func(http.HandlerFunc) http.HandlerFunc {
	if !cfg.RateLimit.Enabled {
		return func(next http.HandlerFunc) http.HandlerFunc {
			return next
		}
	}

	return withRateLimitStore(cfg, limit, window, initRateLimitStore())
}

// WithPasswordRateLimit is WithRateLimit for routes that check a password; it applies even when rate_limit.enabled is false, because it is what stops passwords being guessed
func WithPasswordRateLimit(limit int, window int) func(http.HandlerFunc) http.HandlerFunc {
	return rateLimit(limit, window, initRateLimitStore())
}

// withRateLimitStore is WithRateLimit counting in the given store, so tests can start from an empty one.
func withRateLimitStore(cfg *config.Config, limit int, window int, store *RateLimitStore) func(http.HandlerFunc) http.HandlerFunc {
	if !cfg.RateLimit.Enabled {
		return func(next http.HandlerFunc) http.HandlerFunc {
			return next
		}
	}
	return rateLimit(limit, window, store)
}

// rateLimit counts requests in the given store whatever the configuration says.
func rateLimit(limit int, window int, store *RateLimitStore) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			rateLimitID := callerKey(r)
			key := fmt.Sprintf("%s:endpoint:%s", rateLimitID, endpointKey(r))
			allowed, count, resetTime := store.allow(key, limit, window)

			remaining := limit - count
			if remaining < 0 {
				remaining = 0
			}

			retryAfter := int(time.Until(resetTime).Seconds())
			if retryAfter < 0 {
				retryAfter = 0
			}

			w.Header().Set("RateLimit-Limit", fmt.Sprintf("%d", limit))
			w.Header().Set("RateLimit-Remaining", fmt.Sprintf("%d", remaining))
			w.Header().Set("RateLimit-Reset", fmt.Sprintf("%d", resetTime.Unix()))

			if !allowed {
				w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))

				log.Warn().
					Str("rate_limit_id", rateLimitID).
					Str("endpoint", r.URL.Path).
					Str("method", r.Method).
					Int("limit", limit).
					Int("window", window).
					Msg("Rate limit exceeded")

				RespondError(w, http.StatusTooManyRequests, fmt.Sprintf(
					"Rate limit exceeded. Limit: %d requests per %d seconds. Try again in %d seconds.",
					limit,
					window,
					retryAfter,
				))
				return
			}

			next(w, r)
		}
	}
}
