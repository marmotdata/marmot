package atlassian

import (
	"cmp"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
	run := func() (*pluginsdk.DiscoveryResult, error) { return f.discoverUnread(t, nil), nil }
	recordRuns(t, "a page beside others", run, func() { f.states = map[string]string{"pages/p-run": "VIEW_RESTRICTED"} })
	recordRuns(t, "the page above all others of a space", run, func() { f.states = map[string]string{"pages/p-home": "VIEW_RESTRICTED"} })
	recordRuns(t, "every issue of a project", run, func() {
		f.answer(func(r *http.Request) bool {
			return r.URL.Path == "/rest/api/3/search/jql" && strings.Contains(r.URL.Query().Get("jql"), `"ENG"`)
		}, map[string]any{"isLast": true, "issues": []any{
			map[string]any{"id": "ENG-2", "key": "ENG-2", "fields": map[string]any{"summary": "Flaky deploys", "security": map[string]any{"id": "1"}}},
			map[string]any{"id": "ENG-3", "key": "ENG-3", "fields": map[string]any{"summary": "Slow builds", "security": map[string]any{"id": "1"}}},
		}})
	})
	f = newFake(t)
	recordRuns(t, "the page above others while Jira is unread", run, func() {
		f.states = map[string]string{"pages/p-home": "VIEW_RESTRICTED"}
	}, func() {
		f.answer(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/project/search" }, map[string]any{"isLast": true, "values": []any{}})
	})
	f = newFake(t)
	recordRuns(t, "a project with its issues while another's are unread", run, func() {
		f.answer(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/project/search" }, map[string]any{"isLast": true, "values": []any{
			map[string]any{"id": "1", "key": "ENG", "name": "Engineering", "isPrivate": true}, map[string]any{"id": "2", "key": "OPS", "name": "Operations"},
		}})
	}, func() {
		f.refuse(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/search/jql" })
	})

	jiraOnly := func() (*pluginsdk.DiscoveryResult, error) {
		return f.discoverUnread(t, map[string]any{"include_confluence": false}), nil
	}
	projects := func(values ...any) func() {
		return func() {
			f.answer(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/project/search" }, map[string]any{"isLast": true, "values": append([]any{}, values...)})
		}
	}
	private := projects(map[string]any{"id": "1", "key": "ENG", "name": "Engineering", "isPrivate": true}, map[string]any{"id": "2", "key": "OPS", "name": "Operations", "isPrivate": true})
	f = newFake(t)
	recordRuns(t, "every project", jiraOnly, private)
	f = newFake(t)
	recordLost(t, "no project is listed any more", jiraOnly, projects())
	f = newFake(t)
	recordLost(t, "only a private project is listed", jiraOnly, projects(map[string]any{"id": "1", "key": "ENG", "name": "Engineering", "isPrivate": true}), "Engineering")
	hidden := map[string]any{"id": "3", "key": "HR", "name": "People", "isPrivate": true}
	f = newFake(t)
	projects(map[string]any{"id": "1", "key": "ENG", "name": "Engineering"}, hidden)()
	recordLost(t, "only a project that was always private is listed", jiraOnly, projects(hidden), neverHad)
	f = newFake(t)
	recordRuns(t, "every project while Confluence lists no space", run, private, func() {
		f.answer(func(r *http.Request) bool { return r.URL.Path == "/wiki/api/v2/spaces" }, map[string]any{"results": []any{}, "_links": map[string]any{}})
	})
}
