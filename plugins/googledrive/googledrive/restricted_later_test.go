package googledrive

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
	drive := &fakeDrive{items: []driveItem{folder("finance", "Finance", "root"), folder("board", "Board", "finance"), file("minutes", "minutes.pdf", "application/pdf", "board")}}
	run := func() (*pluginsdk.DiscoveryResult, error) { return discover(t, drive, &countingSheets{}, nil), nil }
	recordRuns(t, "the only folder in a folder", run, func() { drive.items[1] = limitedFolder("board", "Board", "finance") })

	drive.items[0], drive.items[1] = folder("finance", "Finance", "drive-1"), folder("board", "Board", "finance")
	config := pluginsdk.RawConfig{"drive_id": "drive-1"}
	// With anything left out, a run names no part as unread and fails when a spreadsheet is unread too.
	recordRuns(t, "a folder while max_files cuts the list short", func() (*pluginsdk.DiscoveryResult, error) {
		return discover(t, drive, &countingSheets{}, config), nil
	}, func() {
		drive.items[1] = limitedFolder("board", "Board", "finance")
	}, func() {
		config["max_files"] = len(drive.items)
	})
}
