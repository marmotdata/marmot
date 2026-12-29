package outline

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
	f := workspaceFake(t)
	archive := collectionData(otherColl, "zzbfccA6uV", "Archive")
	f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), archive})
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
	}
	recordRuns(t, "a collection with its document", run, func() { archive["permission"] = nil })
	archive["permission"] = "read"
	recordRuns(t, "the only document of a collection", run, func() {
		f.handle("documents.list", func(body map[string]any) (int, any) {
			data := []any{doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true)}
			if body["collectionId"] == otherColl {
				data = []any{doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", false)}
			}
			return 200, map[string]any{"ok": true, "data": data, "pagination": map[string]any{"offset": body["offset"], "limit": body["limit"]}}
		})
	})
}
