package mediawiki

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
	seedWiki(f)
	config := signedIn
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(config))
	}
	limit := func(titles ...string) func() {
		return func() {
			for _, title := range titles {
				f.limited[title] = true
			}
		}
	}
	recordRuns(t, "a page beside others", run, limit("Main Page"))
	clear(f.limited)
	recordRuns(t, "the last page of a category", run, limit("Orders"))
	clear(f.limited)
	recordRuns(t, "every page", run, limit("Main Page", "Orders", "Runbooks"))
	clear(f.limited)
	config = and(signedIn, map[string]any{"namespaces": []any{0, 12}})
	recordRuns(t, "the only page of a namespace", run, limit("Help:Style"))
	clear(f.limited)
	recordRuns(t, "a page while max_pages leaves others unread", run, limit("Main Page"), func() {
		config = and(config, map[string]any{"max_pages": 1})
	})
}
