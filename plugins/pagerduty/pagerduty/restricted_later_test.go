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

func TestRecordWhatIsRestrictedLater(t *testing.T) {
	f := newFakeWithSecurity(t)
	securityListedAs(f, "manager")
	desk := map[string]any{"id": "PSVC005", "type": "service", "name": "Payroll desk", "status": "active", "teams": []any{pdRef("PTEAM05", "team_reference", "Desk")}}
	f.teams = append(f.teams, map[string]any{"id": "PTEAM05", "type": "team", "name": "Desk", "default_role": "manager"})
	f.services = append(f.services, desk)
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return (&Source{baseURL: f.srv.URL}).Discover(t.Context(), pluginsdk.RawConfig{"token": testKey})
	}
	recordRuns(t, "the only service of a team", run, func() {
		securityListedAs(f, "none")
		desk["teams"] = []any{pdRef("PTEAM09", "team_reference", "Security")}
	})
}
