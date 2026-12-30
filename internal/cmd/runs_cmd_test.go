package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	marmot "github.com/marmotdata/marmot/sdk/go"
)

func decodeRun(t *testing.T, body string) *marmot.Run {
	t.Helper()
	var r marmot.Run
	require.NoError(t, json.Unmarshal([]byte(body), &r))
	return &r
}

func TestRunSummaryRows_ShowTheEdgesADestroyRunDeleted(t *testing.T) {
	rows := runSummaryRows(decodeRun(t, `{"summary":{"assets_deleted":2,"lineage_deleted":3}}`))

	assert.Equal(t, [][2]string{
		{"Assets Created", "0"},
		{"Assets Updated", "0"},
		{"Assets Deleted", "2"},
		{"Lineage Deleted", "3"},
		{"Errors", "0"},
	}, rows)
}

func TestRunSummaryRows_LeaveOutDeletedEdgesWhenThereAreNone(t *testing.T) {
	rows := runSummaryRows(decodeRun(t, `{"summary":{"assets_created":4,"lineage_created":1}}`))

	for _, row := range rows {
		assert.NotEqual(t, "Lineage Deleted", row[0])
	}
	assert.Contains(t, rows, [2]string{"Assets Created", "4"})
}

func TestRunSummaryRows_ShowWhatTheRunCouldNotRead(t *testing.T) {
	rows := runSummaryRows(decodeRun(t, `{"summary":{"warnings":["The node pve2 is off."]}}`))
	assert.Contains(t, rows, [2]string{"Warning", "The node pve2 is off."})
}

func TestRunSummaryRows_AreEmptyWithoutASummary(t *testing.T) {
	assert.Empty(t, runSummaryRows(decodeRun(t, `{}`)))
}

func TestRemoveMissingAsksWithTheTypesAndRemovesOnce(t *testing.T) {
	var asked []string
	missing := `{"types":[{"type":"Table","count":2},{"type":"View","count":12}],"count":14,"removed":12,"still_described":2}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"assets_deleted":14,"missing":`+missing+`}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"r1","pipeline_name":"warehouse","summary":{"missing":`+missing+`}}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	host, key := globalHost, globalAPIKey
	globalHost, globalAPIKey = srv.URL, "k"
	defer func() { globalHost, globalAPIKey = host, key }()

	_, _, err := runChanges(t, runsRemoveMissingCmd, "r1")
	require.ErrorContains(t, err, "pass --yes", "no terminal to ask on")
	assert.Equal(t, []string{"GET /api/v1/runs/r1"}, asked)

	_, _, err = runChanges(t, runsRemoveMissingCmd, "r1", "--yes")
	require.NoError(t, err)
	assert.Equal(t, []string{"GET /api/v1/runs/r1", "GET /api/v1/runs/r1", "POST /api/v1/runs/r1/remove-missing"}, asked)

	run := decodeRun(t, `{"summary":{"missing":`+missing+`}}`)
	assert.Equal(t, "Table (2), View (12)", missingTypes(run.Summary.Missing))
	missing = strings.Replace(missing, `"count":14`, `"count":14,"removed_by":"ana","removed_at":"2026-12-30T04:00:00Z"`, 1)
	assert.Contains(t, runSummaryRows(decodeRun(t, `{"summary":{"missing":`+missing+`}}`)), [2]string{"Removed by ana", "Assets removed: 12. Another pipeline or a person still describes 2 of them, so they stay."})
}

func TestRemoveMissingWaitsUntilALongRemovalIsDone(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"assets_deleted":300,"missing":{"types":[],"count":2000,"removed":300,"removing":true}}`)
			return
		}
		asked++
		state := `"removed":900,"removing":true`
		if asked == 1 {
			state = `"removed":0`
		} else if asked > 3 {
			state = `"removed":2000,"removed_by":"ana","removed_at":"2026-12-30T04:00:00Z"`
		}
		_, _ = io.WriteString(w, `{"id":"r1","summary":{"missing":{"types":[],"count":2000,`+state+`}}}`)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	host, key, poll := globalHost, globalAPIKey, removalPoll
	globalHost, globalAPIKey, removalPoll = srv.URL, "k", time.Millisecond
	defer func() { globalHost, globalAPIKey, removalPoll = host, key, poll }()
	_, _, err := runChanges(t, runsRemoveMissingCmd, "r1", "--yes")
	require.NoError(t, err)
	assert.Equal(t, 4, asked)
}
