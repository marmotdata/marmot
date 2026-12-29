package dropbox

import (
	"encoding/json"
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
	f := newFake(t)
	f.account()
	// Policies holds the shared folder Legal alone.
	f.on(`files/list_folder {"path":"/Policies"`+listArg, 200, `{"entries":[
		{".tag":"folder","name":"Policies","path_lower":"/policies","path_display":"/Policies","id":"id:pol000000000000000001"},
		{".tag":"folder","name":"Legal","path_lower":"/policies/legal","path_display":"/Policies/Legal","id":"id:legal0000000000000001","sharing_info":{"read_only":false,"shared_folder_id":"84528192421","traverse_only":false,"no_access":false}}],
		"cursor":"lf2","has_more":true}`)
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
	}
	recordRuns(t, "the only folder in a folder", run, func() { f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`) })

	f = newFake(t)
	f.account()
	extra := map[string]any{"folders": []any{"/Policies"}, "include_shared_folders": false}
	recordRuns(t, "a folder while max_items leaves others unread", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tokenConfig(extra))
	}, func() {
		f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`)
	}, func() {
		extra["max_items"] = 1
	})

	// Archive is in Legal, and the pipeline names it.
	f = newFake(t)
	f.account()
	f.on(`files/list_folder {"path":"/Policies/Legal/Archive"`+listArg, 200, `{"entries":[
		{".tag":"file","name":"old.docx","path_lower":"/policies/legal/archive/old.docx","path_display":"/Policies/Legal/Archive/old.docx","id":"id:old0000000000000000001","rev":"0161","size":1024,"is_downloadable":true}],"cursor":"a","has_more":false}`)
	f.on(`files/get_metadata {"path":"/Policies/Legal/Archive"}`, 200, `{".tag":"folder","name":"Archive","path_lower":"/policies/legal/archive","path_display":"/Policies/Legal/Archive","id":"id:archive00000000000001"}`)
	within := map[string]any{"folders": []any{"/Policies", "/Policies/Legal/Archive"}, "include_shared_folders": false}
	recordRuns(t, "a folder that holds one the pipeline names while max_items leaves that unread", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tokenConfig(within))
	}, func() {
		f.restrictLegal(`"access_inheritance":{".tag":"no_inherit"}`)
	}, func() {
		within["max_items"] = 1
	})

	f = newFake(t)
	f.account()
	first, last := f.routes[`sharing/list_folders `+compact(`{"limit":1000}`)], f.routes[`sharing/list_folders/continue {"cursor":"sf2"}`]
	f.on(`files/list_folder {"path":"/policies/legal"`+listArg, 200, `{"entries":[{".tag":"file","name":"terms.pdf","path_lower":"/policies/legal/terms.pdf","path_display":"/Policies/Legal/terms.pdf","id":"id:terms000000000000001","rev":"01","size":10,"is_downloadable":true}],"cursor":"c","has_more":false}`)
	shared := func(first, last string) {
		f.on(`sharing/list_folders {"limit":1000}`, 200, first)
		f.on(`sharing/list_folders/continue {"cursor":"sf2"}`, 200, last)
	}
	run = func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), tokenConfig(nil))
	}
	recordRuns(t, "every shared folder", run, func() {
		shared(strings.ReplaceAll(first.body, `"access_inheritance":{".tag":"inherit"}`, `"access_inheritance":{".tag":"no_inherit"}`),
			strings.ReplaceAll(last.body, `"folder_id":`, `"access_inheritance":{".tag":"no_inherit"},"folder_id":`))
	})
	shared(first.body, last.body)
	recordLost(t, "no shared folder is listed any more", run, func() { shared(`{"entries":[],"cursor":"sf2"}`, `{"entries":[]}`) })
}
