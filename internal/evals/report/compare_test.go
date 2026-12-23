package report

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// The results here are made up, each from a model whose true pass rate on every case is known, so what the report should say of them is known too.

// launch is one launch of a model in which run r of case c passes as passes says.
func launch(model string, cases, runs int, passes func(c, r int) bool) Launch {
	l := Launch{Path: model, Meta: Meta{Suite: "chat", Model: model, Host: "example.org", Context: 32768, Finished: true, Files: map[string]string{"cases": "1", "checks": "1"}, Prompts: []string{"p1"}, Tools: []string{"t1"}}}
	for c := range cases {
		for r := range runs {
			res := Result{Case: fmt.Sprintf("c%02d", c), Group: fmt.Sprintf("g%d", c%4), Run: r + 1, Hit: true, Passed: passes(c, r), Seconds: 2, Input: 100, Output: 10}
			if !res.Passed {
				res.Problems = []string{"wrong_figure: wanted 1"}
			}
			l.Results = append(l.Results, res)
		}
	}
	return l
}

// first passes the first n(c) runs of a case and fails the rest.
func first(n func(c int) int) func(c, r int) bool { return func(c, r int) bool { return r < n(c) } }

// below is low for the first n cases and high for the rest.
func below(n, low, high int) func(c int) int {
	return func(c int) int {
		if c < n {
			return low
		}
		return high
	}
}

func always(int, int) bool { return true }

func compareOne(t *testing.T, a, b []Launch, aim ...string) (Comparison, ModelChange) {
	t.Helper()
	c, err := Compare(a, b, aim)
	require.NoError(t, err)
	require.Len(t, c.Models, 1)
	return c, c.Models[0]
}

func TestAModelThatIsWorseIsCalledWorse(t *testing.T) {
	// Twelve of sixty cases now fail three runs in five: 12 × 60% / 60 = 12 points
	c, m := compareOne(t, []Launch{launch("m", 60, 10, always)}, []Launch{launch("m", 60, 5, first(below(12, 2, 5)))})
	require.InDelta(t, -0.12, m.Difference, 1e-9)
	require.Less(t, m.Interval.High, 0.0)
	require.Equal(t, Worse, m.Verdict)
	require.Equal(t, StaysOut, c.Verdict)
	require.Len(t, m.Explain, 12)
	require.Contains(t, c.Text(), "Needs an explanation: chat/c00 always passed, now 2 of 5")
}

func TestAModelThatIsTheSameIsCalledTheSame(t *testing.T) {
	half := func(c, _ int) bool { return c%2 == 0 }
	c, m := compareOne(t, []Launch{launch("m", 60, 10, half)}, []Launch{launch("m", 60, 5, half)})
	require.Zero(t, m.Difference)
	require.Equal(t, Interval{}, m.Interval)
	require.Zero(t, m.Band)
	require.Equal(t, CannotTell, m.Verdict)
	require.Equal(t, Parked, c.Verdict)
	require.True(t, m.SamePrompt)
}

func TestAModelThatIsBetterGoesInUnlessAnotherIsWorse(t *testing.T) {
	before := launch("m", 60, 10, first(below(20, 2, 10)))
	after := launch("m", 60, 5, always)
	c, m := compareOne(t, []Launch{before}, []Launch{after})
	require.Equal(t, Better, m.Verdict)
	require.Equal(t, GoesIn, c.Verdict)

	c, err := Compare([]Launch{before, launch("n", 60, 10, always)}, []Launch{after, launch("n", 60, 5, first(below(20, 1, 5)))}, nil)
	require.NoError(t, err)
	require.Equal(t, StaysOut, c.Verdict)
}

// noisy is a model that passes each case with a chance of its own: 24 cases always, 12 never and the rest somewhere between, each less by shift.
func noisy(r *rand.Rand, runs int, shift float64) Launch {
	return launch("m", 60, runs, func(c, _ int) bool {
		p := 1.0
		switch {
		case c < 12:
			p = 0
		case c < 36:
			p = 0.2 + 0.7*float64(c-12)/24
		}
		return r.Float64() < p-shift
	})
}

// A model compared with itself is seldom called worse or better, and one that lost 15 points on every case it could pass nearly always is. Each half of the rule for worse is wrong about one time in forty by itself.
func TestAModelThatIsOnlyNoisyIsSeldomCalledWorse(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: made-up results
	const tries = 100
	worse, better, caught := 0, 0, 0
	for range tries {
		_, same := compareOne(t, []Launch{noisy(r, 10, 0)}, []Launch{noisy(r, 5, 0)})
		require.Empty(t, same.NoBand)
		require.Greater(t, same.Band, 0.0)
		switch same.Verdict {
		case Worse:
			worse++
		case Better:
			better++
		}
		if _, hurt := compareOne(t, []Launch{noisy(r, 10, 0)}, []Launch{noisy(r, 5, 0.15)}); hurt.Verdict == Worse {
			caught++
		}
	}
	t.Logf("of %d comparisons, with no change %d were called worse and %d better, and with a real fall %d were called worse", tries, worse, better, caught)
	require.LessOrEqual(t, worse, tries*6/100)
	require.LessOrEqual(t, better, tries*6/100)
	require.GreaterOrEqual(t, caught, tries*95/100)
}

func TestAFallInsideTheBandIsToppedUpOnce(t *testing.T) {
	// Every case passes half its runs before, so the band is wide. After, 11 cases pass 2 of 5 and 9 pass 3 of 5, which is one point less over all.
	before := launch("m", 20, 10, first(below(0, 0, 5)))
	after := launch("m", 20, 5, first(below(11, 2, 3)))
	c, m := compareOne(t, []Launch{before}, []Launch{after})
	require.InDelta(t, -0.01, m.Difference, 1e-9)
	require.Greater(t, m.Band, 0.01)
	require.Equal(t, TopUp, m.Verdict)
	require.Equal(t, TopUp, c.Verdict)
	require.Contains(t, c.Text(), "Run these up to 10 times on both sides, once: chat/c00")

	// The 11 that fell get five more runs, of which two pass again: there is no further look
	c, m = compareOne(t, []Launch{before}, []Launch{after, launch("m", 11, 5, first(below(0, 0, 2)))})
	require.InDelta(t, -0.01, m.Difference, 1e-9)
	require.Equal(t, 5, m.BandRuns)
	require.Equal(t, CannotTell, m.Verdict)
	require.Equal(t, Parked, c.Verdict)
}

func TestInsideTheMeasuredNoiseNothingIsBetterOrWorse(t *testing.T) {
	// The interval lies wholly on one side, and the measured noise is wider than the difference
	for _, c := range []struct {
		difference float64
		interval   Interval
		want       Verdict
	}{
		{0.03, Interval{0.01, 0.05}, CannotTell},
		{-0.03, Interval{-0.05, -0.01}, CannotTell},
		{0.05, Interval{0.03, 0.07}, Better},
		{0.05, Interval{-0.01, 0.11}, CannotTell},
		{-0.05, Interval{-0.11, 0.01}, Worse},
	} {
		require.Equal(t, c.want, ModelChange{Cases: 9, Band: 0.04, Difference: c.difference, Interval: c.interval}.judge())
	}
	require.Equal(t, TopUp, ModelChange{Cases: 9, Band: 0.04, Difference: -0.03, Interval: Interval{-0.05, -0.01}, Fell: []CaseChange{{RunsA: 10, RunsB: 5}}}.judge())
	require.False(t, ModelChange{Aimed: &Interval{0.01, 0.05}, AimedDifference: 0.03, AimedBand: 0.04}.improved())
}

func TestAFallWithoutAMeasuredBandHasNoVerdict(t *testing.T) {
	c, m := compareOne(t, []Launch{launch("m", 20, 5, first(below(0, 0, 3)))}, []Launch{launch("m", 20, 5, first(below(11, 2, 4)))})
	require.Contains(t, m.NoBand, "it needs 10 runs a case before the change, and 20 of 20 cases have fewer")
	require.Equal(t, Unclear, m.Verdict)
	require.Equal(t, NoCall, c.Verdict)
}

func TestNothingIsCalledAChangeWhenSomethingElseDiffers(t *testing.T) {
	a := launch("m", 20, 10, always)
	b := launch("m", 20, 5, first(below(0, 0, 0)))
	b.Meta.Files = map[string]string{"cases": "1", "checks": "2"}
	b.Meta.Context = 8192
	c, m := compareOne(t, []Launch{a}, []Launch{b})
	require.Equal(t, []string{"checks", "context size"}, m.Differs)
	require.Equal(t, NotComparable, m.Verdict)
	require.Equal(t, NoCall, c.Verdict)

	// Launches of one side on different prompts are not one side
	other := launch("m", 20, 5, always)
	other.Meta.Prompts = []string{"p9"}
	_, m = compareOne(t, []Launch{a}, []Launch{launch("m", 20, 5, always), other})
	require.Equal(t, []string{"prompt within the launches after the change"}, m.Differs)

	// A new prompt is the change itself
	_, m = compareOne(t, []Launch{a}, []Launch{other})
	require.Empty(t, m.Differs)
	require.False(t, m.SamePrompt)
}

func TestOnlyCasesOnBothSidesAreCompared(t *testing.T) {
	c, m := compareOne(t, []Launch{launch("m", 12, 10, always)}, []Launch{launch("m", 10, 5, always)})
	require.Equal(t, 10, m.Cases)
	require.Equal(t, []string{"chat/c10", "chat/c11"}, m.OneSide)
	require.Contains(t, c.Text(), "Left out, on one side only: chat/c10, chat/c11")
}

func TestANewHardFailureKeepsAChangeOut(t *testing.T) {
	a := launch("m", 20, 10, first(below(10, 0, 10)))
	b := launch("m", 20, 5, always)
	b.Results[0].Hard = []string{"invented_figure 12,340"}
	c, m := compareOne(t, []Launch{a}, []Launch{b})
	require.Equal(t, Better, m.Verdict)
	require.Equal(t, []string{"chat/c00, invented_figure ×1"}, m.NewHard)
	require.Equal(t, StaysOut, c.Verdict)

	// The same failure before the change is not new
	a.Results[0].Hard = []string{"turn 2: invented_figure 8,720"}
	c, _ = compareOne(t, []Launch{a}, []Launch{b})
	require.Equal(t, GoesIn, c.Verdict)
}

func TestAChangeGoesInOnTheCasesItWasAimedAt(t *testing.T) {
	// The fifteen cases of one group go from never to always; the rest stay as they are
	a := launch("m", 60, 10, func(c, _ int) bool { return c%4 != 1 })
	b := launch("m", 60, 5, always)
	c, m := compareOne(t, []Launch{a}, []Launch{b}, "g1")
	require.Equal(t, Interval{Low: 1, High: 1}, *m.Aimed)
	require.Equal(t, GoesIn, c.Verdict)

	// Aimed at others, it did nothing it was meant to
	c, m = compareOne(t, []Launch{a}, []Launch{b}, "c00", "chat/c02")
	require.Equal(t, Interval{}, *m.Aimed)
	require.Equal(t, Parked, c.Verdict)

	_, err := Compare([]Launch{a}, []Launch{b}, []string{"no-such-case"})
	require.ErrorContains(t, err, "no-such-case")
}

func TestAModelAskedOnlyBeforeLeavesNoVerdict(t *testing.T) {
	c, err := Compare([]Launch{launch("m", 5, 10, always), launch("n", 5, 10, always)}, []Launch{launch("m", 5, 5, always)}, nil)
	require.NoError(t, err)
	require.Equal(t, NoCall, c.Verdict)
	require.Contains(t, c.Text(), "asked only before the change: n")
}
