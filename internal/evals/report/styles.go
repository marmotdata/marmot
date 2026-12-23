package report

import (
	"fmt"
	"maps"
	"slices"
)

// MessyFile lists the cases of a business in other words, and is named by a launch that asked them.
const MessyFile = "messy.yaml"

// StyleChange is what one way of writing does to the cases that were asked both ways.
type StyleChange struct {
	Style string
	Pairs []StylePair
	// Alone are cases that got no answer in one of the two writings
	Alone []*CaseRuns
	// Clean and Messy are the average of the cases' pass rates written well and this way, and Interval is where the difference lies
	Clean, Messy float64
	Interval     Interval
	Runs, Ended  int
}

// StylePair is one case, written well and in another way.
type StylePair struct{ Clean, Messy *CaseRuns }

func (p StylePair) change() float64 { return p.Messy.Rate() - p.Clean.Rate() }

// writings are the runs of each writing, by the case that they ask.
type writings map[string]map[string]*CaseRuns

func (w writings) add(suite string, r Result) {
	if w[r.Style] == nil {
		w[r.Style] = map[string]*CaseRuns{}
	}
	key := suite + "/" + r.Of
	c := w[r.Style][key]
	if c == nil {
		c = &CaseRuns{Suite: suite, Case: r.Of, Group: r.Group}
		w[r.Style][key] = c
	}
	if r.Provider != "" {
		c.Ended++
		return
	}
	c.Runs = append(c.Runs, r)
}

// against sets every writing against the same cases written well. A case that got no answer in one of the two is left out.
func (w writings) against(clean map[string]*CaseRuns) (out []StyleChange) {
	for _, style := range slices.Sorted(maps.Keys(w)) {
		s := StyleChange{Style: style}
		var before, after, change []float64
		for _, key := range slices.Sorted(maps.Keys(w[style])) {
			p := StylePair{clean[key], w[style][key]}
			s.Ended += p.Messy.Ended
			if p.Clean == nil || len(p.Messy.Runs) == 0 {
				s.Alone = append(s.Alone, p.Messy)
				continue
			}
			s.Pairs, s.Runs = append(s.Pairs, p), s.Runs+len(p.Messy.Runs)
			before, after, change = append(before, p.Clean.Rate()), append(after, p.Messy.Rate()), append(change, p.change())
		}
		s.Clean, s.Messy, s.Interval = mean(before), mean(after), resample(change)
		out = append(out, s)
	}
	return out
}

func (s StyleChange) row(model string) []string {
	worse, better := 0, 0
	for _, p := range s.Pairs {
		if d := tidy(p.change()); d < 0 {
			worse++
		} else if d > 0 {
			better++
		}
	}
	if len(s.Pairs) == 0 {
		return []string{model, s.Style, "0", "0", "no answers", "", "", "", "", "", fmt.Sprint(s.Ended)}
	}
	return []string{model, s.Style, fmt.Sprint(len(s.Pairs)), fmt.Sprint(s.Runs), percent(s.Clean), percent(s.Messy), points(s.Messy - s.Clean), points(s.Interval.Low) + " to " + points(s.Interval.High), fmt.Sprint(worse), fmt.Sprint(better), fmt.Sprint(s.Ended)}
}

// worse lists the cases that passed less often in this writing.
func (s StyleChange) worse(model string) (out [][]string) {
	for _, p := range s.Pairs {
		if tidy(p.change()) < 0 {
			out = append(out, []string{model, s.Style, p.Clean.Name(), fmt.Sprintf("%d of %d", p.Clean.Passes(), len(p.Clean.Runs)), fmt.Sprintf("%d of %d", p.Messy.Passes(), len(p.Messy.Runs)), p.Messy.common()})
		}
	}
	return out
}

// messy are the runs of every writing, each named by the case and the writing.
func (r Row) messy() (out []*CaseRuns) {
	for _, s := range r.Styles {
		all := slices.Clone(s.Alone)
		for _, p := range s.Pairs {
			all = append(all, p.Messy)
		}
		for _, one := range all {
			c := *one
			c.Case += "-" + s.Style
			out = append(out, &c)
		}
	}
	return out
}
