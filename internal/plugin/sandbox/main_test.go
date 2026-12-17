package sandbox

import (
	"os"
	"testing"
)

// TestMain lets the test binary stand in for the Marmot binary as the launcher of a confined plugin. MARMOT_SANDBOX_DEBUG shows what the plugins write to their standard error.
func TestMain(m *testing.M) {
	if IsLauncher(os.Args) {
		RunLauncher()
	}
	if os.Getenv("MARMOT_SANDBOX_DEBUG") != "" {
		debugOutput = os.Stderr
	}
	os.Exit(m.Run())
}
