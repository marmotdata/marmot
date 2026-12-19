//go:build darwin || (linux && (amd64 || arm64))

package sandbox

import "testing"

// TestPluginSocketPathFitsTheSystemsLimit checks that the longest path go-plugin's socket can have inside a plugin's TMPDIR fits the system's limit on Unix socket paths: past it the plugin fails to listen and never answers the host. macOS makes the base directory in a fixed short root; Linux makes it in the host's temporary directory and refuses one too long.
func TestPluginSocketPathFitsTheSystemsLimit(t *testing.T) {
	root := baseRoot()
	if got := worstSocketPath(root); got > maxSocketPath {
		t.Fatalf("the plugin's socket path can be %d bytes under %s, past the limit of %d", got, root, maxSocketPath)
	}
}
