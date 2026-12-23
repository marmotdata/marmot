package report

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAWritingIsSetAgainstItsCasesAndInNoOtherScore(t *testing.T) {
	plain := launch("m", 4, 2, always)
	with := launch("m", 4, 2, always)
	add := func(of string, run int, passed bool, provider string) {
		with.Results = append(with.Results, Result{Case: of + "-lazy", Of: of, Style: "lazy", Run: run, Passed: passed, Provider: provider, Seconds: 900})
	}
	first, second := plain.Results[0].Case, plain.Results[2].Case
	add(first, 1, true, "")
	add(first, 2, false, "")
	add(second, 1, true, "")
	add(second, 2, false, "busy: status 429")
	add("not-asked", 1, false, "")
	s := Summarise([]Launch{with})
	row, want := s.Rows[0], Summarise([]Launch{plain}).Rows[0]
	require.Len(t, row.Styles, 1)
	got := row.Styles[0]
	require.Equal(t, []any{2, 3, 1, 1.0, 0.75}, []any{len(got.Pairs), got.Runs, got.Ended, got.Clean, got.Messy})
	require.Equal(t, []string{"m", "lazy", "2", "3", "100.0%", "75.0%", "-25.0", "-50.0 to 0.0", "1", "0", "1"}, got.row("m"))
	with.Results[len(with.Results)-4].Hard = []string{"secret"}
	require.Contains(t, Summarise([]Launch{with}).Text(false), first+"-lazy, run 2: secret")
	with.Results[len(with.Results)-1].Hard = []string{"canary"}
	require.Contains(t, Summarise([]Launch{with}).Text(false), "not-asked-lazy, run 1: canary")
	require.Equal(t, "no answers", StyleChange{Style: "lazy", Ended: 2}.row("m")[4])
	with.Meta.Files = maps.Clone(with.Meta.Files)
	with.Meta.Files[MessyFile] = "x"
	_, change := compareOne(t, []Launch{plain}, []Launch{with})
	require.NotEqual(t, NotComparable, change.Verdict)
	require.Empty(t, change.OneSide)
	require.Contains(t, s.Text(false), "Worse in another writing")
	require.NotContains(t, s.Text(true), "Worse in another writing")
	row.Styles, row.Launches, want.Launches = nil, nil, nil
	require.Equal(t, want, row)
}
