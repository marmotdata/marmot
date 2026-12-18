package cmd

import (
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// TestMain lets the test binary stand in for the Marmot binary as the launcher of a confined plugin, which the sandbox self-test starts.
func TestMain(m *testing.M) {
	if sandbox.IsLauncher(os.Args) {
		sandbox.RunLauncher()
	}
	os.Exit(m.Run())
}
