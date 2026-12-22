//go:build !windows

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFileNames(t *testing.T) {
	t.Setenv(PluginsDirEnvVar, "/srv/my marmot/plugins")
	t.Setenv(CacheDirEnvVar, "")
	for in, want := range map[string]string{
		"open /data/marmot/policy.yaml: permission denied":                  "open policy.yaml: permission denied",
		"/data/marmot is writable by group 2000. Fix it":                    "marmot is writable by group 2000. Fix it",
		`refused "/data/marmot/a.yaml", (/data/b)`:                          `refused "a.yaml", (b)`,
		"refusing plugin /srv/my marmot/plugins/cache/x/marmot-plugin-k8s:": "refusing plugin marmot-plugin-k8s:",
		"/srv/my marmot/plugins is world-writable":                          "plugins is world-writable",
		"look at /data/marmot.":                                             "look at marmot.",
		"see https://example.com/docs/a and ask for read/write":             "see https://example.com/docs/a and ask for read/write",
		"nothing here":                                 "nothing here",
		"[/data/marmot/x] </data/marmot/x>":            "[x] <x>",
		"{/data/marmot/x} sha256:ab|/data/marmot/x":    "{x} sha256:ab|x",
		"path:/data/marmot/x a,/data/marmot/y":         "path:x a,y",
		"file:///data/marmot/x":                        "file://x",
		"dial unix:///data/marmot/x.sock: refused":     "dial unix://x.sock: refused",
		"file://localhost/data/marmot/x":               "file://x",
		"//data/marmot/x and /x or /":                  "x and x or /",
		"amqp://rabbit:5672/vhost/a, http://[::1]/a/b": "amqp://rabbit:5672/vhost/a, http://[::1]/a/b",
	} {
		assert.Equal(t, want, FileNames(in))
	}
	assert.Equal(t, "the runner cannot write to local runner", FileNames("the runner cannot write to /opt/a b/local runner", "/opt/a b/local runner"))
}
