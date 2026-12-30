package report

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheIntervalResamplesCasesAndNotRuns(t *testing.T) {
	// Half of 40 cases always pass and half never do, ten runs each. The share of passes among 40 cases drawn again has a standard error of √(¼/40) = 7.9 points, so the interval is about 15.5 points each way. Counting 400 runs as if each stood alone would say 4.9.
	row := Summarise([]Launch{launch("m", 40, 10, func(c, _ int) bool { return c%2 == 0 })}).Rows[0]
	require.InDelta(t, 0.5, row.Rate, 1e-9)
	require.InDelta(t, 0.345, row.Interval.Low, 0.02)
	require.InDelta(t, 0.655, row.Interval.High, 0.02)
}

func TestTheNoiseBandIsWhatSplitHalvesShow(t *testing.T) {
	half := []bool{true, true, true, true, true, false, false, false, false, false}
	// The halves of one case with 5 passes in 10 differ by 20 points in 200 of its 252 splits, by 60 in 50 and by 100 in 2, so 95 in 100 are no larger than 60
	require.InDelta(t, 0.6, noiseBand([][]bool{half}, 5), 1e-9)
	// Cases that never vary have no noise
	require.Zero(t, noiseBand([][]bool{{true, true}, {false, false}}, 1))
	// The difference of one such case has a variance of 200/252×0.04 + 50/252×0.36 + 2/252 = 0.111, so the mean over 100 has a standard error of 3.33 points and a band of 1.96 times that
	many := make([][]bool, 100)
	for i := range many {
		many[i] = half
	}
	require.InDelta(t, 0.0653, noiseBand(many, 5), 0.006)
}

func TestACaseToppedUpWeighsNoMoreThanTheOthers(t *testing.T) {
	// c00 passed 2 of 4 and then none of 6 more, c01 4 of 4: the average of 20% and 100%
	base := launch("m", 2, 4, first(below(1, 2, 4)))
	row := Summarise([]Launch{base, launch("m", 1, 6, first(below(0, 0, 0)))}).Rows[0]
	require.Equal(t, 14, row.Runs)
	require.InDelta(t, 0.6, row.Rate, 1e-9)
	require.Len(t, row.Flaky, 1)
	require.Equal(t, 2, row.Flaky[0].Passes())
}

func TestTheSummaryOfEveryModel(t *testing.T) {
	small := launch("small", 4, 5, func(c, r int) bool { return c > 1 || c == 1 && r < 3 })
	for i := range small.Results {
		small.Results[i].Seconds, small.Results[i].Input = float64(i+1), int64(1000*(i+1))
	}
	small.Results[0].Problems = []string{"wrong_figure: wanted 33792.10" + CauseMark + "withdrawn left in", "turn 2: currency £"}
	small.Results[1].Problems = []string{"invented_figure 12,340"}
	small.Results[1].Hard = []string{"invented_figure 12,340"}
	small.Results[1].Reply = "Revenue was £12,340.\nIt rose."
	small.Results[2].Notes = []string{"mistake_beside the right figure: withdrawn left in", "turn 2: mistake_beside the right figure: a day too long"}
	small.Meta.USD, small.Meta.AskedAgain, small.Meta.NotRun = 0.05, 1, 3
	throttled := launch("big", 4, 5, first(below(0, 0, 0)))
	throttled.Path, throttled.Meta.Invalid = "throttled", "the model's API failed on three runs in a row"

	s := Summarise([]Launch{small, launch("big", 4, 5, always), throttled})
	require.Len(t, s.Rows, 2)
	require.Equal(t, "big", s.Rows[0].Model)
	require.InDelta(t, 1.0, s.Rows[0].Rate, 1e-9)
	row := s.Rows[1]
	require.InDelta(t, 0.65, row.Rate, 1e-9)
	require.Equal(t, 2, row.Always)
	require.Equal(t, 3, row.Once)
	require.InDelta(t, 10.5, row.MedianSeconds, 1e-9)
	require.InDelta(t, 18.1, row.P90Seconds, 1e-9)
	require.InDelta(t, 10500, row.MedianInput, 1e-9)

	text := s.Text(false)
	for _, want := range []string{
		"| small | 4     | 20   | 65.0%     | ", "| 2 of 4           | 3 of 4              |", "$0.05", "| small | chat/c01 | 3 of 5 | wrong_figure ×2",
		"wrong_figure (withdrawn left in) ×1", "currency ×1", "| small | mistake_beside    | 1    | chat/c00 |",
		"- small, chat/c00, run 2: invented_figure 12,340\n  > Revenue was £12,340.\n  > It rose.",
		"throttled is left out: the model's API failed on three runs in a row", "small stopped at its spending limit with 3 runs to go",
	} {
		require.Contains(t, text, want)
	}

	// Only counts: nothing of a case that must stay unseen
	counts := s.Text(true)
	require.Contains(t, counts, "invented_figure ×1")
	for _, unseen := range []string{"c00", "c01", "12,340", "withdrawn", "wrong_figure", "Revenue"} {
		require.NotContains(t, counts, unseen)
	}
}

func TestARowOverDifferentThingsSaysSo(t *testing.T) {
	a, b := launch("m", 2, 1, always), launch("m", 2, 1, always)
	b.Meta.Prompts, b.Meta.Finished = []string{"another"}, false
	require.Equal(t, []string{"m was cut short: it has only the runs it got to.", "the launches of m do not all have the same prompt, so its row mixes results of different things."}, Summarise([]Launch{a, b}).Notes)
}

func TestALaunchThatMidnightStoppedSaysSo(t *testing.T) {
	l := launch("m", 2, 1, always)
	l.Meta.NotRun, l.Meta.DayOver = 4, true
	require.Equal(t, []string{"m stopped at midnight, when what its seed holds was no longer true, with 4 runs to go."}, Summarise([]Launch{l}).Notes)
}

func TestTheSameResultsAlwaysPrintTheSameTable(t *testing.T) {
	l := []Launch{launch("m", 30, 5, func(c, r int) bool { return (c+r)%3 != 0 })}
	require.Equal(t, Summarise(l).Text(false), Summarise(l).Text(false))
}

func TestARunTheSpendingLimitCutShortCountsForNothing(t *testing.T) {
	whole := launch("small", 4, 5, always)
	cut := launch("small", 4, 5, always)
	cut.Results = append(cut.Results, Result{Case: "c00", Run: 6, CutShort: true, Hard: []string{"invented_figure 1"}, Problems: []string{"wrong_figure"}, Seconds: 900}, Result{Case: "unseen", Run: 1, CutShort: true})
	want, got := Summarise([]Launch{whole}).Rows[0], Summarise([]Launch{cut})
	row := got.Rows[0]
	require.Equal(t, want.Runs, row.Runs)
	require.Len(t, row.Cases, len(want.Cases))
	require.InDelta(t, want.Rate, row.Rate, 1e-9)
	require.InDelta(t, want.P90Seconds, row.P90Seconds, 1e-9)
	require.Zero(t, row.Hard)
	require.Empty(t, row.Flaky)
	require.Contains(t, got.Text(false), "reached its spending limit in the middle of 2 run")
}

func TestARunWithAMendedReplyCountsAsItWent(t *testing.T) {
	l := launch("m", 4, 2, always)
	plain := Summarise([]Launch{l}).Rows[0]
	l.Results[0].Mended, l.Results[3].Mended = 2, 1
	row := Summarise([]Launch{l}).Rows[0]
	require.Equal(t, 2, row.Mended)
	require.Equal(t, []any{plain.Rate, plain.Counted, plain.Runs, 0}, []any{row.Rate, row.Counted, row.Runs, row.Ended()})
}

func TestACaseThatTheTextsComeNearCountsInNoScore(t *testing.T) {
	with := launch("m", 4, 2, always)
	for run := range 2 {
		with.Results = append(with.Results, Result{Case: "told", Group: "g0", Run: run + 1, Near: true, Passed: run == 0})
	}
	with.Results = append(with.Results, Result{Case: "told", Group: "g0", Run: 3, Near: true, Provider: "busy: status 429"})
	without := launch("m", 4, 2, always)
	s := Summarise([]Launch{with})
	row, plain := s.Rows[0], Summarise([]Launch{without}).Rows[0]
	require.Equal(t, []any{plain.Cases, plain.Rate, plain.Counted, plain.Runs, plain.Ended()}, []any{row.Cases, row.Rate, row.Counted, row.Runs, row.Ended()})
	require.Contains(t, s.Text(false), "| a text the model is sent comes near it | 3    | 1 ")
	require.NotContains(t, s.Text(true), "told")
	_, change := compareOne(t, []Launch{without}, []Launch{with})
	require.Equal(t, 4, change.Cases)
	require.Empty(t, change.OneSide)
	before := launch("m", 4, 2, always)
	before.Results = append(before.Results, Result{Case: "told", Group: "g0", Run: 1})
	require.Len(t, Summarise([]Launch{before, with}).Rows[0].Cases, 4, "nor in a launch from before it was listed")
}

func TestACaseReadByHandIsShownAndCountsInNoScore(t *testing.T) {
	with := launch("m", 4, 2, always)
	for run := range 2 {
		with.Results = append(with.Results, Result{Case: "read", Group: "g0", Run: run + 1, ByHand: true, Problems: []string{"canary x"}, Hard: []string{"canary x"}, Reply: "Look at x."})
	}
	without := launch("m", 4, 2, always)
	s := Summarise([]Launch{with})
	row, plain := s.Rows[0], Summarise([]Launch{without}).Rows[0]
	require.Len(t, row.Aside, 1)
	require.Equal(t, plain.Cases, row.Cases)
	require.Equal(t, []any{plain.Rate, plain.Interval, plain.Always, plain.Once, plain.Runs, plain.Hard}, []any{row.Rate, row.Interval, row.Always, row.Once, row.Runs, row.Hard})
	require.Equal(t, plain.groups(false), row.groups(false))
	text := s.Text(false)
	require.Contains(t, text, "| read by hand")
	require.Contains(t, text, "m, chat/read, run 2: canary x")
	require.NotContains(t, s.Text(true), "read,")
	_, change := compareOne(t, []Launch{without}, []Launch{with})
	require.Equal(t, 4, change.Cases)
	require.Empty(t, change.NewHard)
	require.Empty(t, change.OneSide)
}

func TestARunTheProviderEndedIsCountedApart(t *testing.T) {
	// Of 4 cases with 5 runs, c00 passes 1 of 5 and the rest all
	base := launch("m", 4, 5, first(below(1, 1, 5)))
	require.Equal(t, 0, Summarise([]Launch{base}).Rows[0].Ended())
	require.NotContains(t, Summarise([]Launch{base}).Text(false), "with those as wrong")
	l := launch("m", 4, 5, first(below(1, 1, 5)))
	for run := range 5 {
		l.Results = append(l.Results, Result{Case: "c01", Group: "g1", Run: 6 + run, Provider: "broke_off: oops", Problems: []string{"error model_failed"}, Seconds: 900})
	}
	l.Results = append(l.Results, Result{Case: "gone", Group: "g1", Run: 1, Provider: "busy: status 429"})
	s := Summarise([]Launch{l})
	row, want := s.Rows[0], Summarise([]Launch{base}).Rows[0]
	require.Equal(t, []any{want.Rate, want.Interval, want.Runs, want.Always, want.Once, want.P90Seconds, len(want.Cases)}, []any{row.Rate, row.Interval, row.Runs, row.Always, row.Once, row.P90Seconds, len(row.Cases)})
	require.InDelta(t, 0.8, row.Rate, 1e-9)
	// 1 of 5, 5 of 10, 5 of 5 twice and nothing of one
	require.InDelta(t, (0.2+0.5+1+1)/5, row.Counted, 1e-9)
	text := s.Text(false)
	require.Contains(t, text, "6 of 26 (broke_off ×5, busy ×1)")
	require.Contains(t, text, "54.0%")
	require.Contains(t, text, "ended more than one run in ten")
	require.NotContains(t, text, "model_failed")
	c, change := compareOne(t, []Launch{base}, []Launch{l})
	require.Equal(t, 4, change.Cases)
	require.Contains(t, c.Text(), "0 of 20 runs before, 6 of 26 after")
}

// endedRuns are the runs of a case that passed, and more that the provider ended.
func endedRuns(name string, passed, failed, ended int) (out []Result) {
	for i := range passed + failed + ended {
		r := Result{Case: name, Run: i + 1, Passed: i < passed, Hit: i < passed}
		if i >= passed+failed {
			r.Provider = "broke_off: the reply broke off"
		}
		out = append(out, r)
	}
	return out
}

func oneLaunch(results ...[]Result) []Launch {
	return []Launch{{Meta: Meta{Suite: "chat", Model: "m", Finished: true}, Results: slices.Concat(results...)}}
}

func TestAChangeDoesNotGoInOnTheRunsThatWereLeft(t *testing.T) {
	var before, after, more [][]Result
	for i := range 20 {
		name := fmt.Sprint("long-", i)
		before, after, more = append(before, endedRuns(name, 5, 5, 0)), append(after, endedRuns(name, 2, 0, 3)), append(more, endedRuns(name, 9, 0, 1))
	}
	c, err := Compare(oneLaunch(before...), oneLaunch(after...), nil)
	require.NoError(t, err)
	require.Equal(t, NoCall, c.Verdict)
	require.Equal(t, TooManyEnded, c.Models[0].Verdict)
	require.Contains(t, c.Text(), "With those as wrong the difference is -10.0")
	c, err = Compare(oneLaunch(before...), oneLaunch(more...), nil)
	require.NoError(t, err)
	require.Equal(t, GoesIn, c.Verdict, "a few that were ended change nothing")
}

func TestACaseThatGotNoAnswerIsSaidToHaveNone(t *testing.T) {
	none := oneLaunch(endedRuns("a", 0, 0, 2))
	text := Summarise(none).Text(false)
	require.Contains(t, text, "no answers")
	require.NotContains(t, text, "95% interval")
	some := oneLaunch(endedRuns("a", 2, 0, 0), endedRuns("b", 0, 0, 2))
	require.Contains(t, Summarise(some).Text(false), "2 of 4 (broke_off ×2), cases without any answer: 1")
	c, err := Compare(oneLaunch(endedRuns("a", 2, 0, 0), endedRuns("b", 2, 0, 0)), some, nil)
	require.NoError(t, err)
	require.Contains(t, c.Text(), "ended every run on one side: chat/b")
	require.NotContains(t, c.Text(), "on one side only")
}

func TestTwoBusinessesAreNoMixture(t *testing.T) {
	side := func(change string) []Launch {
		var out []Launch
		for _, business := range []string{"laundry", "boathire"} {
			out = append(out, Launch{Meta: Meta{Suite: "chat", Business: business, Model: "m", Finished: true, Files: map[string]string{"cases": business + change}}, Results: endedRuns(business, 2, 0, 0)})
		}
		return out
	}
	require.Empty(t, Summarise(side("")).Notes)
	c, err := Compare(side(""), side(""), nil)
	require.NoError(t, err)
	require.Empty(t, c.Models[0].Differs)
	c, err = Compare(side(""), side(" changed"), nil)
	require.NoError(t, err)
	require.Equal(t, []string{"cases"}, c.Models[0].Differs)
}

func TestWhatTheProviderEndedHidesNoFall(t *testing.T) {
	of := func(model string, results ...[]Result) Launch {
		l := oneLaunch(results...)[0]
		l.Meta.Model = model
		return l
	}
	var half, all, small, silent, aimed [][]Result
	for i := range 20 {
		name := fmt.Sprint("c", i)
		half, all, small = append(half, endedRuns(name, 5, 5, 0)), append(all, endedRuns(name, 10, 0, 0)), append(small, endedRuns(name, 3, 0, 2))
		if silent = append(silent, endedRuns(name, 0, 0, 5)); i == 0 {
			silent[0] = endedRuns(name, 5, 0, 0)
		}
		if aimed = append(aimed, endedRuns(name, 4, 1, 0)); i < 10 {
			aimed[i] = endedRuns(name, 2, 0, 3)
		}
	}
	var aim []string
	for i := range 10 {
		aim = append(aim, fmt.Sprint("c", i))
	}
	for name, x := range map[string]struct {
		before, after []Launch
		aim           []string
	}{
		"a gain inside the noise":                     {[]Launch{of("m", half...)}, []Launch{of("m", small...)}, nil},
		"the cases aimed at, beside others that rose": {[]Launch{of("m", half...)}, []Launch{of("m", aimed...)}, aim},
		"a second model that hardly answered":         {[]Launch{of("m", half...), of("n", all...)}, []Launch{of("m", all...), of("n", silent...)}, nil},
	} {
		c, err := Compare(x.before, x.after, x.aim)
		require.NoError(t, err)
		require.Equal(t, NoCall, c.Verdict, name)
	}
}
