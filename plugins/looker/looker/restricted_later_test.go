package looker

import (
	"cmp"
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
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"folders": []any{"Shared", "Marketing"}}))
	}
	folders := func(finance, marketing string) {
		f.set("GET /folders", j(`[{"id":"1","name":"Shared","is_shared_root":true},{"id":"2","name":"Users","is_users_root":true},
			{"id":"5","name":"Finance",`+finance+`},{"id":"6","name":"`+marketing+`","parent_id":"1"},{"id":"7","name":"Ada Lovelace","parent_id":"2","is_personal":true}]`))
	}
	open, personal := `"parent_id":"6"`, `"parent_id":"7","is_personal_descendant":true`
	folders(open, "Marketing")
	recordRuns(t, "a folder", run, func() { folders(personal, "Marketing") })
	folders(open, "Marketing")
	recordRuns(t, "a folder while another that is named is unread", run, func() { folders(personal, "Marketing") }, func() { folders(personal, "Sales") })

	// The pipeline names a folder that moved into a personal one and catalogs nothing else.
	folders(open, "Marketing")
	recordRuns(t, "the only folder", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"folders": []any{"Finance"}, "models": []any{"none"}, "include_connections": false}))
	}, func() { folders(personal, "Marketing") })

	folders(open, "Marketing")
	recordLost(t, "only a personal folder is listed", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"models": []any{"none"}, "include_connections": false}))
	}, func() {
		f.set("GET /folders", j(`[{"id":"5","name":"Finance",`+personal+`}]`))
	}, "Finance", "Weekly orders", neverHad, "Revenue", "Orders by status", "Weekly orders")
	folders(personal, "Marketing")
	recordLost(t, "only a folder that was always personal is listed", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"models": []any{"none"}, "include_connections": false}))
	}, func() {
		f.set("GET /folders", j(`[{"id":"5","name":"Finance",`+personal+`}]`))
	}, neverHad, neverHad, neverHad, neverHad, neverHad, neverHad)
}
