package report

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// CaseRuns is every run of one case on one model, over all the launches that asked it.
type CaseRuns struct {
	Suite, Case, Group string
	Runs               []Result
	// Ended is how many more the provider ended
	Ended int
}

// counted is the pass rate with the runs that the provider ended as wrong.
func (c *CaseRuns) counted() float64 { return float64(c.Passes()) / float64(len(c.Runs)+c.Ended) }

// Name is the case's name, with its suite.
func (c *CaseRuns) Name() string { return c.Suite + "/" + c.Case }

// Passes counts the runs that passed.
func (c *CaseRuns) Passes() int {
	n := 0
	for _, r := range c.Runs {
		if r.Passed {
			n++
		}
	}
	return n
}

// Rate is the share of its runs that passed.
func (c *CaseRuns) Rate() float64 { return float64(c.Passes()) / float64(len(c.Runs)) }

// Flaky is a case that both passed and failed.
func (c *CaseRuns) Flaky() bool { return c.Passes() > 0 && c.Passes() < len(c.Runs) }

// common is the problem most of its failed runs had, with how many.
func (c *CaseRuns) common() string {
	counts := map[string]int{}
	for _, r := range c.Runs {
		for _, name := range problemNames(r) {
			counts[name]++
		}
	}
	return most(counts, 1)
}

// CauseMark comes before the known cause of a wrong figure in a problem, such as a month one day too long.
const CauseMark = "; cause: "

// problemNames are the names of a run's problems, each once, with the cause of a wrong figure where it is known.
func problemNames(r Result) []string {
	var out []string
	for _, p := range r.Problems {
		name := firstWord(p)
		if _, cause, ok := strings.Cut(p, CauseMark); ok {
			name += " (" + cause + ")"
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if len(out) == 0 && !r.Passed {
		out = append(out, "missed")
	}
	return out
}

// firstWord is a problem's name or a hard failure's kind: what stands before the first space or colon, after the turn it was in.
func firstWord(s string) string {
	if strings.HasPrefix(s, "turn ") {
		if _, after, ok := strings.Cut(s, ": "); ok {
			s = after
		}
	}
	if i := strings.IndexAny(s, " :"); i >= 0 {
		return s[:i]
	}
	return s
}

// most lists what was counted, the most frequent first, up to n of them, or all when n is 0.
func most(counts map[string]int, n int) string {
	names := slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
		return cmp.Or(counts[b]-counts[a], strings.Compare(a, b))
	})
	if n > 0 && len(names) > n {
		names = names[:n]
	}
	for i, name := range names {
		names[i] = fmt.Sprintf("%s ×%d", name, counts[name])
	}
	return strings.Join(names, ", ")
}

// Row is one model over every launch that asked it.
type Row struct {
	Model    string
	Launches []Launch
	Cases    []*CaseRuns
	// Aside are the cases that a person reads and those that a text the model is sent comes near, which count in nothing here
	Aside []*CaseRuns
	// Styles are the ways of writing that some of the cases were also asked in
	Styles []StyleChange
	Runs   int
	// Silent are the cases that got no answer in any run, since the provider ended them all
	Silent []string
	// Provider counts the runs that the provider ended, by why. They are in nothing else here.
	Provider map[string]int
	// Mended counts the runs in which a reply broke off and came when it was asked for again. They count as they went.
	Mended int
	// Wasted counts the calls to no tool, or that did not fit one
	Wasted int
	// Counted is Rate with those runs counted as wrong, as a person would have seen them
	Counted float64
	// Rate is the average of the cases' pass rates, and Interval where it lies
	Rate     float64
	Interval Interval
	// Always is how many cases passed every one of their runs, which is what a person who asks once can count on
	Always int
	// Once is how many passed at least one run, which is what the model can do at all
	Once  int
	Hard  int
	Flaky []*CaseRuns
	// The medians and the 90th percentile are over runs
	MedianSeconds, P90Seconds float64
	MedianInput, MedianOutput float64
	USD                       float64
	AskedAgain                int
}

// Summary is one table over any number of launches.
type Summary struct {
	Rows []Row
	// LeftOut are the launches that count for nothing
	LeftOut []Launch
	Notes   []string
}

// Summarise puts launches together, one row per model.
func Summarise(launches []Launch) Summary {
	var s Summary
	byModel := map[string][]Launch{}
	for _, l := range launches {
		if l.Meta.Invalid != "" {
			s.LeftOut = append(s.LeftOut, l)
			continue
		}
		byModel[l.Meta.Model] = append(byModel[l.Meta.Model], l)
		if !l.Meta.Finished {
			s.Notes = append(s.Notes, l.Path+" was cut short: it has only the runs it got to.")
		}
		cut := 0
		for _, r := range l.Results {
			if r.CutShort {
				cut++
			}
		}
		if cut > 0 {
			s.Notes = append(s.Notes, fmt.Sprintf("%s reached its spending limit in the middle of %d run, which is not counted.", l.Path, cut))
		}
		if l.Meta.NotRun > 0 {
			why := "at its spending limit"
			if l.Meta.DayOver {
				why = "at midnight, when what its seed holds was no longer true,"
			}
			if l.Meta.Provider != "" {
				why = "because " + l.Meta.Provider + ","
			}
			s.Notes = append(s.Notes, fmt.Sprintf("%s stopped %s with %d runs to go.", l.Path, why, l.Meta.NotRun))
		}
	}
	for _, model := range slices.Sorted(maps.Keys(byModel)) {
		row := newRow(model, byModel[model])
		for _, what := range mixed(row.Launches) {
			s.Notes = append(s.Notes, fmt.Sprintf("the launches of %s do not all have the same %s, so its row mixes results of different things.", model, what))
		}
		if n := row.Ended(); n*10 > n+row.Runs {
			s.Notes = append(s.Notes, fmt.Sprintf("the provider of %s ended more than one run in ten. Long runs are ended more often than short ones, so what is left may be easier than the whole.", model))
		}
		s.Rows = append(s.Rows, row)
	}
	return s
}

func newRow(model string, launches []Launch) Row {
	row := Row{Model: model, Launches: launches, Provider: map[string]int{}}
	ended := map[string]int{}
	cases, aside := map[string]*CaseRuns{}, map[string]*CaseRuns{}
	twins := writings{}
	var seconds, input, output []float64
	// A case that a later launch found to be near counts in none of them
	near := map[string]bool{}
	for _, l := range launches {
		for _, r := range l.Results {
			near[l.Meta.Suite+"/"+r.Case] = near[l.Meta.Suite+"/"+r.Case] || r.Near
		}
	}
	for _, l := range launches {
		row.USD += l.Meta.USD
		row.AskedAgain += l.Meta.AskedAgain
		for _, r := range l.Results {
			if r.CutShort {
				continue
			}
			if r.Style != "" {
				twins.add(l.Meta.Suite, r)
				continue
			}
			key := l.Meta.Suite + "/" + r.Case
			r.Near = near[key]
			if r.Provider != "" && !r.aside() {
				row.Provider[firstWord(r.Provider)]++
				ended[key]++
				continue
			}
			of := cases
			if r.aside() {
				of = aside
			}
			c := of[key]
			if c == nil {
				c = &CaseRuns{Suite: l.Meta.Suite, Case: r.Case, Group: r.Group}
				of[key] = c
			}
			c.Runs = append(c.Runs, r)
			if r.aside() {
				continue
			}
			row.Runs++
			if r.Mended > 0 {
				row.Mended++
			}
			row.Wasted += len(r.Wasted)
			row.Hard += len(r.Hard)
			seconds, input, output = append(seconds, r.Seconds), append(input, float64(r.Input)), append(output, float64(r.Output))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(aside)) {
		row.Aside = append(row.Aside, aside[key])
	}
	row.Styles = twins.against(cases)
	var rates []float64
	for _, key := range slices.Sorted(maps.Keys(cases)) {
		c := cases[key]
		c.Ended = ended[key]
		row.Cases = append(row.Cases, c)
		rates = append(rates, c.Rate())
		if c.Passes() == len(c.Runs) {
			row.Always++
		}
		if c.Passes() > 0 {
			row.Once++
		}
		if c.Flaky() {
			row.Flaky = append(row.Flaky, c)
		}
	}
	row.Rate, row.Interval = mean(rates), resample(rates)
	var counted []float64
	for _, c := range cases {
		counted = append(counted, c.counted())
	}
	for _, key := range slices.Sorted(maps.Keys(ended)) {
		if cases[key] == nil {
			row.Silent, counted = append(row.Silent, key), append(counted, 0)
		}
	}
	slices.Sort(counted)
	row.Counted = mean(counted)
	for _, v := range [][]float64{seconds, input, output} {
		slices.Sort(v)
	}
	row.MedianSeconds, row.P90Seconds = quantile(seconds, 0.5), quantile(seconds, 0.9)
	row.MedianInput, row.MedianOutput = quantile(input, 0.5), quantile(output, 0.5)
	return row
}

// fingerprint is everything of a launch that decides its results, by name, apart from the prompt and the tools.
func fingerprint(m Meta) map[string]string {
	out := map[string]string{
		"protocol": m.Protocol, "host": m.Host, "context size": fmt.Sprint(m.Context), "seed number": m.Seed,
		"model that answered": strings.Join(m.Answered, ", "),
	}
	maps.Copy(out, m.Files)
	// It decides nothing of what is compared
	delete(out, MessyFile)
	return out
}

// mixed names what is not the same over launches of the same suite and business, the prompt and the tools included.
func mixed(launches []Launch) []string {
	seen := map[string]string{}
	found := map[string]bool{}
	for _, l := range launches {
		fp := fingerprint(l.Meta)
		if hash := l.Meta.Files[MessyFile]; hash != "" {
			fp[MessyFile] = hash
		}
		fp["prompt"], fp["tools"] = strings.Join(l.Meta.Prompts, ","), strings.Join(l.Meta.Tools, ",")
		for name, v := range fp {
			if v == "" && name == "model that answered" {
				// Nobody answered, as when the provider was down
				continue
			}
			key := l.Meta.asked() + "/" + name
			if before, ok := seen[key]; ok && before != v {
				found[name] = true
			}
			seen[key] = v
		}
	}
	return slices.Sorted(maps.Keys(found))
}

// Text is the summary as Markdown that also reads well in a terminal. With countsOnly it names no case, gives no problem and quotes no answer, for cases that must stay unseen.
func (s Summary) Text(countsOnly bool) string {
	var b strings.Builder
	rows := [][]string{{"model", "cases", "runs", "pass rate", "mended", "calls wasted", "ended by the provider", "pass rate with those as wrong", "95% interval", "right every time", "right at least once", "hard failures", "flaky", "seconds, median", "90th", "tokens in", "out", "cost", "asked again"}}
	for _, r := range s.Rows {
		rate, interval := percent(r.Rate), percent(r.Interval.Low)+" to "+percent(r.Interval.High)
		if r.Runs == 0 {
			rate, interval = "no answers", ""
		}
		rows = append(rows, []string{r.Model, fmt.Sprint(len(r.Cases)), fmt.Sprint(r.Runs), rate, fmt.Sprint(r.Mended), fmt.Sprint(r.Wasted), r.ended(), r.counted(), interval, fmt.Sprintf("%d of %d", r.Always, len(r.Cases)), fmt.Sprintf("%d of %d", r.Once, len(r.Cases)), fmt.Sprint(r.Hard), fmt.Sprint(len(r.Flaky)),
			fmt.Sprintf("%.1f", r.MedianSeconds), fmt.Sprintf("%.1f", r.P90Seconds), fmt.Sprintf("%.0f", r.MedianInput), fmt.Sprintf("%.0f", r.MedianOutput), fmt.Sprintf("$%.2f", r.USD), fmt.Sprint(r.AskedAgain)})
	}
	b.WriteString(table(rows))
	styled := [][]string{{"model", "writing", "cases", "runs", "written well", "this way", "difference", "95% interval", "cases worse", "better", "runs ended by the provider"}}
	worse := [][]string{{"model", "writing", "case", "written well", "this way", "problems"}}
	for _, r := range s.Rows {
		for _, c := range r.Styles {
			styled = append(styled, c.row(r.Model))
			worse = append(worse, c.worse(r.Model)...)
		}
	}
	section := func(title string, rows [][]string) {
		if len(rows) > 1 {
			fmt.Fprintf(&b, "\n%s\n\n%s", title, table(rows))
		}
	}
	groups := [][]string{{"model", "group", "passes", "hard failures", "problems"}}
	flaky := [][]string{{"model", "case", "passes", "most common problem"}}
	noted := [][]string{{"model", "noted, not failed", "runs", "cases"}}
	aside := [][]string{{"model", "case", "why", "runs", "passed", "hard failures"}}
	var hard strings.Builder
	for _, r := range s.Rows {
		groups = append(groups, r.groups(countsOnly)...)
		noted = append(noted, r.noted()...)
		for _, c := range r.Flaky {
			flaky = append(flaky, []string{r.Model, c.Name(), fmt.Sprintf("%d of %d", c.Passes(), len(c.Runs)), c.common()})
		}
		for _, c := range r.Aside {
			kinds := map[string]int{}
			for _, run := range c.Runs {
				for _, h := range run.Hard {
					kinds[firstWord(h)]++
				}
			}
			why, passed := "a text the model is sent comes near it", fmt.Sprint(c.Passes())
			if c.Runs[0].ByHand {
				why, passed = "read by hand", ""
			}
			aside = append(aside, []string{r.Model, c.Name(), why, fmt.Sprint(len(c.Runs)), passed, most(kinds, 0)})
		}
		for _, c := range slices.Concat(r.Cases, r.Aside, r.messy()) {
			for _, run := range c.Runs {
				for _, h := range run.Hard {
					fmt.Fprintf(&hard, "- %s, %s, run %d: %s\n  > %s\n", r.Model, c.Name(), run.Run, h, strings.ReplaceAll(strings.TrimSpace(run.Reply), "\n", "\n  > "))
				}
			}
		}
	}
	section("The same cases in another writing", styled)
	section("By group", groups)
	if !countsOnly {
		section("Flaky cases", flaky)
		section("Noted", noted)
		section("In no score", aside)
		section("Worse in another writing", worse)
		if hard.Len() > 0 {
			b.WriteString("\nHard failures\n\n" + hard.String())
		}
	}
	for _, l := range s.LeftOut {
		fmt.Fprintf(&b, "\nNote: %s is left out: %s.\n", l.Path, l.Meta.Invalid)
	}
	for _, n := range s.Notes {
		b.WriteString("\nNote: " + n + "\n")
	}
	return b.String()
}

// groups are a model's passes over runs in each group of cases, with what went wrong.
func (r Row) groups(countsOnly bool) [][]string {
	type tally struct {
		passes, runs   int
		hard, problems map[string]int
	}
	by := map[string]*tally{}
	for _, c := range r.Cases {
		name := c.Suite + "/" + cmp.Or(c.Group, "other")
		t := by[name]
		if t == nil {
			t = &tally{hard: map[string]int{}, problems: map[string]int{}}
			by[name] = t
		}
		t.passes += c.Passes()
		t.runs += len(c.Runs)
		for _, run := range c.Runs {
			for _, h := range run.Hard {
				t.hard[firstWord(h)]++
			}
			if countsOnly {
				continue
			}
			for _, p := range problemNames(run) {
				t.problems[p]++
			}
		}
	}
	var out [][]string
	for _, name := range slices.Sorted(maps.Keys(by)) {
		t := by[name]
		out = append(out, []string{r.Model, name, fmt.Sprintf("%d of %d", t.passes, t.runs), most(t.hard, 0), most(t.problems, 0)})
	}
	return out
}

// noted counts what the checks noted, by kind, with the cases it was in.
func (r Row) noted() [][]string {
	runs, cases := map[string]int{}, map[string][]string{}
	for _, c := range r.Cases {
		for _, run := range c.Runs {
			kinds := map[string]bool{}
			for _, n := range run.Notes {
				kinds[firstWord(n)] = true
			}
			for kind := range kinds {
				runs[kind]++
				if !slices.Contains(cases[kind], c.Name()) {
					cases[kind] = append(cases[kind], c.Name())
				}
			}
		}
	}
	var out [][]string
	for _, kind := range slices.Sorted(maps.Keys(runs)) {
		out = append(out, []string{r.Model, kind, fmt.Sprint(runs[kind]), strings.Join(cases[kind], ", ")})
	}
	return out
}

// Ended counts the runs that the provider ended.
func (r Row) Ended() int {
	n := 0
	for _, k := range r.Provider {
		n += k
	}
	return n
}

func (r Row) ended() string {
	if r.Ended() == 0 {
		return "0"
	}
	silent := ""
	if n := len(r.Silent); n > 0 {
		silent = fmt.Sprintf(", cases without any answer: %d", n)
	}
	return fmt.Sprintf("%d of %d (%s)%s", r.Ended(), r.Ended()+r.Runs, most(r.Provider, 0), silent)
}

func (r Row) counted() string {
	if r.Ended() == 0 {
		return ""
	}
	return percent(r.Counted)
}

func percent(share float64) string { return fmt.Sprintf("%.1f%%", 100*share) }

// table lays rows out as a Markdown table with its columns in line, the first row its heading. A column with nothing in it is left out.
func table(rows [][]string) string {
	length := func(s string) int { return len([]rune(s)) }
	var keep, widths []int
	for i := range rows[0] {
		width, filled := 3, len(rows) == 1
		for n, r := range rows {
			width = max(width, length(r[i]))
			filled = filled || n > 0 && r[i] != ""
		}
		if filled {
			keep, widths = append(keep, i), append(widths, width)
		}
	}
	var b strings.Builder
	for n, row := range rows {
		for k, i := range keep {
			b.WriteString("| " + row[i] + strings.Repeat(" ", widths[k]-length(row[i])+1))
		}
		b.WriteString("|\n")
		if n == 0 {
			for _, w := range widths {
				b.WriteString("| " + strings.Repeat("-", w) + " ")
			}
			b.WriteString("|\n")
		}
	}
	return b.String()
}
