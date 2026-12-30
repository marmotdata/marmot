package plugin

import (
	"os"
	"sync"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// TestMain lets the test binary stand in for the Marmot binary as the launcher of a confined plugin.
func TestMain(m *testing.M) {
	if sandbox.IsLauncher(os.Args) {
		sandbox.RunLauncher()
	}
	code := m.Run()
	for _, dir := range fixtureDirs {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

var (
	fixtureDirsMu sync.Mutex
	fixtureDirs   []string
)

// fixtureDir makes a directory for a plugin that is built once and used by many tests, which TestMain removes after the last of them. Only the process that made it does: one started from this binary has made none.
func fixtureDir(name string) (string, error) {
	dir, err := os.MkdirTemp("", name)
	if err != nil {
		return "", err
	}
	fixtureDirsMu.Lock()
	defer fixtureDirsMu.Unlock()
	fixtureDirs = append(fixtureDirs, dir)
	return dir, nil
}
