package cmd

import (
	"encoding/json"
	"testing"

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
