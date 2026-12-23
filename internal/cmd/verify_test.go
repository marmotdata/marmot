package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runAgainst runs marmot with args against a server that answers with serve, and returns what it printed.
func runAgainst(t *testing.T, serve http.HandlerFunc, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(serve)
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	previous := viper.GetString("host")
	viper.Set("host", srv.URL)
	viper.Set("api_key", "test")
	t.Cleanup(func() { viper.Set("host", previous); viper.Set("api_key", "") })
	resetFlags(rootCmd)
	t.Cleanup(func() { resetFlags(rootCmd) })

	r, w, err := os.Pipe()
	require.NoError(t, err)
	stdout := os.Stdout
	os.Stdout = w
	var printed bytes.Buffer
	done := make(chan struct{})
	go func() { _, _ = io.Copy(&printed, r); close(done) }()
	rootCmd.SetArgs(args)
	err = rootCmd.Execute()
	os.Stdout = stdout
	rootCmd.SetArgs(nil)
	_ = w.Close()
	<-done
	return printed.String(), err
}

func answer(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func TestVerifyComparesWithWhatItFoundLastTime(t *testing.T) {
	head := filepath.Join(t.TempDir(), "head.json")
	var asked string
	found := map[string]any{"valid": true, "entries": 12, "head": "abc"}
	serve := func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.RawQuery
		answer(w, http.StatusOK, found)
	}
	out, err := runAgainst(t, serve, "verify", "--head-file", head)
	require.NoError(t, err)
	assert.Empty(t, asked, "there is nothing to compare with yet")
	assert.Contains(t, out, "The change log is intact.\nEntries: 12\nHead: abc")

	found = map[string]any{"valid": false, "entries": 5, "head": "def", "problem": "it no longer holds the entry noted"}
	_, err = runAgainst(t, serve, "verify", "--head-file", head)
	require.ErrorContains(t, err, "it no longer holds the entry noted")
	assert.Equal(t, "entries=12&head=abc", asked)
	kept, err := os.ReadFile(head)
	require.NoError(t, err)
	assert.JSONEq(t, `{"entries":12,"head":"abc"}`, string(kept), "a log that does not hold is nothing to compare with next time")

	require.NoError(t, os.WriteFile(head, []byte("{}"), 0o600))
	asked = "not asked"
	_, err = runAgainst(t, serve, "verify", "--head-file", head)
	require.ErrorContains(t, err, "nothing was compared")
	assert.Equal(t, "not asked", asked)
}

func TestVerifyReadsAnExportWithoutAServer(t *testing.T) {
	file := filepath.Join(t.TempDir(), "changes.jsonl")
	require.NoError(t, os.WriteFile(file, []byte(`{"entries":0}`+"\n"), 0o600))
	none := func(http.ResponseWriter, *http.Request) { t.Error("the server was asked") }
	_, err := runAgainst(t, none, "verify", "--file", file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err = runAgainst(t, none, "verify", "--file", file)
	require.ErrorContains(t, err, "cut short")
}
