package sharepoint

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
	f.tenant()
	channel := func(membership string) {
		f.on("GET /teams/"+testTeam+"/channels", 200, `{"value": [{"id": "`+testChannel+`", "displayName": "General", "membershipType": "`+membership+`"}]}`)
	}
	channel("standard")
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tenantConfig(map[string]any{"include_team_sites": false}))
	}
	recordRuns(t, "the only channel of a team", run, func() { channel("private") })
	recordRuns(t, "a page", run, func() {
		f.on("GET /sites/"+testSite+"/pages/microsoft.graph.sitePage", 200, `{"value": [{"id": "`+testPage+`", "name": "Plans.aspx", "title": "Plans for spring", "publishingState": {"level": "draft"}}]}`)
	})

	f = newFake(t)
	f.tenant()
	channel("standard")
	extra := map[string]any{}
	recordRuns(t, "a channel and a page while max_files leaves files unread", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tenantConfig(extra))
	}, func() {
		channel("private")
		f.on("GET /sites/"+testSite+"/pages/microsoft.graph.sitePage", 200, `{"value": [{"id": "`+testPage+`", "name": "Plans.aspx", "title": "Plans for spring", "publishingState": {"level": "draft"}}]}`)
	}, func() {
		extra["max_files"] = 1
	})
}
