package report

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// Verdict is what a comparison comes to, on one model or on all.
type Verdict string

const (
	// Better and Worse are differences beyond the measured noise. A smaller one is never called anything but CannotTell.
	Better     Verdict = "better"
	Worse      Verdict = "worse"
	CannotTell Verdict = "cannot tell"
	// TopUp is a fall inside the noise band: the cases that fell are run up to ten times on both sides, once, and compared again
	TopUp Verdict = "cannot tell yet, top up and compare again"
	// NotComparable is a difference that is not that of the change alone
	NotComparable Verdict = "not comparable"
	// TooManyEnded is a difference that is inside the noise when the runs that the provider ended count as wrong, or a fall that shows only then
	TooManyEnded Verdict = "cannot tell, the provider ended too many runs"
	// Unclear is a fall that may be noise, where the noise was not measured
	Unclear Verdict = "cannot tell, the noise band is not measured"

	// GoesIn, StaysOut, Parked and NoCall are for the change itself, over every model
	GoesIn   Verdict = "goes in"
	StaysOut Verdict = "does not go in"
	Parked   Verdict = "parked, cannot tell it from noise"
	NoCall   Verdict = "no verdict yet"
)

// CaseChange is how one case went before and after.
type CaseChange struct {
	Name           string
	PassesA, RunsA int
	PassesB, RunsB int
	// Problem is what most of the failed runs after the change had
	Problem    string
	Difference float64
}

func (c CaseChange) counts() string {
	return fmt.Sprintf("%d of %d to %d of %d", c.PassesA, c.RunsA, c.PassesB, c.RunsB)
}

// settled is a case that had its one top-up on both sides.
func (c CaseChange) settled() bool { return c.RunsA >= settledRuns && c.RunsB >= settledRuns }

// ModelChange is a change as one model shows it, over the cases both sides have.
type ModelChange struct {
	Model        string
	Cases        int
	RateA, RateB float64
	Difference   float64
	Interval     Interval
	// Band is the noise band for BandRuns runs a case against as many, unless NoBand says why it is not measured
	Band     float64
	BandRuns int
	NoBand   string
	// Differs names what is not the same on both sides besides the prompt and the tools
	Differs []string
	// OneSide are the cases left out because the other side does not have them
	OneSide    []string
	Fell, Rose []CaseChange
	// Explain are cases that always passed and then lost two runs or more: each needs an explanation before the change goes in
	Explain []CaseChange
	// NewHard are kinds of hard failure a case did not have before
	NewHard []string
	// Aimed is where the difference on the cases the change was aimed at lies, when any are named
	Aimed           *Interval
	AimedDifference float64
	// AimedBand is the noise band of those cases alone, 0 when it is not measured
	AimedBand float64
	// EndedA and EndedB are the runs that the provider ended, of all: they are in no rate, so a change that brings more of them shows only here
	EndedA, EndedB, AllA, AllB int
	// SamePrompt and OtherDay are worth knowing and decide nothing
	SamePrompt, OtherDay bool
	Verdict              Verdict
	// Counted is the difference with those runs as wrong, over the cases that either side answered and both asked
	Counted float64
	// countedAimed is that over the cases aimed at, and countedIn where Counted lies
	countedAimed float64
	countedIn    Interval
	// Silent are cases that both sides asked and one got no answer to in any run
	Silent []string
}

// improved reports whether the change did what it was for on this model.
func (m ModelChange) improved() bool {
	if m.Aimed != nil {
		return m.Aimed.Low > 0 && m.AimedDifference > m.AimedBand
	}
	return m.Verdict == Better
}

// hidden reports whether the verdict rests on which runs the provider left: a gain or a fall that is inside the noise with the ended runs as wrong, or a fall beyond it that shows only then.
func (m ModelChange) hidden() bool {
	gain, band := m.Counted, m.Band
	if m.Aimed != nil {
		gain, band = m.countedAimed, m.AimedBand
	}
	switch {
	case m.Verdict == Worse:
		return -m.Counted <= m.Band
	case m.improved():
		return gain <= band
	}
	return m.countedIn.High < 0 && -m.Counted > m.Band
}

// Comparison is a change over every model that both sides asked.
type Comparison struct {
	Models  []ModelChange
	Verdict Verdict
	// OnlyA and OnlyB are models that one side did not ask
	OnlyA, OnlyB []string
	LeftOut      []Launch
}

// Compare sets the launches after a change against those before it. aim names the cases the change is meant to help, by name, with or without their suite, or by group.
func Compare(before, after []Launch, aim []string) (Comparison, error) {
	a, b := Summarise(before), Summarise(after)
	out := Comparison{LeftOut: append(slices.Clone(a.LeftOut), b.LeftOut...)}
	rows := map[string]Row{}
	for _, r := range b.Rows {
		rows[r.Model] = r
	}
	met := map[string]bool{}
	for _, ra := range a.Rows {
		rb, ok := rows[ra.Model]
		if !ok {
			out.OnlyA = append(out.OnlyA, ra.Model)
			continue
		}
		delete(rows, ra.Model)
		out.Models = append(out.Models, compareModel(ra, rb, aim, met))
	}
	out.OnlyB = slices.Sorted(maps.Keys(rows))
	for _, name := range aim {
		if !met[name] {
			return out, fmt.Errorf("no case on both sides is named %s or is in a group of that name", name)
		}
	}
	out.Verdict = out.overall()
	return out, nil
}

// overall is the rule for the change: it stays out when it hurts any model, whatever it does for another.
func (c Comparison) overall() Verdict {
	has := func(v ...Verdict) bool {
		return slices.ContainsFunc(c.Models, func(m ModelChange) bool { return slices.Contains(v, m.Verdict) })
	}
	newHard := slices.ContainsFunc(c.Models, func(m ModelChange) bool { return m.Verdict != NotComparable && len(m.NewHard) > 0 })
	switch {
	case has(Worse) || newHard:
		return StaysOut
	case len(c.Models) == 0 || len(c.OnlyA) > 0 || has(NotComparable, Unclear, TooManyEnded):
		return NoCall
	case has(TopUp):
		return TopUp
	case slices.ContainsFunc(c.Models, ModelChange.improved):
		return GoesIn
	}
	return Parked
}

func compareModel(a, b Row, aim []string, met map[string]bool) ModelChange {
	m := ModelChange{Model: a.Model, Differs: differs(a.Launches, b.Launches)}
	m.SamePrompt = slices.Equal(hashes(a.Launches), hashes(b.Launches))
	m.EndedA, m.EndedB, m.AllA, m.AllB = a.Ended(), b.Ended(), a.Ended()+a.Runs, b.Ended()+b.Runs
	m.OtherDay = !slices.Equal(days(a.Launches), days(b.Launches))
	after := map[string]*CaseRuns{}
	for _, c := range b.Cases {
		after[c.Name()] = c
	}
	var ratesA, ratesB, changes, aimed, counted, countedAim []float64
	var both, aimedAt []*CaseRuns
	fewest := math.MaxInt
	for _, ca := range a.Cases {
		cb := after[ca.Name()]
		if cb == nil {
			if slices.Contains(b.Silent, ca.Name()) {
				m.Silent, counted = append(m.Silent, ca.Name()), append(counted, -ca.counted())
			} else {
				m.OneSide = append(m.OneSide, ca.Name())
			}
			continue
		}
		delete(after, ca.Name())
		both, counted = append(both, ca), append(counted, cb.counted()-ca.counted())
		fewest = min(fewest, len(cb.Runs))
		c := CaseChange{Name: ca.Name(), PassesA: ca.Passes(), RunsA: len(ca.Runs), PassesB: cb.Passes(), RunsB: len(cb.Runs), Problem: cb.common(), Difference: tidy(cb.Rate() - ca.Rate())}
		ratesA, ratesB, changes = append(ratesA, ca.Rate()), append(ratesB, cb.Rate()), append(changes, c.Difference)
		isAimed := false
		for _, name := range aim {
			if name == ca.Case || name == ca.Name() || name == ca.Group {
				isAimed, met[name] = true, true
			}
		}
		if isAimed {
			aimed, aimedAt, countedAim = append(aimed, c.Difference), append(aimedAt, ca), append(countedAim, cb.counted()-ca.counted())
		}
		switch {
		case c.Difference < 0:
			m.Fell = append(m.Fell, c)
		case c.Difference > 0:
			m.Rose = append(m.Rose, c)
		}
		if c.PassesA == c.RunsA && c.RunsB-c.PassesB >= 2 {
			m.Explain = append(m.Explain, c)
		}
		m.NewHard = append(m.NewHard, newHard(ca, cb)...)
	}
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if slices.Contains(a.Silent, name) {
			m.Silent, counted = append(m.Silent, name), append(counted, after[name].counted())
		} else {
			m.OneSide = append(m.OneSide, name)
		}
	}
	m.Counted, m.countedAimed, m.countedIn = tidy(mean(counted)), tidy(mean(countedAim)), resample(counted)
	largest := func(x, y CaseChange) int {
		return cmp.Or(cmp.Compare(math.Abs(y.Difference), math.Abs(x.Difference)), strings.Compare(x.Name, y.Name))
	}
	slices.SortFunc(m.Fell, largest)
	slices.SortFunc(m.Rose, largest)

	m.Cases, m.RateA, m.RateB = len(both), mean(ratesA), mean(ratesB)
	m.Difference, m.Interval = mean(changes), resample(changes)
	if len(aimed) > 0 {
		in := resample(aimed)
		m.Aimed, m.AimedDifference = &in, mean(aimed)
	}
	m.BandRuns = min(fewest, workingRuns)
	m.Band, m.NoBand = measureBand(both, m.BandRuns)
	m.AimedBand, _ = measureBand(aimedAt, m.BandRuns)
	m.Verdict = m.judge()
	if m.EndedA+m.EndedB > 0 && m.hidden() {
		m.Verdict = TooManyEnded
	}
	return m
}

// measureBand is the noise band of the cases before the change, or why they do not have the runs to measure it.
func measureBand(cases []*CaseRuns, runs int) (float64, string) {
	if len(cases) == 0 {
		return 0, "no case is on both sides"
	}
	passes := make([][]bool, len(cases))
	short := 0
	for i, c := range cases {
		if len(c.Runs) < 2*runs {
			short++
		}
		for _, r := range c.Runs {
			passes[i] = append(passes[i], r.Passed)
		}
	}
	if short > 0 {
		return 0, fmt.Sprintf("it needs %d runs a case before the change, and %d of %d cases have fewer", 2*runs, short, len(cases))
	}
	return noiseBand(passes, runs), ""
}

// judge is the rule for one model. Inside the measured noise band nothing is called better or worse, whatever the interval says.
func (m ModelChange) judge() Verdict {
	measured := m.NoBand == ""
	inside := measured && math.Abs(m.Difference) <= m.Band
	switch {
	case m.Cases == 0 || len(m.Differs) > 0:
		return NotComparable
	case !inside && (m.Interval.High < 0 || measured && m.Difference < 0):
		return Worse
	case !inside && m.Interval.Low > 0:
		return Better
	case m.Difference < 0 && !measured:
		return Unclear
	case m.Difference < 0 && slices.ContainsFunc(m.Fell, func(c CaseChange) bool { return !c.settled() }):
		return TopUp
	}
	return CannotTell
}

// newHard are the kinds of hard failure a case has after the change and did not have before.
func newHard(a, b *CaseRuns) []string {
	kinds := func(c *CaseRuns) map[string]int {
		out := map[string]int{}
		for _, r := range c.Runs {
			for _, h := range r.Hard {
				out[firstWord(h)]++
			}
		}
		return out
	}
	before, after := kinds(a), kinds(b)
	var out []string
	for _, kind := range slices.Sorted(maps.Keys(after)) {
		if before[kind] == 0 {
			out = append(out, fmt.Sprintf("%s, %s ×%d", b.Name(), kind, after[kind]))
		}
	}
	return out
}

// differs names what is not the same before and after besides the prompt and the tools, and what is not the same within one side. Only suites and businesses that both sides ran are looked at.
func differs(a, b []Launch) []string {
	var out []string
	for _, what := range mixed(a) {
		out = append(out, what+" within the launches before the change")
	}
	for _, what := range mixed(b) {
		out = append(out, what+" within the launches after the change")
	}
	values := func(launches []Launch) map[string]map[string]string {
		suites := map[string]map[string]string{}
		for _, l := range launches {
			suites[l.Meta.asked()] = fingerprint(l.Meta)
		}
		return suites
	}
	found := map[string]bool{}
	before, after := values(a), values(b)
	for suite, va := range before {
		vb, ok := after[suite]
		if !ok {
			continue
		}
		names := maps.Clone(va)
		maps.Copy(names, vb)
		for name := range names {
			if va[name] != vb[name] {
				found[name] = true
			}
		}
	}
	return append(out, slices.Sorted(maps.Keys(found))...)
}

func hashes(launches []Launch) []string {
	return distinct(launches, func(m Meta) []string { return append(slices.Clone(m.Prompts), m.Tools...) })
}

func days(launches []Launch) []string {
	return distinct(launches, func(m Meta) []string { return []string{m.SeedDay} })
}

func distinct(launches []Launch, of func(Meta) []string) []string {
	set := map[string]bool{}
	for _, l := range launches {
		for _, v := range of(l.Meta) {
			set[v] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// Text is the comparison as Markdown that also reads well in a terminal.
func (c Comparison) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Verdict: %s\n\n", c.Verdict)
	rows := [][]string{{"model", "cases", "before", "after", "difference", "95% interval", "noise band", "on the cases aimed at", "verdict"}}
	for _, m := range c.Models {
		band := "not measured"
		if m.NoBand == "" {
			band = fmt.Sprintf("%.1f at %d runs", 100*m.Band, m.BandRuns)
		}
		aimed := ""
		if m.Aimed != nil {
			aimed = fmt.Sprintf("%s (%s to %s)", points(m.AimedDifference), points(m.Aimed.Low), points(m.Aimed.High))
		}
		rows = append(rows, []string{m.Model, fmt.Sprint(m.Cases), percent(m.RateA), percent(m.RateB), points(m.Difference), points(m.Interval.Low) + " to " + points(m.Interval.High), band, aimed, string(m.Verdict)})
	}
	if len(rows) > 1 {
		b.WriteString(table(rows))
	}
	for _, m := range c.Models {
		if lines := m.lines(); len(lines) > 0 {
			fmt.Fprintf(&b, "\n%s\n\n- %s\n", m.Model, strings.Join(lines, "\n- "))
		}
	}
	for _, l := range c.LeftOut {
		fmt.Fprintf(&b, "\nNote: %s is left out: %s.\n", l.Path, l.Meta.Invalid)
	}
	if len(c.OnlyA) > 0 {
		fmt.Fprintf(&b, "\nNote: asked only before the change: %s.\n", strings.Join(c.OnlyA, ", "))
	}
	if len(c.OnlyB) > 0 {
		fmt.Fprintf(&b, "\nNote: asked only after the change: %s.\n", strings.Join(c.OnlyB, ", "))
	}
	return b.String()
}

// lines are what a person has to read of one model beside its row.
func (m ModelChange) lines() []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if len(m.Differs) > 0 {
		add("The difference is not that of the change alone. Not the same: %s.", strings.Join(m.Differs, ", "))
	}
	if m.NoBand != "" {
		add("The noise band is not measured: %s.", m.NoBand)
	}
	if m.SamePrompt {
		add("The prompt and the tool definitions are the same on both sides, so a change can only be in what the tools answer or in the server's own checks on an answer.")
	}
	if m.OtherDay {
		add("The data counts back from different days, so its figures differ and its shape does not.")
	}
	for _, h := range m.NewHard {
		add("New hard failure: %s", h)
	}
	for _, x := range m.Explain {
		add("Needs an explanation: %s always passed, now %d of %d", x.Name, x.PassesB, x.RunsB)
	}
	if m.Verdict == TopUp {
		var names []string
		for _, x := range m.Fell {
			if !x.settled() {
				names = append(names, x.Name)
			}
		}
		add("Run these up to %d times on both sides, once: %s", settledRuns, strings.Join(names, ", "))
	}
	for _, x := range m.Fell {
		line := fmt.Sprintf("Worse: %s, %s", x.Name, x.counts())
		if x.Problem != "" {
			line += ", " + x.Problem
		}
		add("%s", line)
	}
	for _, x := range m.Rose {
		add("Better: %s, %s", x.Name, x.counts())
	}
	if m.EndedA+m.EndedB > 0 {
		add("Ended by the provider and in no rate: %d of %d runs before, %d of %d after. With those as wrong the difference is %s", m.EndedA, m.AllA, m.EndedB, m.AllB, points(m.Counted))
	}
	if len(m.Silent) > 0 {
		add("Left out, since the provider ended every run on one side: %s", strings.Join(m.Silent, ", "))
	}
	if len(m.OneSide) > 0 {
		add("Left out, on one side only: %s", strings.Join(m.OneSide, ", "))
	}
	return out
}

// points is a difference between two rates, in percentage points with its sign.
func points(d float64) string {
	if tidy(d) == 0 {
		return "0.0"
	}
	return fmt.Sprintf("%+.1f", 100*d)
}
