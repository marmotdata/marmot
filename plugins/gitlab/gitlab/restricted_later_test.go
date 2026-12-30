package gitlab

import (
	"encoding/json"
	"net/http"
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
		return (&Source{}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"instance_url": f.srv.URL, "token": testToken, "include_branches": false, "include_merge_requests": false})
	}
	answers := func(path string, answer http.HandlerFunc) {
		next := f.srv.Config.Handler
		f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.EscapedPath() == path {
				answer(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	confidential := func() {
		answers("/api/v4/projects/20/issues", func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"iid": 3, "title": "Loads are slow", "confidential": true}})
		})
	}
	recordRuns(t, "the only issue of a project", run, confidential)
	f = newFake(t)
	recordRuns(t, "an issue while the subgroups are unread", run, confidential, func() {
		answers("/api/v4/groups/1/descendant_groups", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"message":"400 Bad request"}`, http.StatusBadRequest)
		})
	})

	// Everything is open first, or nothing could be narrower than what holds it.
	opened := map[string]map[string]any{"acme": forAll, "acme/data": forAll, "acme/website": forAll, "acme/data/pipelines": forAll}
	narrow := func(path string, to map[string]any) func() {
		return func() { f.change(map[string]map[string]any{path: to}) }
	}
	for name, c := range map[string]struct {
		path string
		to   map[string]any
	}{
		"the only subgroup":                    {"acme/data", forMembers},
		"the only project of a subgroup":       {"acme/data/pipelines", forMembers},
		"the issues of the only one with some": {"acme/data/pipelines", having(forAll, "issues_access_level", "private")},
	} {
		f = newFake(t)
		f.change(opened)
		recordRuns(t, name, run, narrow(c.path, c.to))
	}

	// Marmot keeps several of a kind that all go at once, unless the run names them.
	f = newFake(t)
	f.change(opened)
	answers("/api/v4/projects/20/issues", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"iid": 3, "title": "Loads are slow", "confidential": false}, {"iid": 4, "title": "Loads are late", "confidential": false}})
	})
	recordRuns(t, "all issues there are", run, narrow("acme/data/pipelines", having(forAll, "issues_access_level", "private")))
	f = newFake(t)
	f.change(opened)
	recordRuns(t, "all projects there are", run, func() {
		f.change(map[string]map[string]any{"acme/website": forMembers, "acme/data/pipelines": forMembers})
	})
}
