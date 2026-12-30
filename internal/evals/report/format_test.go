package report

import (
	"os"
	"path/filepath"
	"strings"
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
	require.Empty(t, TurnedAway(2))
	require.Contains(t, TurnedAway(3), "three runs in a row")
	for failure, kind := range map[string]string{
		"chat completions api: the reply broke off: Internal error": "broke_off", "chat completions api: reading the streamed reply: unexpected EOF": "broke_off",
		"chat completions api: status 429: slow down": "busy", "model_busy: The model is busy": "busy", "chat completions api: status 500: oops": "failed", "model_error: it could not be reached": "failed",
		"messages api: status 400: the prompt is too long": "", "": "",
	} {
		got, _, _ := strings.Cut(EndedBy(failure), ":")
		require.Equal(t, kind, got, failure)
	}
}
