package report

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestALaunchReadsBackAsItWasSaved(t *testing.T) {
	root := t.TempDir()
	want := []Launch{
		{Path: filepath.Join(root, "a", "chat"), Meta: Meta{Suite: "chat", Model: "one", Prompts: []string{Hash([]byte("prompt"))}, Finished: true}, Results: []Result{{Case: "c1", Run: 1, Passed: true, Seconds: 1.5, CacheRead: 7}}},
		{Path: filepath.Join(root, "b"), Meta: Meta{Suite: "chat", Model: "two"}, Results: []Result{{Case: "c1", Run: 1, Problems: []string{"no_answer"}}}},
	}
	for _, l := range want {
		d, err := Create(l.Path, Secret{})
		require.NoError(t, err)
		require.NoError(t, d.Save(l.Meta, l.Results))
	}
	// A launch named twice counts once
	got, err := Load(root, filepath.Join(root, "b"))
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestALaunchNeverWritesOverAnother(t *testing.T) {
	dir := t.TempDir()
	d, err := Create(dir, Secret{})
	require.NoError(t, err)
	require.NoError(t, d.Save(Meta{}, nil))
	_, err = Create(dir, Secret{})
	require.ErrorContains(t, err, "already holds results")
}

func TestLoadSaysWhatIsMissing(t *testing.T) {
	dir := t.TempDir()
	_, err := Load(dir)
	require.ErrorContains(t, err, "holds no results")
	require.NoError(t, os.WriteFile(filepath.Join(dir, MetaFile), []byte("{}"), 0o600))
	_, err = Load(dir)
	require.ErrorContains(t, err, "results.json is missing")
}

func TestALaunchItsProviderTurnsAwayCountsForNothing(t *testing.T) {
	require.Empty(t, TurnedAway(0, 0, 12))
	require.Empty(t, TurnedAway(1, 1, 12))
	require.Empty(t, TurnedAway(30, 2, 300))
	require.Contains(t, TurnedAway(2, 1, 12), "2 of 12")
	require.Contains(t, TurnedAway(31, 1, 300), "31 of 300")
	require.Contains(t, TurnedAway(3, 3, 300), "three runs in a row")
}
