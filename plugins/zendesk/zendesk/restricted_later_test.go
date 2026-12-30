package zendesk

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
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
	}
	recordRuns(t, "the only article of a section", run, func() {
		f.override(get(subDocs, "/api/v2/help_center/articles", listPage("articles", "", map[string]any{"id": 34, "section_id": 23, "title": "API tokens", "draft": false, "user_segment_id": 7})))
	})
	f = newFake(t)
	recordRuns(t, "every article", run, func() {
		f.override(get(subAcme, "/api/v2/help_center/articles", listPage("articles", "",
			map[string]any{"id": 31, "section_id": 22, "title": "Reset your password", "draft": false, "user_segment_id": 7},
			map[string]any{"id": 33, "section_id": 21, "title": "Single sign-on for staff", "draft": false, "user_segment_id": 7})))
		f.override(get(subDocs, "/api/v2/help_center/articles", listPage("articles", "", map[string]any{"id": 34, "section_id": 23, "title": "API tokens", "draft": false, "user_segment_id": 7})))
	})
}
