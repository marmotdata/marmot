package report

import (
	"math"
	"math/rand/v2"
	"slices"
)

// The rules a comparison goes by. They were fixed before the first results were seen and are not changed to suit any.
const (
	// draws is how often cases are drawn again for an interval, and runs split again for the noise band
	draws = 2000
	// workingRuns is the runs a case has when a change is measured
	workingRuns = 5
	// settledRuns is the runs a case has once it was topped up, after which there is no further look
	settledRuns = 10
)

// Interval is where a rate or a difference lies, 95% sure.
type Interval struct{ Low, High float64 }

// chance is a source of its own for each figure, always started the same, so the same results always print the same table.
func chance() *rand.Rand { return rand.New(rand.NewPCG(20261223, 7)) } //nolint:gosec // G404: resampling, not a secret

// mean is the average of what each case scored, so a case topped up to more runs than the others weighs no more than they do.
func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	return tidy(sum / float64(len(v)))
}

// tidy rounds off what adding up fractions leaves behind, so that no difference is exactly none.
func tidy(x float64) float64 { return math.Round(x*1e9) / 1e9 }

// quantile is the value a share q of the sorted values lies under, between the two nearest.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	at := q * float64(len(sorted)-1)
	low := int(math.Floor(at))
	if low == len(sorted)-1 {
		return sorted[low]
	}
	return tidy(sorted[low] + (at-float64(low))*(sorted[low+1]-sorted[low]))
}

// resample is the interval of the mean over cases, by drawing as many cases again, each with all its runs. Runs of one case are alike, so drawing runs instead would make the interval look narrower than it is.
func resample(perCase []float64) Interval {
	if len(perCase) == 0 {
		return Interval{}
	}
	r := chance()
	means := make([]float64, draws)
	for i := range means {
		sum := 0.0
		for range perCase {
			sum += perCase[r.IntN(len(perCase))]
		}
		means[i] = tidy(sum / float64(len(perCase)))
	}
	slices.Sort(means)
	return Interval{Low: quantile(means, 0.025), High: quantile(means, 0.975)}
}

// noiseBand is how far apart two measurements of the same thing come, with this many runs a case each: every case's runs are split at random into two halves, over and over, and 95 in 100 of the differences in pass rate are no larger. Every case must have twice as many runs.
func noiseBand(cases [][]bool, runs int) float64 {
	r := chance()
	shuffled := make([][]bool, len(cases))
	for i, c := range cases {
		shuffled[i] = slices.Clone(c)
	}
	apart := make([]float64, draws)
	for i := range apart {
		diff := 0
		for _, c := range shuffled {
			r.Shuffle(len(c), func(a, b int) { c[a], c[b] = c[b], c[a] })
			for j := range runs {
				if c[j] {
					diff++
				}
				if c[runs+j] {
					diff--
				}
			}
		}
		apart[i] = tidy(math.Abs(float64(diff)) / float64(runs*len(cases)))
	}
	slices.Sort(apart)
	return quantile(apart, 0.95)
}
