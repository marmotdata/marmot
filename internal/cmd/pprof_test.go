package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/pkg/config"
)

// pprofPaths are the routes net/http/pprof answers, including named profiles served through pprof.Index.
var pprofPaths = []string{
	"/debug/pprof/",
	"/debug/pprof/cmdline",
	"/debug/pprof/symbol",
	"/debug/pprof/heap?debug=1",
	"/debug/pprof/goroutine?debug=1",
	"/debug/pprof/mutex?debug=1",
	"/debug/pprof/block?debug=1",
}

// servesPprof reports whether a response came from a pprof handler rather than a 404 or the console's SPA fallback, which may answer any unknown path with a 200.
func servesPprof(rec *httptest.ResponseRecorder) bool {
	if rec.Code != http.StatusOK {
		return false
	}
	body := rec.Body.String()
	ct := rec.Header().Get("Content-Type")
	return strings.Contains(body, "Types of profiles available") ||
		strings.Contains(body, "heap profile:") ||
		strings.Contains(body, "goroutine profile:") ||
		strings.Contains(body, "--- mutex:") ||
		strings.Contains(body, "--- contention:") ||
		strings.Contains(body, "num_symbols:") ||
		(strings.HasPrefix(ct, "text/plain") && strings.Contains(body, "cmd.test"))
}

func pprofConfig(enabled bool) *config.Config {
	cfg := &config.Config{}
	cfg.Metrics.Enabled = true
	cfg.Metrics.Pprof.Enabled = enabled
	cfg.Metrics.Pprof.MutexProfileFraction = 10
	cfg.Metrics.Pprof.BlockProfileRate = 10000
	return cfg
}

// The main port must never serve pprof, whatever the pprof setting, because it is the port exposed to users.
func TestMainHandlerNeverServesPprof(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := pprofConfig(enabled)
		// Building the metrics mux applies the pprof setting first, as runMarmot does, so a leak into a shared mux would show up here.
		_ = newMetricsMux(cfg)

		mux := http.NewServeMux()
		mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
		handler, err := newMainHandler(mux, cfg)
		if err != nil {
			t.Fatalf("newMainHandler: %v", err)
		}
		for _, path := range pprofPaths {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if servesPprof(rec) {
				t.Errorf("pprof enabled=%v: main handler served %s", enabled, path)
			}
		}
	}
}

// The metrics port serves pprof only when metrics.pprof.enabled is set, and always serves /metrics.
func TestMetricsMuxServesPprofOnlyWhenEnabled(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		mux := newMetricsMux(pprofConfig(enabled))

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("pprof enabled=%v: /metrics answered %d", enabled, rec.Code)
		}

		for _, path := range pprofPaths {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if got := servesPprof(rec); got != enabled {
				t.Errorf("pprof enabled=%v: %s served pprof=%v (status %d)", enabled, path, got, rec.Code)
			}
		}
	}
}
