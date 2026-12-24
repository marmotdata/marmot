package cmd

import (
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// asMarmot makes the test binary run Execute with the arguments it was given.
const asMarmot = "TEST_RUN_AS_MARMOT"

// TestMain lets the test binary stand in for the Marmot binary as the launcher of a confined plugin, which the sandbox self-test starts.
func TestMain(m *testing.M) {
	if sandbox.IsLauncher(os.Args) {
		sandbox.RunLauncher()
	}
	if os.Getenv(asMarmot) != "" {
		plugin.GetRegistry().Replace(pluginsdk.Meta{ID: countedPlugin}, countedSource{})
		if err := Execute(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
