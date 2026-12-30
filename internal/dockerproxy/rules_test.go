package dockerproxy

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var allowedReads = []string{
	"/version",
	"/v1.47/info",
	"/v1.47/containers/json",
	"/v1.47/containers/json?all=1",
	"/v1.47/containers/web-1/json",
	"/v1.47/containers/4f5b2c/logs?stdout=1&stderr=1&tail=200&since=1766480000",
	"/v1.47/containers/web-1/stats?stream=false",
	"/v1.47/images/json",
	"/v1.47/networks",
	"/v1.47/volumes",
	"/v1.47/events",
	"/v1.47/events?since=1766480000.123456789&until=1766480300&filters=%7B%22type%22%3A%5B%22container%22%5D%7D",
}

var allowedChanges = []string{
	"/v1.47/containers/web-1/restart",
	"/v1.47/containers/web-1/restart?t=10",
	"/v1.47/containers/web-1/stop?t=599",
	"/v1.47/containers/web-1/start",
}

func TestAllowedCalls(t *testing.T) {
	for _, target := range allowedReads {
		for _, level := range []Level{LevelRead, LevelLifecycle} {
			_, u, err := match(level, "GET", target)
			require.NoError(t, err, target)
			assert.Equal(t, strings.Split(target, "?")[0], u.EscapedPath())
		}
	}
	for _, target := range allowedChanges {
		_, _, err := match(LevelLifecycle, "POST", target)
		assert.NoError(t, err, target)
		for _, level := range []Level{LevelCatalog, LevelRead} {
			_, _, err = match(level, "POST", target)
			assert.Error(t, err, "%s at the level %s", target, level)
		}
	}
}

func TestTheCatalogLevelPassesEveryReadButLogs(t *testing.T) {
	for _, target := range allowedReads {
		_, _, err := match(LevelCatalog, "GET", target)
		assert.Equal(t, strings.Contains(target, "/logs"), err != nil, target)
	}
}

func TestEveryRouteHasAnAllowedExample(t *testing.T) {
	seen := map[*route]bool{}
	for _, target := range allowedReads {
		rt, _, err := match(LevelLifecycle, "GET", target)
		require.NoError(t, err)
		seen[rt] = true
	}
	for _, target := range allowedChanges {
		rt, _, err := match(LevelLifecycle, "POST", target)
		require.NoError(t, err)
		seen[rt] = true
	}
	assert.Len(t, seen, len(routes))
}

func TestRefusedCalls(t *testing.T) {
	refused := map[string][]string{
		"GET": {
			"", "/", "*", "/_ping", "/v1.47", "/v1.47/", "/version/", "/v2/containers/json", "/v1.24/containers/json", "/v1.39/info", "/v1.470/info", "/v1.47/v1.47/info",
			"/containers/web/archive?path=/etc/shadow", "/containers/web/export", "/containers/web/attach/ws", "/containers/web/top", "/containers/web/changes",
			"/containers/web", "/containers//json", "/containers/-web/json", "/containers/.web/json", "/containers/we b/json", "/containers/json/", "/Containers/json",
			"/containers/" + strings.Repeat("a", 256) + "/json",
			"/images/nginx/json", "/images/nginx/get", "/images/get?names=nginx", "/images/nginx/history", "/images/search?term=a", "/distribution/nginx/json",
			"/networks/bridge", "/volumes/data", "/exec/abc/json", "/secrets", "/configs", "/swarm", "/swarm/unlockkey", "/services", "/tasks", "/nodes", "/plugins", "/system/df", "/session", "/grpc", "/build/prune", "/debug/pprof/heap",
			"/v4.0.0/libpod/containers/json", "/libpod/info",
			"/containers/web%2Fjson", "/containers/web/%6Ason", "/containers%2fjson", "/%63ontainers/json", "/containers/web%00/json", "/containers/web%0a/json",
			"/containers/../info", "/containers/./json", "/containers/web/../web/json", "/containers/%2e%2e/info", "/info/.", "/info/..",
			"//info", "/containers//web/json", "/containers/web//json", "/info//", `\info`, `/containers\json`,
			"/info#", "/info;a=1", "/info/#/containers/web/json", "http://docker/info", "//docker/info", "docker/info", "/info\x00", "/info\n",
			"/info?a=1", "/version?x", "/images/json?all=1", "/networks?filters=%7B%7D", "/volumes?filters=%7B%7D",
			"/containers/json?all=1&all=1", "/containers/json?all=2", "/containers/json?All=1", "/containers/json?size=1", "/containers/json?all=1&limit=1", "/containers/json?all=1;size=1", "/containers/json?%zz=1", "/containers/json?all=1%00",
			"/containers/web/json?size=1",
			"/containers/web/logs?stdout=1", "/containers/web/logs?stdout=1&tail=all", "/containers/web/logs?stdout=1&tail=0", "/containers/web/logs?stdout=1&tail=1000", "/containers/web/logs?stdout=1&tail=-1",
			"/containers/web/logs?stdout=1&tail=5&follow=1", "/containers/web/logs?stdout=1&tail=5&follow=0", "/containers/web/logs?stdout=1&tail=5&details=1", "/containers/web/logs?stdout=1&tail=5&tail=6", "/containers/web/logs?stdout=1&tail=5&since=1h",
			"/containers/web/stats", "/containers/web/stats?stream=true", "/containers/web/stats?stream=1", "/containers/web/stats?stream=", "/containers/web/stats?stream=false&stream=true",
			"/events?since=yesterday", "/events?filters=x", "/events?filters=%7B%0A%7D", "/events?filters=%7B" + strings.Repeat("a", 3000) + "%7D", "/info?" + strings.Repeat("&", 9000),
			"/containers/web/restart", "/containers/web/stop", "/containers/web/start",
		},
		"POST": {
			"/containers/create", "/containers/create?name=x", "/containers/web/exec", "/exec/abc/start", "/exec/abc/resize", "/containers/web/attach?stream=1", "/containers/web/attach",
			"/containers/web/kill", "/containers/web/kill?signal=KILL", "/containers/web/pause", "/containers/web/unpause", "/containers/web/rename?name=x", "/containers/web/update", "/containers/web/wait", "/containers/web/resize?h=1&w=1", "/containers/prune",
			"/build", "/session", "/grpc", "/commit?container=web", "/images/create?fromImage=alpine", "/images/load", "/images/nginx/push", "/images/nginx/tag", "/images/prune", "/auth",
			"/networks/create", "/networks/bridge/connect", "/networks/bridge/disconnect", "/networks/prune", "/volumes/create", "/volumes/prune", "/plugins/pull", "/swarm/init", "/swarm/leave", "/services/create", "/secrets/create",
			"/info", "/containers/json", "/containers/web/json", "/containers/web/logs?stdout=1&tail=5",
			"/containers/web/restart?t=-1", "/containers/web/restart?t=600", "/containers/web/restart?t=1&t=2", "/containers/web/restart?signal=KILL", "/containers/web/stop?signal=KILL", "/containers/web/start?t=1", "/containers/web/start?detachKeys=a", "/containers/web/start?checkpoint=x",
			"/containers/web/stop/", "/containers/web%2Fstop", "/containers/a/../web/stop", "/containers/web//stop",
		},
		"PUT":     {"/containers/web/archive?path=/", "/containers/web/stop", "/info"},
		"DELETE":  {"/containers/web", "/images/nginx", "/volumes/data", "/networks/bridge", "/containers/web/stop"},
		"HEAD":    {"/containers/web/archive?path=/etc/shadow", "/info", "/_ping", "/containers/json"},
		"OPTIONS": {"*", "/info"},
		"CONNECT": {"docker:2375", "/info"},
		"TRACE":   {"/info"},
		"PATCH":   {"/info"},
		"get":     {"/info"},
		"":        {"/info"},
		"PRI":     {"*"},
	}
	n := 0
	for method, targets := range refused {
		for _, target := range targets {
			n++
			_, _, err := match(LevelLifecycle, method, target)
			assert.Error(t, err, "%s %q", method, target)
		}
	}
	t.Logf("%d refused calls", n)
}

// FuzzMatch checks what passes against a second description of the rules, written without the table: whatever the target looked like, what goes to Docker is one of these lines.
func FuzzMatch(f *testing.F) {
	for _, target := range append(append([]string{"/containers/web%2Fjson", "/containers/../info", "//info", "/info?a=1&a=2", "/containers/web/logs?tail=5&follow=1"}, allowedReads...), allowedChanges...) {
		f.Add("GET", target)
		f.Add("POST", target)
	}
	reads := regexp.MustCompile(`^GET (/v1\.[4-9]\d)?(/version|/info|/networks|/volumes|/events|/images/json|/containers/json|/containers/[\w][\w.-]*/(json|logs|stats))$`)
	changes := regexp.MustCompile(`^POST (/v1\.[4-9]\d)?/containers/[\w][\w.-]*/(restart|stop|start)$`)
	f.Fuzz(func(t *testing.T, method, target string) {
		for _, level := range []Level{LevelCatalog, LevelRead, LevelLifecycle} {
			_, u, err := match(level, method, target)
			if err != nil {
				continue
			}
			line := method + " " + u.EscapedPath()
			if level == LevelCatalog && strings.HasSuffix(line, "/logs") {
				t.Fatalf("%q passed at level %s", line, level)
			}
			if !reads.MatchString(line) && (level != LevelLifecycle || !changes.MatchString(line)) {
				t.Fatalf("%q passed at level %s", line, level)
			}
			if u.EscapedPath() != path.Clean(u.EscapedPath()) || strings.ContainsAny(line, "%\\\r\n\x00") || !strings.HasPrefix(target, u.EscapedPath()) {
				t.Fatalf("%q went on as %q", target, line)
			}
			for name, values := range u.Query() {
				if len(values) != 1 || !slices.Contains(strings.Fields("all tail stdout stderr since stream until filters t"), name) {
					t.Fatalf("query %q went on", u.RawQuery)
				}
			}
		}
	})
}

func TestTheCatalogLevelFiltersEventsOnlyByTypeAndEvent(t *testing.T) {
	ask := func(level Level, filters string) error {
		_, _, err := match(level, "GET", "/events?filters="+url.QueryEscape(filters))
		return err
	}
	for _, filters := range []string{`{"type":["container"],"event":["kill","stop"]}`, `{"event":["die"]}`, `{}`} {
		assert.NoError(t, ask(LevelCatalog, filters), filters)
	}
	for _, filters := range []string{
		`{"label":["password=a"]}`, `{"type":["container"],"label":["password=a"]}`, `{"container":["web"]}`, `{"type":["container"],"event":["kill"],"image":["a"]}`,
		`{"type":{"container":true}}`, `{"\u006cabel":["a"]}`, `{"type":["a"], "label":["b"]}`, `{"event":["exec_create: a"]}`,
	} {
		assert.Error(t, ask(LevelCatalog, filters), filters)
		assert.NoError(t, ask(LevelRead, filters), "the levels there were stay as they are")
	}
	// What the plugin asks, read from its source.
	source, err := os.ReadFile(filepath.Join("..", "..", "plugins", "docker", "docker", "watch.go"))
	require.NoError(t, err)
	asked := regexp.MustCompile("\"filters\": +\\{`([^`]+)`").FindSubmatch(source)
	require.NotNil(t, asked)
	assert.NoError(t, ask(LevelCatalog, string(asked[1])))
}
