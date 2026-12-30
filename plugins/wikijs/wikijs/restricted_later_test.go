package wikijs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// recordRuns writes what a run finds before and after a change, and what it still finds when it leaves another part unread besides, for TestWhatIsRestrictedLaterLeavesTheCatalog in internal/core/runs, which runs this test.
func recordRuns(t *testing.T, name string, run func() (*pluginsdk.DiscoveryResult, error), restrict func(), unread ...func()) {
	t.Helper()
	before, err := run()
	require.NoError(t, err)
	restrict()
	after, err := run()
	require.NoError(t, err)
	still := after
	for _, u := range unread {
		u()
		after, err = run()
		require.NoError(t, err)
	}
	raw, err := json.Marshal(map[string]any{"meta": Meta(), "before": before, "still": still, "after": after})
	require.NoError(t, err)
	if dir := os.Getenv("MARMOT_RECORD_RUNS"); dir != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600)) //nolint:gosec // G703: the directory the check made
	}
}

func TestRecordWhatIsRestrictedLater(t *testing.T) {
	f := newFake(t)
	staff := func(rules ...map[string]any) {
		f.groups = []fakeGroup{readers(3, 20, append([]map[string]any{rule("START", "", false)}, rules...)...)}
	}
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
	}
	recordRuns(t, "a page beside others", run, func() { staff(rule("EXACT", "home", true)) })
	staff()
	recordRuns(t, "the last page of a folder", run, func() { staff(rule("EXACT", "engineering/runbooks/deploy", true)) })
	staff()
	recordRuns(t, "every folder", run, func() { staff(rule("START", "engineering", true)) })
	staff()
	recordRuns(t, "every page", run, func() { staff(rule("START", "", true)) })
}
