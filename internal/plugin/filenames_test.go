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
		"nothing here":                                                      "nothing here",
	} {
		assert.Equal(t, want, FileNames(in))
	}
	assert.Equal(t, "the runner cannot write to local runner", FileNames("the runner cannot write to /opt/a b/local runner", "/opt/a b/local runner"))
}
