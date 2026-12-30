//go:build e2e

package harness

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// SourceDownTimeout bounds the run made while the source is unreachable; a plugin that has not given up by then fails the step, because a pipeline that cannot tell its source is down for that long blocks every later run. E2E_SOURCE_DOWN_TIMEOUT (a Go duration) overrides it to watch how a slow plugin finally ends.
var SourceDownTimeout = sourceDownTimeout()

func sourceDownTimeout() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("E2E_SOURCE_DOWN_TIMEOUT")); err == nil && d > 0 {
		return d
	}
	return 5 * time.Minute
}

// SourceDownCancelWait bounds the wait for a source-down run the step's timeout cancelled to stop.
const SourceDownCancelWait = 60 * time.Second

// SourceDown is the step every plugin test takes after its idempotency check: down makes the pipeline's source unreachable and returns how to restore it, the pipeline runs once, and the run must end "failed" with nothing deleted and the catalog still exactly want. A run whose plugin returns an error ends "failed" with zero counters and never reaches stale removal (internal/core/runs/scheduler.go Discover error path), which is what keeps a network blip from withdrawing a source's whole catalog. The step runs as the subtest <Test>/SourceDown so its failure is reported on its own. When the step fails it restores the source, cancels a run the timeout left going and waits up to SourceDownCancelWait for it to stop, so a late finish cannot do a later step's work, and runs the pipeline once more, so the steps after it start from the catalog they expect.
func SourceDown(t *testing.T, c *Client, p *Pipeline, want *Expected, down func(t testing.TB) (restore func())) {
	t.Helper()
	var pending string
	ok := t.Run("SourceDown", func(t *testing.T) {
		restore := down(t)
		restored := false
		defer func() {
			if !restored {
				restore()
			}
		}()
		var started JobRun
		c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules/"+p.ID+"/trigger", nil, http.StatusCreated, &started)
		run, done := c.pollRun(t, started.ID, SourceDownTimeout)
		if !done {
			pending = run.ID
			t.Fatalf("job run %s still %s after %s", run.ID, run.Status, SourceDownTimeout)
		}
		restore()
		restored = true
		if run.Status != "failed" {
			t.Errorf("run %s with the source unreachable ended %q, want \"failed\" (created %d, updated %d, deleted %d)", run.ID, run.Status, run.AssetsCreated, run.AssetsUpdated, run.AssetsDeleted)
		} else if run.ErrorMessage == nil || strings.TrimSpace(*run.ErrorMessage) == "" {
			t.Errorf("run %s with the source unreachable failed without an error message", run.ID)
		}
		if run.AssetsDeleted != 0 {
			t.Errorf("run %s with the source unreachable deleted %d assets, want 0", run.ID, run.AssetsDeleted)
		}
		AssertCatalog(t, c, want)
	})
	if ok {
		return
	}
	if pending != "" {
		// A run that finished meanwhile answers the cancel with an error; only whether it stops matters.
		c.Do(t, http.MethodPost, "/api/v1/ingestion/runs/"+pending+"/cancel", nil)
		if run, done := c.pollRun(t, pending, SourceDownCancelWait); !done {
			t.Fatalf("job run %s with the source unreachable still %s %s after it was cancelled, so later steps cannot run", run.ID, run.Status, SourceDownCancelWait)
		}
	}
	// The source is back; bring the catalog back too so the removal step tests removal, not this failure.
	again := c.RunPipeline(t, p.ID, SourceDownTimeout)
	if again.Status != "succeeded" {
		t.Errorf("run %s after restoring the source ended %s", again.ID, again.Status)
	}
}

// RepointPipeline rewrites the pipeline's stored config with edit and returns a function that puts the original back. Secrets come back from the API masked and Marmot reuses a stored secret only while the connection settings stay the same, so both the edit and the restore send the secrets the pipeline was created with in place of the mask, as a person changing where a pipeline points enters its credentials again; edit must not touch secret fields.
func (c *Client) RepointPipeline(t testing.TB, p *Pipeline, edit func(config map[string]any)) (restore func()) {
	t.Helper()
	var s struct {
		Name           string         `json:"name"`
		PluginID       string         `json:"plugin_id"`
		Config         map[string]any `json:"config"`
		CronExpression string         `json:"cron_expression"`
		Enabled        bool           `json:"enabled"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/ingestion/schedules/"+p.ID, nil, http.StatusOK, &s)
	put := func(t testing.TB, config map[string]any) {
		t.Helper()
		c.JSON(t, http.MethodPut, "/api/v1/ingestion/schedules/"+p.ID, map[string]any{
			"name": s.Name, "plugin_id": s.PluginID, "config": config, "cron_expression": s.CronExpression, "enabled": s.Enabled,
		}, http.StatusOK, nil)
	}
	unmask(s.Config, p.config)
	original := deepCopy(s.Config)
	changed := deepCopy(s.Config)
	edit(changed)
	put(t, changed)
	return func() { put(t, original) }
}

// maskedSecret is how the API returns a stored secret (internal/plugin SensitiveMask).
const maskedSecret = "********"

// unmask replaces every masked value in stored with the value at the same path in sent, the config the pipeline was created with; a masked value sent has no counterpart for stays masked.
func unmask(stored, sent map[string]any) {
	for k, v := range stored {
		switch x := v.(type) {
		case string:
			if x == maskedSecret {
				if secret, ok := sent[k]; ok {
					stored[k] = secret
				}
			}
		case map[string]any:
			if nested, ok := sent[k].(map[string]any); ok {
				unmask(x, nested)
			}
		case []any:
			if list, ok := sent[k].([]any); ok && len(list) == len(x) {
				for i, e := range x {
					if m, ok := e.(map[string]any); ok {
						if n, ok := list[i].(map[string]any); ok {
							unmask(m, n)
						}
					}
				}
			}
		}
	}
}

// Repoint is the down function for a plugin whose config names its source: it rewrites the config with edit while the source is meant to be down.
func Repoint(c *Client, p *Pipeline, edit func(config map[string]any)) func(t testing.TB) func() {
	return func(t testing.TB) func() { return c.RepointPipeline(t, p, edit) }
}

// localAddr matches a host:port on this machine inside a config string such as a URL, a broker list or a DSN.
var localAddr = regexp.MustCompile(`(127\.0\.0\.1|localhost|\[::1\]):\d+`)

// CloseSource is the down function for a plugin whose config names its source on this machine: every local host:port in a config string and every numeric "port" field is pointed at a port nothing listens on. A config with nothing to repoint fails the test, because then the step would prove nothing.
func CloseSource(c *Client, p *Pipeline) func(t testing.TB) func() {
	return func(t testing.TB) func() {
		t.Helper()
		port := ClosedPort(t)
		changed := 0
		restore := c.RepointPipeline(t, p, func(config map[string]any) {
			for k, v := range config {
				config[k] = closeLocal(k, v, port, &changed)
			}
		})
		if changed == 0 {
			restore()
			t.Fatalf("pipeline %s has no local address or port in its config to close", p.Name)
		}
		return restore
	}
}

func closeLocal(key string, v any, port int, changed *int) any {
	switch x := v.(type) {
	case string:
		if strings.EqualFold(key, "port") {
			if _, err := strconv.Atoi(x); err == nil {
				*changed++
				return strconv.Itoa(port)
			}
		}
		out := localAddr.ReplaceAllStringFunc(x, func(m string) string {
			*changed++
			return m[:strings.LastIndex(m, ":")+1] + strconv.Itoa(port)
		})
		return out
	case float64:
		if strings.EqualFold(key, "port") {
			*changed++
			return port
		}
	case map[string]any:
		for k, e := range x {
			x[k] = closeLocal(k, e, port, changed)
		}
	case []any:
		for i, e := range x {
			x[i] = closeLocal(key, e, port, changed)
		}
	}
	return v
}

// ClosedPort returns a localhost port nothing listens on: it binds an ephemeral port and releases it at once.
func ClosedPort(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("finding a closed port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

// SetPort sets config[key] to port in the form it already has there: a JSON number stays a number, a string becomes the port's digits.
func SetPort(config map[string]any, key string, port int) {
	if _, ok := config[key].(string); ok {
		config[key] = strconv.Itoa(port)
		return
	}
	config[key] = port
}

// ReplacePort swaps the port of every host:port that s contains for port, for config values such as URLs, broker lists and DSNs.
func ReplacePort(s, from string, port int) string {
	return strings.ReplaceAll(s, ":"+from, ":"+strconv.Itoa(port))
}

// Stop stops services of the fixture without removing them, so their data and state survive until Start.
func (f *Fixture) Stop(t testing.TB, services ...string) {
	t.Helper()
	if out, err := f.compose(append([]string{"stop", "--timeout", "5"}, services...)...).CombinedOutput(); err != nil {
		t.Fatalf("stopping %v: %v\n%s", services, err, out)
	}
}

// Start starts stopped services of the fixture and waits for their health checks. A service published on a random port gets a new one, so callers that use Start read Port again or publish a fixed port.
func (f *Fixture) Start(t testing.TB, services ...string) {
	t.Helper()
	if out, err := f.compose(append([]string{"up", "-d", "--wait", "--wait-timeout", "300", "--no-recreate"}, services...)...).CombinedOutput(); err != nil {
		t.Fatalf("starting %v: %v\n%s", services, err, out)
	}
}

// StopService is the down function for a fixture service the plugin reaches on a fixed port: it stops the service and restores it with Start.
func (f *Fixture) StopService(services ...string) func(t testing.TB) func() {
	return func(t testing.TB) func() {
		f.Stop(t, services...)
		return func() { f.Start(t, services...) }
	}
}

// Unload makes every mapping this Proxy loaded for one of hosts answer 599, as the catch-all does, and returns a function that puts them back and drops the requests to those hosts that reached the catch-all meanwhile, so a later RequireAllMatched judges only the runs with the fake up. The mappings of tests running beside this one stay as they are, and what this one's mappings refuse is not counted against those tests. Leave out a sign-in host where several tests answer the same request, since the newest mapping answers for all of them.
func (p *Proxy) Unload(t testing.TB, hosts ...string) (restore func()) {
	t.Helper()
	want := map[string]bool{}
	for _, h := range hosts {
		want[strings.ToLower(h)] = true
	}
	var list struct {
		Mappings []map[string]any `json:"mappings"`
	}
	if err := json.Unmarshal(p.admin(t, http.MethodGet, "/mappings?limit=100000", nil), &list); err != nil {
		t.Fatalf("decoding the proxy's mappings: %v", err)
	}
	start := time.Now().UTC()
	put := func(m map[string]any) {
		body, _ := json.Marshal(m)
		p.admin(t, http.MethodPut, "/mappings/"+m["id"].(string), body)
	}
	var saved []map[string]any
	for _, m := range list.Mappings {
		id, _ := m["id"].(string)
		req, _ := m["request"].(map[string]any)
		if !slices.Contains(p.loaded, id) || !hostMatches(req["host"], want) {
			continue
		}
		saved = append(saved, m)
		down := maps.Clone(m)
		down["response"] = map[string]any{"status": 599}
		// A refused request does not move a scenario on.
		delete(down, "newScenarioState")
		put(down)
	}
	if len(saved) == 0 {
		t.Fatalf("this test loaded no mappings for %v to unload", hosts)
	}
	return func() {
		for _, m := range saved {
			put(m)
		}
		var journal struct {
			Requests []struct {
				ID      string `json:"id"`
				Request struct {
					Host string `json:"host"`
				} `json:"request"`
				StubMapping struct {
					ID string `json:"id"`
				} `json:"stubMapping"`
			} `json:"requests"`
		}
		if err := json.Unmarshal(p.admin(t, http.MethodGet, "/requests?since="+start.Format("2006-01-02T15:04:05.000Z"), nil), &journal); err != nil {
			t.Fatalf("decoding the proxy journal: %v", err)
		}
		for _, r := range journal.Requests {
			if r.StubMapping.ID == CatchAllID && want[strings.ToLower(r.Request.Host)] {
				p.admin(t, http.MethodDelete, "/requests/"+r.ID, nil)
			}
		}
	}
}

// ProxyDown is the down function for a proxy fake: it unloads the mappings for hosts while the source is meant to be down.
func ProxyDown(p *Proxy, hosts ...string) func(t testing.TB) func() {
	return func(t testing.TB) func() { return p.Unload(t, hosts...) }
}

// hostMatches reports whether a mapping's request.host (a plain string or a WireMock matcher such as {"equalTo": "x"}) names one of want.
func hostMatches(v any, want map[string]bool) bool {
	switch h := v.(type) {
	case string:
		return want[strings.ToLower(h)]
	case map[string]any:
		for _, k := range []string{"equalTo", "equalToIgnoreCase"} {
			if s, ok := h[k].(string); ok && want[strings.ToLower(s)] {
				return true
			}
		}
	}
	return false
}

// HideFile renames a file or directory aside so a file-reading plugin finds nothing at its configured path, and returns a function that puts it back.
func HideFile(path string) func(t testing.TB) func() {
	return func(t testing.TB) func() {
		t.Helper()
		aside := fmt.Sprintf("%s.sourcedown-%d", path, time.Now().UnixNano())
		if err := os.Rename(path, aside); err != nil {
			t.Fatalf("hiding %s: %v", path, err)
		}
		return func() {
			if err := os.Rename(aside, path); err != nil {
				t.Errorf("restoring %s: %v", path, err)
			}
		}
	}
}
