package actions

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAReceiptThatWasSwappedShows(t *testing.T) {
	h := newHarness(t)
	ran := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", ran.ID)
	require.NoError(t, err)
	waits := h.propose(h.request("bob", "label"))
	h.logVerifies()

	for name, sql := range map[string]string{
		"changed":         `UPDATE task_action_proposals SET execute_receipt = jsonb_set(execute_receipt, '{error}', '"other"') WHERE id = $1`,
		"removed":         `UPDATE task_action_proposals SET execute_receipt = NULL WHERE id = $1`,
		"plan's, changed": `UPDATE task_action_proposals SET plan_receipt = jsonb_set(plan_receipt, '{error}', '"other"') WHERE id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := h.pool.Begin(t.Context())
			require.NoError(t, err)
			defer tx.Rollback(t.Context()) //nolint:errcheck // undone for the next case
			_, err = tx.Exec(t.Context(), sql, ran.ID)
			require.NoError(t, err)
			v, err := verifyLog(t.Context(), tx, LogHead{})
			require.NoError(t, err)
			assert.False(t, v.Valid)
			assert.Contains(t, v.Problem, ran.ID)
			assert.Nil(t, v.BrokenAt, "the entries themselves hold")
		})
	}

	// Planned again, it has another receipt
	_, err = h.Replan(t.Context(), h.person("alice"), waits.ID)
	require.NoError(t, err)
	h.logVerifies()

	// An entry written before receipts were logged gives nothing to compare
	require.NoError(t, h.logEvent(t.Context(), Entry{ProposalID: ran.ID, Kind: EventSucceeded, Actor: byMarmot}))
	h.exec(`UPDATE task_action_proposals SET execute_receipt = NULL WHERE id = $1`, ran.ID)
	h.logVerifies()
}

func TestAnExportIsCheckedAnywhere(t *testing.T) {
	h := newHarness(t)
	for i := range exportBatch + 3 {
		require.NoError(t, h.logEvent(t.Context(), Entry{Kind: EventRead, Actor: "user:alice", Detail: map[string]any{"n": i, "said": "<a & b>\u2028"}}))
	}
	var out bytes.Buffer
	require.ErrorIs(t, h.ExportLog(t.Context(), h.principal("alice"), &out), ErrNotAllowed)
	require.Empty(t, out.String())
	require.NoError(t, h.ExportLog(t.Context(), h.principal("admin"), &out))
	want, err := h.VerifyLog(t.Context(), LogHead{})
	require.NoError(t, err)
	got, err := VerifyExport(strings.NewReader(out.String()), LogHead{})
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.EqualValues(t, exportBatch+3, got.Entries)

	lines := strings.SplitAfter(strings.TrimSuffix(out.String(), "\n"), "\n")
	without := func(i int) string { return strings.Join(append(append([]string{}, lines[:i]...), lines[i+1:]...), "") }
	for name, text := range map[string]string{
		"cut short":            strings.Join(lines[:10], ""),
		"cut in a line":        out.String()[:len(out.String())/2],
		"empty":                "",
		"an entry left out":    without(4),
		"the last entry gone":  without(len(lines) - 2),
		"an entry changed":     strings.Replace(out.String(), `\"n\":7,`, `\"n\":8,`, 1),
		"more after its end":   out.String() + lines[0],
		"entries out of order": lines[1] + lines[0] + strings.Join(lines[2:], ""),
	} {
		v, err := VerifyExport(strings.NewReader(text), LogHead{})
		require.NoError(t, err, name)
		assert.False(t, v.Valid, name)
		assert.NotEmpty(t, v.Problem, name)
	}
	v, err := VerifyExport(strings.NewReader(out.String()), LogHead{Entries: 9, Head: "00"})
	require.NoError(t, err)
	assert.False(t, v.Valid, "it is not the log that was noted")
	_, err = VerifyExport(strings.NewReader("<html>"), LogHead{})
	require.Error(t, err)
}

func TestTheLogIsReadInPages(t *testing.T) {
	h := newHarness(t)
	start := h.clock
	for _, kind := range []string{EventRead, EventReadRefused, EventRead, EventRead} {
		require.NoError(t, h.logEvent(t.Context(), Entry{Kind: kind, Actor: "user:alice"}))
		h.clock = h.clock.Add(time.Minute)
	}
	seqs := func(f LogFilter) []int64 {
		es, err := h.Log(t.Context(), h.principal("admin"), f)
		require.NoError(t, err)
		out := []int64{}
		for _, e := range es {
			out = append(out, e.Seq)
		}
		return out
	}
	assert.Equal(t, []int64{4, 3}, seqs(LogFilter{Limit: 2}))
	assert.Equal(t, []int64{2, 1}, seqs(LogFilter{Limit: 2, Before: 3}))
	assert.Equal(t, []int64{4, 3, 1}, seqs(LogFilter{Kind: EventRead, Actor: "user:alice"}))
	assert.Equal(t, []int64{3, 2}, seqs(LogFilter{Since: start.Add(time.Minute), Until: start.Add(3 * time.Minute)}))
	assert.Empty(t, seqs(LogFilter{Actor: "user:bob"}))
	assert.Empty(t, seqs(LogFilter{TaskID: "not an id"}))
	_, err := h.Log(t.Context(), h.principal("alice"), LogFilter{})
	require.ErrorIs(t, err, ErrNotAllowed)
}
