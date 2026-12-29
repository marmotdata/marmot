package github

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	f := childFixture(t)
	f.noGraphQL = true
	delete(f.repos["pipelines"].meta, "private")
	delete(f.repos["pipelines"].meta, "visibility")
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"include_private": false}))
	}
	recordRuns(t, "a repository", run, func() { f.repos["website"].meta["private"] = true })
	f.repos["website"].meta["private"] = false
	recordRuns(t, "a repository while the branches of another are unread", run, func() {
		f.repos["website"].meta["private"] = true
	}, func() {
		f.refuse(func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/branches") })
	})
}
