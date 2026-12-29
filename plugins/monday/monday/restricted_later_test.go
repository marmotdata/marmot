package monday

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// recordRuns writes what a run finds before and after a change, for TestWhatIsRestrictedLaterLeavesTheCatalog in internal/core/runs, which runs this test.
func recordRuns(t *testing.T, name string, run func() (*pluginsdk.DiscoveryResult, error), restrict func()) {
	t.Helper()
	before, err := run()
	require.NoError(t, err)
	restrict()
	after, err := run()
	require.NoError(t, err)
	raw, err := json.Marshal(map[string]any{"meta": Meta(), "before": before, "after": after})
	require.NoError(t, err)
	if dir := os.Getenv("MARMOT_RECORD_RUNS"); dir != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600)) //nolint:gosec // G703: the directory the check made
	}
}

func TestRecordWhatIsRestrictedLater(t *testing.T) {
	f := newFake(t)
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(t.Context(), pluginsdk.RawConfig{"token": testToken})
	}
	recordRuns(t, "the only board of a workspace", run, func() { f.board("2003")["board_kind"] = "private" })
}
