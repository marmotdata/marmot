package sandbox

import (
	"os"
	"testing"
)

// TestMain lets the test binary stand in for the Marmot binary as the launcher of a confined plugin. MARMOT_SANDBOX_DEBUG shows what the plugins write to their standard error.
// fixtureDir is where the tests built their plugin, if they did.
var fixtureDir string

func TestMain(m *testing.M) {
	if IsLauncher(os.Args) {
		RunLauncher()
	}
	if os.Getenv("MARMOT_SANDBOX_DEBUG") != "" {
		debugOutput = os.Stderr
	}
	// Marmot hides its memory before it starts any plugin, which changes what the kernel lets it do to the processes it starts, so the tests run as it does.
	if err := HideMemory(); err != nil {
		panic(err)
	}
	code := m.Run()
	// Only the process that built the fixture has its directory: one started from this binary leaves it alone.
	if fixtureDir != "" {
		_ = os.RemoveAll(fixtureDir)
	}
	os.Exit(code)
}
