package plugin

import (
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// TestMain lets the test binary stand in for the Marmot binary as the launcher of a confined plugin.
func TestMain(m *testing.M) {
	if sandbox.IsLauncher(os.Args) {
		sandbox.RunLauncher()
	}
	os.Exit(m.Run())
}
