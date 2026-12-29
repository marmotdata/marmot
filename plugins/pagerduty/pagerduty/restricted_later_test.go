package pagerduty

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

func TestRecordWhatIsRestrictedLater(t *testing.T) {
	f := newFakeWithSecurity(t)
	securityListedAs(f, "manager")
	desk := map[string]any{"id": "PSVC005", "type": "service", "name": "Payroll desk", "status": "active", "teams": []any{pdRef("PTEAM05", "team_reference", "Desk")}}
	f.teams = append(f.teams, map[string]any{"id": "PTEAM05", "type": "team", "name": "Desk", "default_role": "manager"})
	f.services = append(f.services, desk)
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{baseURL: f.srv.URL}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"token": testKey})
	}
	recordRuns(t, "the only service of a team", run, func() {
		securityListedAs(f, "none")
		desk["teams"] = []any{pdRef("PTEAM09", "team_reference", "Security")}
	})

	f = newFake(t)
	everything := func() [][]map[string]any {
		return [][]map[string]any{f.policies, f.schedules, f.services}
	}
	recordRuns(t, "every team", run, func() {
		for _, team := range f.teams {
			team["default_role"] = "none"
		}
		owner := pdRef(f.teams[0]["id"].(string), "team_reference", "")
		for _, list := range everything() {
			for _, item := range list {
				item["teams"] = []any{owner}
			}
		}
		for _, b := range f.business {
			b["team"] = owner
		}
	})
	f = newFake(t)
	recordLost(t, "nothing is listed any more", run, func() {
		f.teams, f.policies, f.schedules, f.services, f.business = nil, nil, nil, nil, nil
	})
}
