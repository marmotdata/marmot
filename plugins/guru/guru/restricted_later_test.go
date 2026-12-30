package guru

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
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"collections": []any{col1}}))
	}
	recordRuns(t, "a card of the collection", run, func() { f.cards[c3]["shareStatus"] = "PRIVATE" })
	// Folder f2 holds no other card.
	recordRuns(t, "both cards of a folder", run, func() { f.cards[c1]["shareStatus"], f.cards[c2]["shareStatus"] = "PRIVATE", "PRIVATE" })
	f = newFake(t)
	recordRuns(t, "every card", run, func() {
		for _, c := range f.cards {
			c["shareStatus"] = "PRIVATE"
		}
	})
	f = newFake(t)
	recordRuns(t, "the only collection", run, func() { f.access = map[string][]any{col1: {accessJSON("g-half", 10)}} })
	f = newFake(t)
	both := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
	}
	recordRuns(t, "a collection beside another", both, func() { f.access = map[string][]any{col1: {accessJSON("g-half", 10)}} })
}
