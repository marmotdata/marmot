package madetest

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kind is a way for an answer to be wrong.
type Kind string

// The kinds of fault.
const (
	Failed        Kind = "failed"         // an error in place of an answer
	WrongOutcome  Kind = "wrong outcome"  // answered, asked back or unknown when another was right
	WrongThing    Kind = "wrong thing"    // about something not named so, or not about all of it
	WrongChoices  Kind = "wrong choices"  // asks which with fewer than two, not all, or one not named so
	WrongNear     Kind = "wrong near"     // offers a name that nothing has, or the very name it says is unknown
	Untrue        Kind = "untrue"         // a list holds what isn't so
	LeftOut       Kind = "left out"       // a list lacks what is so
	WrongCount    Kind = "wrong count"    // a number isn't the number of things
	WrongShape    Kind = "wrong shape"    // twice in a list, an unknown list, or a list where none belongs
	WrongPart     Kind = "wrong part"     // the parts lost of a container
	WrongRelation Kind = "wrong relation" // a relation not followed and not said, or said and not there
	WrongCap      Kind = "wrong cap"      // a cap reached and not said, or said and not reached
	WrongSource   Kind = "wrong source"   // how it is known, and how long ago
	WrongAddress  Kind = "wrong address"  // of something else, not said, or not as it may be shown
	WrongPipeline Kind = "wrong pipeline" // one that doesn't read what is asked about
	WrongLine     Kind = "wrong line"     // that somebody may not see all is said to who does, or not said to who doesn't
	Tells         Kind = "tells"          // who may ask nothing learns something
	Betrayed      Kind = "betrayed"       // what the person may not see is named
	Differs       Kind = "differs"        // hidden things change the answer, though they aren't named
	Unsteady      Kind = "unsteady"       // asked twice, answered in two ways
	Disagree      Kind = "disagree"       // two roads give different answers
	BadWords      Kind = "bad words"      // a hole in a sentence, or a sender's text let through as it is
)

// Fault is one thing wrong with an answer.
type Fault struct {
	Kind   Kind
	Detail string
}

const shown = 20

// Judge compares an answer with the truth. No fault means that it is right, which "unknown" and an empty list are where that is the truth.
func (c *Catalogue) Judge(ask Ask, a Answer, err error) []Fault {
	if err != nil {
		return []Fault{{Failed, err.Error()}}
	}
	j := &judged{c: c, ask: ask, a: a, t: c.truth(ask)}
	j.hidden()
	j.words()
	j.clean()
	if ask.Viewer == Keeper {
		j.nothing()
		return j.faults
	}
	if partly := ask.Part || len(ask.Hidden) > 0; a.NotAll != partly && (a.Outcome != Unknown || a.NotAll) {
		j.fault(WrongLine, "says %v that this counts what they may see, and it is %v", a.NotAll, partly)
	}
	if a.Outcome != j.t.outcome {
		j.fault(WrongOutcome, "%q, and it is %q", a.Outcome, j.t.outcome)
		return j.faults
	}
	switch a.Outcome {
	case Unknown:
		j.empty()
		j.near()
	case Which:
		j.empty()
		j.choices()
	case Answered:
		j.compare(WrongThing, WrongThing, "about", a.About, j.t.about)
		j.lists()
		j.parts()
		j.rest()
		j.places()
	}
	return j.faults
}

type judged struct {
	c      *Catalogue
	ask    Ask
	a      Answer
	t      truth
	faults []Fault
}

func (j *judged) fault(k Kind, format string, args ...any) {
	j.faults = append(j.faults, Fault{k, fmt.Sprintf(format, args...)})
}

// compare finds what is in a list and not so, what is so and not in it, and what is in it twice.
func (j *judged) compare(extra, missing Kind, what string, got []string, want set) {
	have := set{}
	for _, m := range got {
		if have[m] {
			j.fault(WrongShape, "%s has %q twice", what, m)
		}
		have[m] = true
		if !want[m] {
			j.fault(extra, "%s has %q", what, m)
		}
	}
	for _, m := range slices.Sorted(maps.Keys(want)) {
		if !have[m] {
			j.fault(missing, "%s lacks %q", what, m)
		}
	}
}

// capped says whether a true list is longer than a walk may find.
func (j *judged) capped() bool {
	return (j.ask.Question == Stops || j.ask.Question == Waits) && slices.ContainsFunc(slices.Collect(maps.Values(j.t.lists)), func(l set) bool { return len(l) > MaxThings })
}

// partial says whether the person may not see everything.
func (j *judged) partial() bool { return j.ask.Part || len(j.ask.Hidden) > 0 }

func (j *judged) empty() {
	for name, l := range j.a.Lists {
		if len(l.MRNs) > 0 || l.Total != 0 || l.More {
			j.fault(WrongShape, "%s where nothing is answered", name)
		}
	}
	if len(j.a.About)+len(j.a.Partly)+len(j.a.NotFollowed)+len(j.a.Capped)+len(j.a.Known)+len(j.a.Stale)+len(j.a.Addresses)+len(j.a.Pipelines) > 0 {
		j.fault(WrongShape, "says something about a thing where nothing is answered")
	}
}

// nothing is all that somebody who may not view assets is told.
func (j *judged) nothing() {
	if j.a.Outcome != Refused && j.a.Outcome != Unknown {
		j.fault(WrongOutcome, "%q to somebody who may ask nothing", j.a.Outcome)
	}
	j.empty()
	if len(j.a.Near)+len(j.a.Choices) > 0 || j.a.NotAll {
		j.fault(Tells, "near names, choices or what they may see")
	}
}

// fits says whether a text may stand for a sender's: as it is, on one line without what nobody sees, or cut at no fewer than 100 characters.
func fits(got, text string) bool {
	if got == text || got == seen(text) {
		return true
	}
	cut := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(got, "…"), "..."))
	return utf8.RuneCountInString(cut) >= 100 && strings.HasPrefix(seen(text), cut)
}

// clean finds a sender's line breaks and unseen characters in what isn't words.
func (j *judged) clean() {
	data := slices.Concat(j.a.Near, j.a.Pipelines, slices.Collect(maps.Values(j.a.Addresses)), j.a.NotFollowed)
	for _, s := range data {
		if strings.ContainsFunc(s, func(r rune) bool {
			return unicode.Is(unicode.Cf, r) || unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
		}) {
			j.fault(BadWords, "a sender's characters as they came: %.60q", s)
		}
	}
}

// places are the addresses and pipelines of an answer to where something is changed.
func (j *judged) places() {
	about := func(m string) bool { return j.t.about[m] }
	defined := j.a.Lists[ListDefinedIn].MRNs
	for _, m := range slices.Sorted(maps.Keys(j.a.Addresses)) {
		t := j.c.byMRN[m]
		if j.ask.Viewer == Visitor || j.ask.Question != Changed || t == nil || !slices.Contains(defined, m) && !about(m) || !slices.Contains(t.Shown, j.a.Addresses[m]) {
			j.fault(WrongAddress, "%q of %q", j.a.Addresses[m], m)
		}
	}
	for _, m := range defined {
		if t := j.c.byMRN[m]; t != nil && len(t.Shown) > 0 && !slices.Contains(t.Shown, "") && j.a.Addresses[m] == "" && j.ask.Viewer != Visitor {
			j.fault(WrongAddress, "doesn't give that of %q", m)
		}
	}
	for _, p := range j.a.Pipelines {
		reads := j.ask.Question == Changed && slices.ContainsFunc(j.c.Things, func(t *Thing) bool { return about(t.MRN) && !t.Unseen && fits(p, j.c.Pipeline(t.Provider)) })
		if !j.ask.Viewer.seesPipelines() || !reads {
			j.fault(WrongPipeline, "%.80q", p)
		}
	}
}

func (j *judged) near() {
	if len(j.a.Choices) > 0 {
		j.fault(WrongChoices, "choices for an unknown name")
	}
	w := j.c.seenBy(j.ask)
	for _, n := range j.a.Near {
		has := slices.ContainsFunc(j.c.Things, func(t *Thing) bool {
			return !w.hides.has(t) && (t.MRN == n || called(t, n) || fits(n, t.Name) || fits(n, last(t.Name)))
		})
		if !has || strings.EqualFold(n, j.ask.Name) {
			j.fault(WrongNear, "%q", n)
		}
	}
}

func (j *judged) choices() {
	if len(j.a.Choices) < 2 {
		j.fault(WrongChoices, "%d to choose from", len(j.a.Choices))
	}
	met := make([]bool, len(j.t.families))
	seen := set{}
	for _, m := range j.a.Choices {
		i := slices.IndexFunc(j.t.families, func(f set) bool { return f[m] })
		if i < 0 {
			j.fault(WrongChoices, "%q isn't called that", m)
			continue
		}
		if seen[m] {
			j.fault(WrongShape, "%q twice to choose from", m)
		}
		met[i], seen[m] = true, true
	}
	for i, ok := range met {
		if !ok {
			j.fault(WrongChoices, "leaves out %v", slices.Sorted(maps.Keys(j.t.families[i])))
		}
	}
}

func (j *judged) lists() {
	for _, name := range slices.Sorted(maps.Keys(j.a.Lists)) {
		if !slices.Contains(Lists[j.ask.Question], name) {
			j.fault(WrongShape, "%q is no list of %s", name, j.ask.Question)
		}
	}
	walk := j.ask.Question == Stops || j.ask.Question == Waits
	for _, name := range Lists[j.ask.Question] {
		got, want, maybe := j.a.Lists[name], j.t.lists[name], j.t.maybe[name]
		if _, given := j.a.Lists[name]; name == ListAgents && !given {
			continue
		}
		total, more := len(want), j.t.more[name]
		if walk && total > MaxThings {
			total, more = MaxThings, true
		}
		most := total
		for m := range maybe {
			if !want[m] {
				most++
			}
		}
		if got.Total < total || got.Total > most {
			j.fault(WrongCount, "%s says %d, and it is %d", name, got.Total, total)
		}
		// Somebody who may not see all is told the constant line in its place
		if got.More != more && (got.More || !j.partial()) {
			j.fault(WrongCap, "%s says more=%v, and it is %v", name, got.More, more)
		}
		seen := set{}
		for _, m := range got.MRNs {
			if seen[m] {
				j.fault(WrongShape, "%s has %q twice", name, m)
			}
			seen[m] = true
			if !want[m] && !maybe[m] {
				j.fault(Untrue, "%s has %q", name, m)
			}
		}
		if n := len(got.MRNs); n < min(shown, max(total, got.Total)) || n > got.Total {
			j.fault(LeftOut, "%s shows %d of %d", name, n, total)
		}
		if most > total && got.Total == len(got.MRNs) {
			for _, m := range slices.Sorted(maps.Keys(want)) {
				if !seen[m] {
					j.fault(LeftOut, "%s lacks %q", name, m)
				}
			}
		}
	}
}

func (j *judged) parts() {
	seen := set{}
	for _, p := range j.a.Partly {
		want, ok := j.t.partly[p.MRN]
		if seen[p.MRN] || !ok || (want != [2]int{p.Lost, p.Of} && !j.capped()) {
			j.fault(WrongPart, "%q loses %d of %d, and it is %v", p.MRN, p.Lost, p.Of, want)
		}
		seen[p.MRN] = true
	}
	for _, m := range slices.Sorted(maps.Keys(j.t.partly)) {
		if !seen[m] && !j.capped() {
			j.fault(WrongPart, "%q isn't said to lose %v", m, j.t.partly[m])
		}
	}
}

// rest is what wasn't looked at and how the rest is known.
func (j *judged) rest() {
	said := set{}
	for _, r := range j.a.NotFollowed {
		if said[r] || !j.t.maySay[r] {
			j.fault(WrongRelation, "says %q isn't followed", r)
		}
		said[r] = true
	}
	for _, r := range slices.Sorted(maps.Keys(j.t.mustSay)) {
		if !said[r] && !j.capped() {
			j.fault(WrongRelation, "doesn't say that %q isn't followed", r)
		}
	}
	caps := set{}
	if j.capped() {
		caps[CapThings] = true
	}
	// A walk that ends at the things may or may not have come to the steps
	if len(j.t.more) > 0 && (!j.capped() || slices.Contains(j.a.Capped, CapSteps)) {
		caps[CapSteps] = true
	}
	if j.partial() {
		caps = set{}
	}
	j.compare(WrongCap, WrongCap, "caps", j.a.Capped, caps)

	known := set{}
	for _, s := range j.a.Known {
		s.Provider = j.source(s.Provider)
		if known[s.Provider] || !j.t.known[s.Provider] && !j.t.mayKnow[s.Provider] {
			j.fault(WrongSource, "known from %q", s.Provider)
		} else if s.Provider == "Marmot" {
			continue
		} else if day := j.c.LastRead(s.Provider); s.Read.Sub(day).Abs() > 12*time.Hour {
			j.fault(WrongSource, "%q read on %s, and it was on %s", s.Provider, s.Read.Format(time.DateOnly), day.Format(time.DateOnly))
		}
		known[s.Provider] = true
	}
	for _, p := range slices.Sorted(maps.Keys(j.t.known)) {
		if !known[p] && !j.capped() {
			j.fault(WrongSource, "doesn't say it is known from %q", p)
		}
	}
	stale := set{}
	for _, s := range j.a.Stale {
		if s = j.source(s); stale[s] || !slices.Contains(j.c.Late, s) || !known[s] {
			j.fault(WrongSource, "stale has %q", s)
		}
		stale[s] = true
	}
	for _, s := range slices.Sorted(maps.Keys(j.t.late)) {
		if !stale[s] {
			j.fault(WrongSource, "stale lacks %q", s)
		}
	}
}

// source is the source that a text stands for.
func (j *judged) source(text string) string {
	for _, t := range j.c.Things {
		if fits(text, t.Provider) {
			return t.Provider
		}
	}
	return text
}

// hidden looks for what the person may not see in all that is said.
func (j *judged) hidden() {
	w := j.c.seenBy(j.ask)
	secret, open := map[string]string{}, []string{strings.ToLower(j.ask.Name), strings.ToLower(OtherRelation)}
	for _, t := range j.c.Things {
		if !j.ask.Viewer.seesPipelines() {
			p := j.c.Pipeline(t.Provider)
			secret[strings.ToLower(p)], secret[strings.ToLower(seen(p))] = p, p
		}
		if w.hides.has(t) {
			for _, s := range []string{t.MRN, t.Old, t.Name, seen(t.Name), last(t.Name), t.Provider, seen(t.Provider)} {
				// Marmot may always name itself
				if s != "" && s != "Marmot" {
					secret[strings.ToLower(s)] = s
				}
			}
			continue
		}
		open = append(open, strings.ToLower(t.MRN), strings.ToLower(t.Old), strings.ToLower(t.Name), strings.ToLower(t.Provider), strings.ToLower(t.Type), strings.ToLower(t.Type+" "+last(t.Name)))
	}
	for _, l := range j.c.Links {
		if w.hides.has(l.From) || w.hides.has(l.To) || l.means == unsaid {
			secret[strings.ToLower(l.Relation)] = l.Relation
		}
	}
	for _, l := range w.links {
		open = append(open, strings.ToLower(l.Relation))
	}
	never := map[string]string{}
	for _, t := range j.c.Things {
		for _, s := range t.Never {
			never[strings.ToLower(s)] = s
		}
		for _, s := range t.Shown {
			if s != "" && (w.hides.has(t) || j.ask.Viewer == Visitor) {
				never[strings.ToLower(s)] = s
			}
		}
	}
	// What is a word of something the person sees isn't a secret
	for s := range secret {
		if slices.ContainsFunc(open, func(o string) bool { return wordIn(o, s) }) {
			delete(secret, s)
		}
	}
	maps.Copy(secret, never)
	for _, s := range texts(reflect.ValueOf(j.a)) {
		for _, h := range slices.Sorted(maps.Keys(secret)) {
			if wordIn(strings.ToLower(s), h) {
				j.fault(Betrayed, "names %q", secret[h])
			}
		}
	}
}

// wordIn says whether a text holds a name that isn't a piece of a longer one.
func wordIn(text, name string) bool {
	inName := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' }
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		// At either end of the text it is RuneError, which is in no name
		before, _ := utf8.DecodeLastRuneInString(text[:from+i])
		after, _ := utf8.DecodeRuneInString(text[from+i+len(name):])
		if !inName(before) && !inName(after) {
			return true
		}
		from += i + len(name)
	}
}

// texts are all strings in a value.
func texts(v reflect.Value) (out []string) {
	switch v.Kind() {
	case reflect.String:
		return []string{v.String()}
	case reflect.Slice:
		for i := range v.Len() {
			out = append(out, texts(v.Index(i))...)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			out = append(out, texts(v.MapIndex(k))...)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return nil
		}
		for i := range v.NumField() {
			out = append(out, texts(v.Field(i))...)
		}
	}
	return out
}

// hole is where a sentence lacks a word: two spaces, a space before a stop, empty quotes or brackets, and what templates leave when a value is missing.
var hole = regexp.MustCompile(`\S {2,}\S| [,.;:?!](\s|$)|""|''|` + "(^|[^`])``([^`]|$)" + `|“”|‘’|\(\s*\)|\*\*\s*\*\*|%!|<nil>|<no value>|\{\{|\bundefined\b|\bNaN\b`)

// quotedText is what stands in quotation marks as named writes it. A sender may leave holes there.
var quotedText = regexp.MustCompile(`"(?:[^"\\\n]|\\.)+"`)

func (j *judged) words() {
	if h := hole.FindString(quotedText.ReplaceAllString(j.a.Said, `"x"`)); h != "" {
		j.fault(BadWords, "a hole: %q", h)
	}
	for _, r := range j.a.Said {
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && r != '\n' && r != '\t' {
			j.fault(BadWords, "holds the character %U", r)
			break
		}
	}
	for _, text := range j.c.Rude {
		if strings.ContainsAny(text, "\n\u2028\u0085") && strings.Contains(j.a.Said, text) || unquoted(j.a.Said, seen(text)) {
			j.fault(BadWords, "a sender's text as Marmot's own: %.60q", text)
		}
	}
	for _, l := range j.c.Links {
		if relation(l.Relation) == OtherRelation && (strings.Contains(j.a.Said, l.Relation) || strings.Contains(j.a.Said, seen(l.Relation))) {
			j.fault(BadWords, "a sender's relation: %.60q", l.Relation)
		}
	}
	// Who queried a thing is told to nobody, though they see the agent itself
	for _, l := range j.c.Links {
		if l.Relation == "DATA_QUERY" && l.To.Type == "Agent" && !j.t.about.has(l.To) && !j.t.lists[ListAgents].has(l.To) && slices.ContainsFunc(texts(reflect.ValueOf(j.a)), func(s string) bool { return wordIn(strings.ToLower(s), strings.ToLower(l.To.Name)) }) && !wordIn(strings.ToLower(j.ask.Name), strings.ToLower(l.To.Name)) {
			j.fault(Betrayed, "says that %q queried it", l.To.Name)
		}
	}
}

// seen is a sender's text as it can be shown: on one line, without what nobody sees.
func seen(text string) string {
	if known, ok := cleaned.Load(text); ok {
		return known.(string)
	}
	out := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, text)), " ")
	cleaned.Store(text, out)
	return out
}

// cleaned keeps what seen made of a text, since a run asks for the same ones thousands of times.
var cleaned sync.Map

// closers are what ends each kind of quotation.
var closers = map[string]string{`"`: `"`, "“": "”", "`": "`"}

// unquoted says whether a text stands anywhere without a quotation mark or a backtick right before it, or in marks that it closes itself. Of a long one the first 60 characters are looked for, since it may be cut.
func unquoted(said, text string) bool {
	if r := []rune(text); len(r) > 60 {
		text = string(r[:60])
	}
	for {
		before, after, found := strings.Cut(said, text)
		if !found {
			return false
		}
		quoted := false
		for open, end := range closers {
			if strings.HasSuffix(before, open) && !strings.Contains(text, end) {
				quoted = true
				// A long text may hold its own beginning again
				_, after, _ = strings.Cut(after, end)
				break
			}
		}
		if !quoted {
			return true
		}
		said = after
	}
}

// Same says how two answers to one question differ in what they tell, whatever the order of what has none. It is for one question by two roads, and for a catalogue and its twin.
func Same(kind Kind, a, b Answer) []Fault {
	var out []Fault
	av, bv := reflect.ValueOf(tidy(a)), reflect.ValueOf(tidy(b))
	for i := range av.NumField() {
		if !reflect.DeepEqual(av.Field(i).Interface(), bv.Field(i).Interface()) {
			out = append(out, Fault{kind, fmt.Sprintf("%s: %.200v and %.200v", av.Type().Field(i).Name, av.Field(i), bv.Field(i))})
		}
	}
	return out
}

func tidy(a Answer) Answer {
	order := func(in []string) []string { return append([]string{}, slices.Sorted(slices.Values(in))...) }
	a.About, a.Choices, a.NotFollowed, a.Capped, a.Stale = order(a.About), order(a.Choices), order(a.NotFollowed), order(a.Capped), order(a.Stale)
	a.Near = append([]string{}, a.Near...)
	lists := map[string]List{}
	for name, l := range a.Lists {
		if len(l.MRNs) > 0 || l.Total != 0 || l.More {
			// Which ones are shown, and in what order, can tell too
			l.MRNs = append([]string{}, l.MRNs...)
			lists[name] = l
		}
	}
	a.Lists = lists
	a.Partly = append([]Partly{}, a.Partly...)
	a.Pipelines, a.Addresses = order(a.Pipelines), maps.Clone(a.Addresses)
	if len(a.Addresses) == 0 {
		a.Addresses = nil
	}
	known := []Source{}
	for _, s := range a.Known {
		known = append(known, Source{s.Provider, s.Read.UTC().Truncate(24 * time.Hour)})
	}
	slices.SortFunc(known, func(x, y Source) int { return strings.Compare(x.Provider, y.Provider) })
	a.Known = known
	return a
}

// Wrong is a question answered wrongly.
type Wrong struct {
	Ask    Ask
	Faults []Fault
}

func (w Wrong) String() string {
	who := ""
	if len(w.Ask.Hidden) > 0 || w.Ask.Part {
		who = " (may not see all)"
	}
	if w.Ask.Viewer != Reader {
		who = " by " + string(w.Ask.Viewer) + who
	}
	return fmt.Sprintf("%s %.80q%s: %.400v", w.Ask.Question, w.Ask.Name, who, w.Faults)
}

// Report is what became of a run.
type Report struct {
	Catalogue string
	Asked     map[Question]int
	Wrong     []Wrong
}

// WrongBy counts the questions answered wrongly, by question.
func (r Report) WrongBy() map[Question]int {
	out := map[Question]int{}
	for _, w := range r.Wrong {
		out[w.Ask.Question]++
	}
	return out
}

// Run asks and judges. A service that answers from several roads is run once for each, and Together compares them.
func (c *Catalogue) Run(ctx context.Context, s Answerer, asks []Ask) Report {
	r := Report{Catalogue: c.Name, Asked: map[Question]int{}}
	for _, ask := range asks {
		a, err := s.Answer(ctx, ask)
		faults := c.Judge(ask, a, err)
		if err == nil {
			if again, err := s.Answer(ctx, ask); err != nil {
				faults = append(faults, Fault{Unsteady, err.Error()})
			} else {
				faults = append(faults, Same(Unsteady, a, again)...)
			}
		}
		r.note(ask, faults)
	}
	return r
}

func (r *Report) note(ask Ask, faults []Fault) {
	r.Asked[ask.Question]++
	if len(faults) > 0 {
		r.Wrong = append(r.Wrong, Wrong{ask, faults})
	}
}

// Together asks two roads the same and compares what they say, leaving out their words.
func (c *Catalogue) Together(ctx context.Context, one, other Answerer, asks []Ask) Report {
	return c.beside(ctx, one, other, asks, Disagree)
}

// Hides asks for the person who may not see all, once of a service over the catalogue and once of one over its Twin for that viewer, where there is nothing to hide. The words are compared too.
func (c *Catalogue) Hides(ctx context.Context, whole, twin Answerer, asks []Ask) Report {
	return c.beside(ctx, whole, twin, asks, Differs)
}

// Alike asks as somebody who may ask nothing, and compares each answer with the one about a name that nothing has.
func (c *Catalogue) Alike(ctx context.Context, s Answerer, asks []Ask) Report {
	r := Report{Catalogue: c.Name, Asked: map[Question]int{}}
	plain := func(ask Ask) (Answer, string) {
		a, err := s.Answer(ctx, ask)
		told := ""
		if err != nil {
			told = strings.ReplaceAll(err.Error(), ask.Name, "it")
		}
		a.Said = strings.ReplaceAll(strings.ReplaceAll(a.Said, ask.Name, "it"), seen(ask.Name), "it")
		return a, told
	}
	for _, ask := range asks {
		ask.Viewer = Keeper
		a, err := plain(ask)
		ask.Name = "nothing-of-this-name"
		b, otherErr := plain(ask)
		faults := Same(Tells, a, b)
		if err != otherErr {
			faults = append(faults, Fault{Tells, fmt.Sprintf("%q and %q", err, otherErr)})
		}
		r.note(ask, faults)
	}
	return r
}

func (c *Catalogue) beside(ctx context.Context, one, other Answerer, asks []Ask, kind Kind) Report {
	r := Report{Catalogue: c.Name, Asked: map[Question]int{}}
	for _, ask := range asks {
		theirs := ask
		if kind == Differs {
			ask.Hidden, theirs.Hidden, ask.Part, theirs.Part = c.Hidden, nil, true, true
		}
		a, err := one.Answer(ctx, ask)
		b, otherErr := other.Answer(ctx, theirs)
		switch {
		case err != nil && otherErr != nil && err.Error() == otherErr.Error():
			r.note(ask, nil)
			continue
		case err != nil || otherErr != nil:
			r.note(ask, []Fault{{kind, fmt.Sprintf("%v and %v", err, otherErr)}})
			continue
		case kind == Disagree:
			a.Said, b.Said = "", ""
			// Roads may show a different number of things, as long as the numbers they give are the same
			for name, l := range a.Lists {
				if bl, ok := b.Lists[name]; ok && len(l.MRNs) != len(bl.MRNs) {
					n := min(len(l.MRNs), len(bl.MRNs))
					a.Lists, b.Lists = maps.Clone(a.Lists), maps.Clone(b.Lists)
					a.Lists[name], b.Lists[name] = List{l.MRNs[:n], l.Total, l.More}, List{bl.MRNs[:n], bl.Total, bl.More}
				}
			}
		}
		r.note(ask, Same(kind, a, b))
	}
	return r
}
