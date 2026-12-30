package monday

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
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"token": testToken})
	}
	recordRuns(t, "the only board of a workspace", run, func() { f.board("2003")["board_kind"] = "private" })

	f = newFake(t)
	recordRuns(t, "every workspace", run, func() {
		for _, w := range f.workspaces {
			w["kind"] = "closed"
		}
		for _, b := range f.boards {
			b["board_kind"] = "private"
		}
	})
	f = newFake(t)
	recordLost(t, "no workspace is listed any more", run, func() { f.workspaces, f.boards = nil, nil })
	f = newFake(t)
	recordLost(t, "only a closed workspace is listed", run, func() {
		f.workspaces, f.boards = f.workspaces[1:], []map[string]any{f.board("2003")}
		f.workspaces[0]["kind"] = "closed"
	}, "Marketing", "Campaign calendar")
	f = newFake(t)
	f.workspaces[1]["kind"] = "closed"
	recordLost(t, "only a workspace that was always closed is listed", run, func() {
		f.workspaces, f.boards = f.workspaces[1:], []map[string]any{f.board("2003")}
	}, neverHad, neverHad)

	f = newFake(t)
	recordLost(t, "only a board tells of its closed workspace", run, func() {
		f.workspaces, f.unlisted, f.boards = nil, f.workspaces[1:], []map[string]any{f.board("2003")}
		f.unlisted[0]["kind"] = "closed"
	}, "Marketing", "Campaign calendar")

	f = newFake(t)
	recordRuns(t, "a board while no workspace is listed", run, func() { f.board("2003")["board_kind"] = "private" }, func() { f.workspaces = nil })
	f = newFake(t)
	recordRuns(t, "a board while the workspace of others is not known", run, func() { f.board("2003")["board_kind"] = "private" }, func() {
		f.board("2001")["workspace_id"], f.board("2002")["workspace_id"], f.workspaces = "1999", "1999", f.workspaces[1:]
	})
}
