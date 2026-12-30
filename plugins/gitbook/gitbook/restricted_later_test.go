package gitbook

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
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
	}
	recordRuns(t, "the only space of a collection", run, func() { f.item(secondSpaces, "sp2")["defaultLevel"] = nil })

	f = newFake(t)
	extra := map[string]any{}
	recordRuns(t, "a space while max_pages leaves pages of another unread", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(extra))
	}, func() {
		f.item(secondSpaces, "sp2")["defaultLevel"] = nil
	}, func() {
		extra["max_pages"] = 1
	})

	// Only its collection tells who may open On-call.
	f = newFake(t)
	board := map[string]any{"object": "space", "id": "sp4", "title": "Board", "visibility": "private", "organization": "org1", "defaultLevel": "read"}
	spaces := f.routes[secondSpaces].(map[string]any)
	spaces["items"] = append(spaces["items"].([]any), board)
	f.routes["/spaces/sp4/content"] = map[string]any{"object": "revision", "id": "rev-sp4-1", "pages": []any{}}
	recordRuns(t, "a space while no collection is listed", run, func() {
		f.item(secondSpaces, "sp4")["defaultLevel"] = nil
	}, func() {
		f.routes[collectionsRoute] = map[string]any{"items": []any{}}
	})
}
