package outline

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
	f := workspaceFake(t)
	archive := collectionData(otherColl, "zzbfccA6uV", "Archive")
	f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), archive})
	run := func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
	}
	recordRuns(t, "a collection with its document", run, func() { archive["permission"] = nil })
	archive["permission"] = "read"
	recordRuns(t, "the only document of a collection", run, func() {
		f.handle("documents.list", func(body map[string]any) (int, any) {
			data := []any{doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true)}
			if body["collectionId"] == otherColl {
				data = []any{doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", false)}
			}
			return 200, map[string]any{"ok": true, "data": data, "pagination": map[string]any{"offset": body["offset"], "limit": body["limit"]}}
		})
	})

	f = workspaceFake(t)
	f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), archive})
	published := true
	f.handle("documents.list", func(body map[string]any) (int, any) {
		data := []any{doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true)}
		if body["collectionId"] == otherColl {
			data = []any{doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", published), doc("22222222-3333-4444-8555-666666666666", "Z1w2E3r4T5", "New notes", "", otherColl, "", !published)}
		}
		return 200, map[string]any{"ok": true, "data": data, "pagination": map[string]any{"offset": body["offset"], "limit": body["limit"]}}
	})
	extra := map[string]any{}
	recordRuns(t, "a document while max_documents leaves others unread", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(extra))
	}, func() {
		published = false
	}, func() {
		extra["max_documents"] = 1
	})

	// The draft still holds a published document, which max_documents leaves unread.
	f = workspaceFake(t)
	f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), archive})
	published = true
	const child, below = "22222222-3333-4444-8555-666666666666", "33333333-4444-4555-8666-777777777777"
	f.handle("documents.list", func(body map[string]any) (int, any) {
		data := []any{doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true)}
		if body["collectionId"] == otherColl {
			data = []any{doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", published), doc(child, "Z1w2E3r4T5", "New notes", "", otherColl, docOther, true), doc(below, "Y1w2E3r4T5", "Newer notes", "", otherColl, child, true)}
		}
		return 200, map[string]any{"ok": true, "data": data, "pagination": map[string]any{"offset": body["offset"], "limit": body["limit"]}}
	})
	extra = map[string]any{}
	recordRuns(t, "a document that holds published ones past max_documents", func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(extra))
	}, func() {
		published = false
	}, func() {
		extra["max_documents"] = 1
	})

	f = workspaceFake(t)
	engineering := collectionData(testCollection, "mqbfccA6uV", "Engineering")
	f.on("collections.list", []any{engineering})
	run = func() (*pluginsdk.DiscoveryResult, error) {
		return f.source().Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"include_groups": false}))
	}
	recordRuns(t, "every collection", run, func() { engineering["permission"] = nil })
	engineering["permission"] = "read"
	recordLost(t, "no collection is listed any more", run, func() { f.on("collections.list", []any{}) })
}
