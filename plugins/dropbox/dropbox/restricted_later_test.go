package dropbox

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
	f.account()
	// Policies holds the shared folder Legal alone.
	f.on(`files/list_folder {"path":"/Policies"`+listArg, 200, `{"entries":[
		{".tag":"folder","name":"Policies","path_lower":"/policies","path_display":"/Policies","id":"id:pol000000000000000001"},
		{".tag":"folder","name":"Legal","path_lower":"/policies/legal","path_display":"/Policies/Legal","id":"id:legal0000000000000001","sharing_info":{"read_only":false,"shared_folder_id":"84528192421","traverse_only":false,"no_access":false}}],
		"cursor":"lf2","has_more":true}`)
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
	}
	recordRuns(t, "the only folder in a folder", run, func() { f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`) })

	f = newFake(t)
	f.account()
	extra := map[string]any{"folders": []any{"/Policies"}, "include_shared_folders": false}
	recordRuns(t, "a folder while max_items leaves others unread", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tokenConfig(extra))
	}, func() {
		f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`)
	}, func() {
		extra["max_items"] = 1
	})
}
