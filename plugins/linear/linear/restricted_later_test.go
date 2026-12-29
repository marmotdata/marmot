package linear

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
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

// recordLost writes what a run finds before and after the login lost its rights, which looks as if everything were gone, so nothing may leave the catalog.
func recordLost(t *testing.T, name string, run func() (*pluginsdk.DiscoveryResult, error), lose func()) {
	t.Helper()
	before, err := run()
	require.NoError(t, err)
	lose()
	after, err := run()
	require.NoError(t, err)
	require.Empty(t, after.Assets)
	raw, err := json.Marshal(map[string]any{"meta": Meta(), "before": before, "after": after, "lost": true})
	require.NoError(t, err)
	if dir := os.Getenv("MARMOT_RECORD_RUNS"); dir != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600)) //nolint:gosec // G703: the directory the check made
	}
}

// refuseIssues answers a team's issues with an error, for every team whose ID starts like that.
func (f *fakeLinear) refuseIssues(team string) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(f.t, err)
		if strings.Contains(string(body), "issues(first") && strings.Contains(string(body), `"team":"`+team) {
			http.Error(w, `{"errors":[{"message":"Bad request"}]}`, http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

func TestRecordWhatIsRestrictedLater(t *testing.T) {
	f := newFake(t)
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{endpoint: f.srv.URL}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"token": testAPIKey})
	}
	recordRuns(t, "a team with its issues", run, func() { f.opsVisibility = "private" })

	f = newFake(t)
	recordRuns(t, "a team while the issues of another are unread", run, func() { f.opsVisibility = "private" }, func() { f.refuseIssues("t-") })

	f = newFake(t)
	recordRuns(t, "every team", run, func() { f.opsVisibility, f.engVisibility = "private", "private" })
	f = newFake(t)
	recordLost(t, "no team is listed any more", run, func() { f.noTeams = true })

	// The project Platform holds issues of both teams.
	f = newFake(t)
	f.opsShares = true
	recordRuns(t, "a team with an issue in a shared project while the issues of another are unread", run, func() { f.opsVisibility = "private" }, func() { f.refuseIssues("t-eng") })
}
