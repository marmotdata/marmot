package asana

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
		return (&Source{baseURL: f.srv.URL}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"token": testToken})
	}
	// The team Marketing holds no other project.
	recordRuns(t, "the only project of a team", run, func() { f.projects["3002"]["privacy_setting"] = "private" })
	f = newFake(t)
	recordRuns(t, "every project, portfolio, goal and custom field", run, func() {
		for _, p := range f.projects {
			p["privacy_setting"] = "private"
		}
		for _, w := range []string{"1001", "1002"} {
			for _, p := range f.portfolios[w] {
				p["privacy_setting"] = "private"
			}
			for _, c := range f.customFields[w] {
				c["privacy_setting"] = "private"
			}
		}
		for _, g := range f.goals {
			g["privacy_setting"] = "private"
		}
	})
}
