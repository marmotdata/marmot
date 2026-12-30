package bookstack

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
	extra := map[string]any{}
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(extra))
	}
	recordRuns(t, "a page beside others", run, func() { f.set["page/11"] = onlyRole4 })
	f = newFake(t)
	recordRuns(t, "the last page of a book", run, func() { f.set["page/20"] = onlyRole4 })
	f = newFake(t)
	recordRuns(t, "a book with all in it", run, func() { f.set["book/1"] = onlyRole4 })
	f = newFake(t)
	recordRuns(t, "every page", run, func() {
		for _, k := range []string{"page/10", "page/11", "page/12", "page/20"} {
			f.set[k] = onlyRole4
		}
	})
	f = newFake(t)
	recordRuns(t, "everything", run, func() {
		for _, k := range []string{"bookshelf/5", "bookshelf/6", "book/1", "book/3"} {
			f.set[k] = onlyRole4
		}
	})
}

// Past max_pages nobody asks who may see a page, so the ones there go as soon as something is left out.
func TestRecordWhatIsRestrictedPastMaxPages(t *testing.T) {
	f := newFake(t)
	f.set["page/10"] = onlyRole4
	r, err := (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"max_pages": 1}))
	require.NoError(t, err)
	require.NotEmpty(t, r.NotRead)
	gone := map[string]bool{}
	for _, a := range r.Assets {
		if a.AttachOnly {
			gone[*a.MRN] = true
		}
	}
	for _, id := range []string{"10", "12", "20"} {
		require.True(t, gone[f.mrn("page", id)], id)
	}
	require.False(t, gone[f.mrn("page", "11")])
	require.False(t, gone[f.mrn("chapter", "2")])
}
