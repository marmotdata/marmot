package discourse

import (
	"cmp"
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

// neverHad stands for something closed from the start, which the first run did not send either.
const neverHad = "never had"

// recordLost writes what a run finds before and after the login lost its rights, which looks as if everything were gone but the assets with these names, which it still sees and names as closed. Nothing else may leave the catalog.
func recordLost(t *testing.T, name string, run func() (*pluginsdk.DiscoveryResult, error), lose func(), closed ...string) {
	t.Helper()
	before, err := run()
	require.NoError(t, err)
	lose()
	after, err := run()
	require.NoError(t, err)
	names := map[string]string{}
	for _, a := range before.Assets {
		if a.Name != nil {
			names[*a.MRN] = *a.Name
		}
	}
	var named []string
	for _, a := range after.Assets {
		require.Nil(t, a.Name)
		named = append(named, cmp.Or(names[*a.MRN], neverHad))
	}
	require.ElementsMatch(t, closed, named)
	raw, err := json.Marshal(map[string]any{"meta": Meta(), "before": before, "after": after, "lost": true})
	require.NoError(t, err)
	if dir := os.Getenv("MARMOT_RECORD_RUNS"); dir != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600)) //nolint:gosec // G703: the directory the check made
	}
}

func TestRecordWhatIsRestrictedLater(t *testing.T) {
	f := newFake(t)
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"topic_categories": []any{"engineering/runbooks"}}))
	}
	recordRuns(t, "a category in another", run, func() { f.categories[1]["read_restricted"] = true })
	recordRuns(t, "a category with all below it", run, func() { f.categories[0]["read_restricted"] = true })

	f = newFake(t)
	run = func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"include_tags": false, "include_groups": false}))
	}
	recordRuns(t, "every category", run, func() {
		for _, c := range f.categories {
			c["read_restricted"] = true
		}
	})
	f = newFake(t)
	f.onlyServices = true
	recordRuns(t, "every category and tag", func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"include_groups": false, "topic_categories": []any{"engineering/runbooks"}}))
	}, func() {
		f.servicesFor = "3"
		for _, c := range f.categories {
			c["read_restricted"] = true
		}
	})
	f = newFake(t)
	recordLost(t, "no category is listed any more", run, func() { f.categories = nil })
	f = newFake(t)
	f.categories = append(f.categories, map[string]any{"id": 4, "name": "Sales", "slug": "sales", "read_restricted": false, "topic_count": 0})
	recordLost(t, "only a restricted category is listed", run, func() {
		f.categories = f.categories[3:]
		f.categories[0]["read_restricted"] = true
	}, "Sales")
	f = newFake(t)
	recordLost(t, "only a category that was always restricted is listed", run, func() { f.categories = f.categories[2:] }, neverHad, neverHad)
}
