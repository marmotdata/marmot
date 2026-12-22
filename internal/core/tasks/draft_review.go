package tasks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/rs/zerolog/log"
)

// Reviewing a draft before the person sees it. Every proposal is held to the rules a save applies (the same check Create runs) and to a few plain checks against the person's own words that only the draft stage can make: a destination, source or event they named that the draft leaves out, a time or day that differs from the schedule, a change they asked for with nothing bound to make it, an approver or limit that did not resolve, and instructions that use a tool the task is not given. Each check is deterministic; the model is never asked to judge its own draft.
//
// What the model can fix goes back to it as the propose_task result, and it proposes again, at most maxDraftRepairs times within the one draft's time and rate limit. What only the person can fix (Discord is not connected here, a channel the policy does not allow) is a note from the first pass and never a reason to ask again. The draft returned is the one with the fewest problems left, the latest on a tie, with what is left as notes: a draft that did not converge is still a draft.

// maxDraftRepairs bounds the times the model is asked to fix a proposal, so a draft makes at most 1+maxDraftRepairs proposals (and one nudge).
const maxDraftRepairs = 2

// maxDraftIssues bounds the problems sent back at once, and maxDraftDropped the notes a draft carries.
const (
	maxDraftIssues  = 8
	maxDraftDropped = maxBindings + maxDraftNotes
)

// draftIssue is one problem with a proposal. Note is what the person reads when it is left; Fix tells the model what to change, and is empty when only the person can fix it.
type draftIssue struct {
	Code string
	Note string
	Fix  string
	// noted means checking the proposal already put Note in Dropped.
	noted bool
}

// dropFunc records a problem found while checking a proposal: its code, what the model should change (empty when it cannot), and the note.
type dropFunc func(code, fix, format string, args ...any)

// reviewedDraft is a checked proposal and the problems it has.
type reviewedDraft struct {
	d      *Draft
	issues []draftIssue
}

func (r reviewedDraft) fixable() int {
	n := 0
	for _, i := range r.issues {
		if i.Fix != "" {
			n++
		}
	}
	return n
}

func (r reviewedDraft) codes(fixable bool) []string {
	out := []string{}
	for _, i := range r.issues {
		if (i.Fix != "") == fixable {
			out = append(out, i.Code)
		}
	}
	return out
}

// finish turns what is left into notes for the person.
func (r reviewedDraft) finish() *Draft {
	d := r.d
	for _, i := range r.issues {
		if i.noted || i.Note == "" || slices.Contains(d.Dropped, i.Note) || len(d.Dropped) >= maxDraftDropped {
			continue
		}
		d.Dropped = append(d.Dropped, i.Note)
	}
	d.issues = nil
	return d
}

// personSaid reports whether the person's own words hold value.
func (c *draftCatalogue) personSaid(value string) bool {
	v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "#")))
	return v != "" && containsWord(c.said, v)
}

// review checks a proposal as a save would and against the person's words.
func (s *Service) review(ctx context.Context, actor Actor, c *draftCatalogue, p proposedTask, description string) reviewedDraft {
	d := c.check(p, description)
	if err := s.dropStrangers(ctx, actor, d); err != nil {
		log.Debug().Err(err).Msg("Drafting a task: checking who may be named to approve failed")
	}
	issues := slices.Clone(d.issues)
	issues = append(issues, s.saveIssues(ctx, actor, d)...)
	issues = append(issues, c.consistency(p, d, issues)...)
	return reviewedDraft{d: d, issues: issues}
}

// saveIssues runs the save path's own check on the draft as it would be created, so a draft never reaches the person that cannot be saved without them knowing why.
func (s *Service) saveIssues(ctx context.Context, actor Actor, d *Draft) []draftIssue {
	bound := d.actions()
	// In the order a save keeps them, so an error's index names the same binding whether it was found before or after sorting
	slices.SortStableFunc(bound, func(x, y DraftAction) int {
		return cmp.Or(strings.Compare(x.Binding.Source, y.Binding.Source), strings.Compare(x.Binding.Action, y.Binding.Action))
	})
	in := Input{Name: d.Name, Prompt: d.Prompt, Trigger: d.Trigger, ReportsTo: d.ReportsTo}
	for _, a := range bound {
		b := a.Binding
		b.Approvers = slices.Clone(b.Approvers)
		in.Actions = append(in.Actions, b)
	}
	_, err := s.checkNew(ctx, actor, in)
	if err == nil {
		return nil
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		// Not the draft's fault (who it runs as, a database error): the save says so when the person creates the task.
		log.Debug().Err(err).Msg("Drafting a task: the save check failed")
		return nil
	}
	what, fixable := draftField(ve.Field, bound)
	issue := draftIssue{
		Code: "does_not_save",
		Note: sanitizeLine(truncate("It does not save as it stands: "+ve.Message+".", draftNoteRunes)),
	}
	if fixable {
		issue.Fix = sanitizeLine(truncate(fmt.Sprintf("%s does not save: %s. Change it so it does.", what, ve.Message), draftNoteRunes))
	}
	return []draftIssue{issue}
}

var actionField = regexp.MustCompile(`^actions\[(\d+)\](\.(\w+))?`)

// draftField names a save error's field the way the model wrote it, and says whether the model can change it. A write with no approvers named is the person's to settle: the model is told to leave approvers out unless the person named someone.
func draftField(field string, bound []DraftAction) (string, bool) {
	switch {
	case field == "name":
		return "The name", true
	case field == "prompt":
		return "The instructions", true
	case strings.HasPrefix(field, "trigger"):
		return "when", true
	}
	m := actionField.FindStringSubmatch(field)
	if m == nil {
		return "The task", true
	}
	i, _ := strconv.Atoi(m[1])
	if i >= len(bound) {
		return "A tool", true
	}
	b := bound[i].Binding
	return fmt.Sprintf("%s on %s", b.Action, b.Source), !(m[3] == "approvers" && len(b.Approvers) == 0)
}

// --- checks against the person's words ---

// draftDestinations are where people ask results to go, by the plugin that posts there.
var draftDestinations = []struct {
	plugin, name string
	words        []string
}{
	{"discord", "Discord", []string{"discord"}},
	{"slack", "Slack", []string{"slack"}},
	{"teams", "Microsoft Teams", []string{"microsoft teams", "ms teams"}},
	{"telegram", "Telegram", []string{"telegram"}},
	{"mattermost", "Mattermost", []string{"mattermost"}},
}

var (
	channelPattern = regexp.MustCompile(`(?:^|[\s(,])#([a-z][a-z0-9_-]{1,79})`)
	clockPattern   = regexp.MustCompile(`\b([01]?\d|2[0-3]):([0-5]\d)\b`)
	ampmPattern    = regexp.MustCompile(`\b(1[0-2]|0?[1-9])(?:[:.]([0-5]\d))?\s?(am|pm|a\.m\.|p\.m\.)`)
	eventWords     = regexp.MustCompile(`\b(whenever|as soon as|every time|each time|when (?:a|an|any|the) [a-z -]{0,40}(?:fails?|failed|fires?|breaks?|changes?|appears?|crash(?:es|loops?)?|goes down|is down|is unhealthy|finishes|completes))\b`)
	scheduleWords  = regexp.MustCompile(`\b(every (?:day|morning|evening|night|week|weekday|hour|monday|tuesday|wednesday|thursday|friday|saturday|sunday)|daily|weekly|hourly|nightly|each (?:day|morning|evening|week))\b`)
	negation       = regexp.MustCompile(`\b(not|never|don't|dont|do not|without|no)\s+(?:\w+\s+){0,2}$`)
	weekdayNames   = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}
)

// consistency holds a draft to the person's words. Each problem it finds says what to change; one the model cannot fix is only a note. prior are the problems already found, so one cause is reported once.
func (c *draftCatalogue) consistency(p proposedTask, d *Draft, prior []draftIssue) []draftIssue {
	said := c.said
	if strings.TrimSpace(said) == "" {
		return nil
	}
	var out []draftIssue
	add := func(code, fix, format string, args ...any) {
		out = append(out, draftIssue{
			Code: code, Note: sanitizeLine(truncate(fmt.Sprintf(format, args...), draftNoteRunes)),
			Fix: sanitizeLine(truncate(fix, draftNoteRunes)),
		})
	}
	had := func(prefix string) bool {
		return slices.ContainsFunc(append(slices.Clone(prior), out...), func(i draftIssue) bool { return strings.HasPrefix(i.Code, prefix) })
	}
	bound := append(slices.Clone(d.Reads), d.Writes...)
	boundOn := func(match func(src, plugin string) bool) bool {
		return slices.ContainsFunc(bound, func(a DraftAction) bool { return match(a.Binding.Source, a.Plugin) })
	}
	writeOn := func(match func(src, plugin string) bool) bool {
		return slices.ContainsFunc(d.Writes, func(a DraftAction) bool { return match(a.Binding.Source, a.Plugin) })
	}

	// Where results go: a chat the person named is connected and posted to
	flagged := map[string]bool{}
	for _, dest := range draftDestinations {
		if !slices.ContainsFunc(dest.words, func(w string) bool { return containsWord(said, w) }) {
			continue
		}
		onPlugin := func(_, plugin string) bool { return plugin == dest.plugin }
		writes := c.writesOn(func(_ string, t draftTool) bool { return t.plugin == dest.plugin })
		switch {
		case len(writes) == 0:
			add("destination_unavailable", "",
				"The description mentions %s, but nothing here can post to %s for an agent, so results stay in the run until it is connected.", dest.name, dest.name)
		case !writeOn(onPlugin):
			add("destination_unbound", fmt.Sprintf("The description sends results to %s, but no %s write is bound: bind %s with delivers_results.", dest.name, dest.name, strings.Join(writes, " or ")),
				"The description mentions %s, but the draft does not post there.", dest.name)
		}
		flagged[dest.plugin] = true
	}

	// A channel the person named is where a write is limited to
	for _, m := range channelPattern.FindAllStringSubmatch(said, -1) {
		channel := m[1]
		if had("limit_value") || slices.ContainsFunc(d.Writes, func(a DraftAction) bool { return limitedTo(a, channel) }) {
			continue
		}
		if len(c.writesOn(func(_ string, t draftTool) bool { return t.takes(channel) })) == 0 {
			add("channel_unavailable", "", "The description names #%s, but no write here may post there.", channel)
			continue
		}
		add("channel_unbound", fmt.Sprintf("The description names #%s, but no write is limited to it: limit the write that delivers results to %s.", channel, channel),
			"The description names #%s, but the draft does not post there.", channel)
	}

	// A source the person named is one the task uses
	for _, src := range c.Sources {
		name := strings.ToLower(src.Name)
		if len([]rune(name)) < 4 || !containsWord(said, name) || boundOn(func(s, _ string) bool { return s == src.Name }) ||
			(d.Trigger.On != nil && slices.ContainsFunc(d.Trigger.On.Sources, func(s string) bool { return strings.EqualFold(s, src.Name) })) {
			continue
		}
		add("source_unbound", fmt.Sprintf("The description mentions %s, but no tool from it is bound: bind the tools the task needs from %s.", src.Name, src.Name),
			"The description mentions %s, but the draft uses nothing from it.", src.Name)
	}

	// When it runs: an event, a schedule, and the time and days named
	manual := d.Trigger.Type == TriggerManual
	event := eventWords.FindString(said)
	when := had("when_") || had("alerts_")
	switch {
	case when:
	case manual && event != "":
		if len(c.Events) == 0 {
			add("event_unavailable", "", "The description says it starts %q, but nothing here can start an agent when something happens, so it runs when asked.", event)
		} else {
			add("event_missing", fmt.Sprintf("The description says it starts %q, but the draft runs only when asked: set when.type to event, with when.event built from the matching event in the catalogue.", event),
				"The description says it starts %q, but the draft runs when asked.", event)
		}
	case manual && (len(clockTimes(said)) > 0 || scheduleWords.MatchString(said)):
		add("schedule_missing", "The description says when it runs, but the draft has no when.type, so it runs only when asked: set when.type to schedule with when.cron, or to once with when.run_at.",
			"The description says when it runs, but the draft runs when asked.")
	}
	if !when {
		out = append(out, c.timeIssues(p.When, d.Trigger, said)...)
	}

	// A change the person asked for has a write to make it
	for _, verb := range c.writeVerbs() {
		does := func(action, title string) bool { return slices.Contains(toolVerbs(action, title), verb) }
		if !mentions(said, verb) || slices.ContainsFunc(d.Writes, func(a DraftAction) bool { return does(a.Binding.Action, a.Binding.Title) }) {
			continue
		}
		writes := c.writesOn(func(_ string, t draftTool) bool { return does(t.spec.Name, t.spec.Title) && !flagged[t.plugin] })
		if len(writes) == 0 {
			continue
		}
		add("write_unbound", fmt.Sprintf("The description asks the task to %s, but no write that does it is bound: bind %s.", verb, strings.Join(writes, " or ")),
			"The description asks the agent to %s, but the draft cannot.", verb)
	}

	// The instructions and steps use only tools the task is given
	text := strings.ToLower(d.Prompt + "\n" + strings.Join(p.Steps, "\n"))
	for _, key := range c.toolKeys() {
		t := c.tools[key]
		name := t.spec.Name
		if !strings.ContainsAny(name, "_0123456789") || !containsWord(text, strings.ToLower(name)) ||
			slices.ContainsFunc(bound, func(a DraftAction) bool { return a.Binding.Action == name }) {
			continue
		}
		add("tool_unbound", fmt.Sprintf("The instructions use %s, but it is not bound: bind it, or take it out of the instructions.", name),
			"The instructions use %s, which the agent is not given.", name)
	}
	return dedupeIssues(out)
}

// timeIssues compares the times and days the person named with the ones the model proposed, in the person's time zone.
func (c *draftCatalogue) timeIssues(w proposedWhen, tr Trigger, said string) []draftIssue {
	times := clockTimes(said)
	days := weekdays(said)
	var out []draftIssue
	add := func(fix, note string) {
		out = append(out, draftIssue{Code: "schedule_mismatch", Note: sanitizeLine(truncate(note, draftNoteRunes)), Fix: sanitizeLine(truncate(fix, draftNoteRunes))})
	}
	switch tr.Type {
	case TriggerSchedule:
		f := strings.Fields(w.Cron)
		if len(f) != 5 {
			return nil
		}
		if at, ok := cronTimes(f[0], f[1]); ok && len(times) > 0 && !overlaps(at, times) {
			add(fmt.Sprintf("The description says %s, but when.cron %q runs at %s: make them match.", clockList(times), w.Cron, clockList(at)),
				fmt.Sprintf("The description says %s, but the schedule runs at %s.", clockList(times), clockList(at)))
		}
		if run, ok := cronDays(f[4]); ok && len(days) > 0 && (!subset(days, run) || (len(run) == 7 && len(days) < 7)) {
			add(fmt.Sprintf("The description says %s, but when.cron %q runs on %s: make the day of the week match.", dayList(days), w.Cron, dayList(run)),
				fmt.Sprintf("The description says %s, but the schedule runs on %s.", dayList(days), dayList(run)))
		}
	case TriggerOnce:
		if tr.RunAt == nil || len(times) == 0 {
			return nil
		}
		at := tr.RunAt.In(c.loc)
		if got := []int{at.Hour()*60 + at.Minute()}; !overlaps(got, times) {
			add(fmt.Sprintf("The description says %s, but when.run_at is at %s: make them match.", clockList(times), clockList(got)),
				fmt.Sprintf("The description says %s, but the draft runs at %s.", clockList(times), clockList(got)))
		}
	}
	return out
}

// writesOn lists the catalogue's writes that match, as source/action.
func (c *draftCatalogue) writesOn(match func(source string, t draftTool) bool) []string {
	var out []string
	for _, key := range c.toolKeys() {
		t := c.tools[key]
		source, _, _ := strings.Cut(key, "\x00")
		if !t.spec.ReadOnly() && match(source, t) {
			out = append(out, source+"/"+t.spec.Name)
		}
	}
	return out
}

func (c *draftCatalogue) toolKeys() []string {
	keys := make([]string, 0, len(c.tools))
	for k := range c.tools {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// writeVerbs are what the catalogue's writes do (restart, scale, delete), as words a person would use for them.
func (c *draftCatalogue) writeVerbs() []string {
	var out []string
	for _, t := range c.tools {
		if t.spec.ReadOnly() {
			continue
		}
		for _, v := range toolVerbs(t.spec.Name, t.spec.Title) {
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	slices.Sort(out)
	return out
}

// toolVerbs are the first words of a tool's action and title (rollout and restart for rollout_restart, titled Restart), long enough to mean something on their own.
func toolVerbs(action, title string) []string {
	var out []string
	for _, w := range []string{strings.Split(strings.ToLower(action), "_")[0], strings.ToLower(firstWord(title))} {
		if len(w) >= 4 && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

func firstWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return strings.TrimFunc(f[0], func(r rune) bool { return !unicode.IsLetter(r) })
	}
	return ""
}

// takes reports whether a write may be limited to value: a parameter allows it, or takes any text.
func (t draftTool) takes(value string) bool {
	for _, p := range t.spec.Params {
		if allowed := t.allowed[p.Name]; len(allowed) > 0 {
			if slices.ContainsFunc(allowed, func(a string) bool { return strings.EqualFold(strings.TrimPrefix(a, "#"), value) }) {
				return true
			}
			continue
		}
		if len(p.Enum) > 0 {
			if slices.ContainsFunc(p.Enum, func(a string) bool { return strings.EqualFold(strings.TrimPrefix(a, "#"), value) }) {
				return true
			}
			continue
		}
		if strings.Contains(strings.ToLower(p.Name), "channel") {
			return true
		}
	}
	return false
}

func limitedTo(a DraftAction, value string) bool {
	for _, n := range a.Binding.Params {
		if slices.ContainsFunc(n.Values, func(v string) bool { return strings.EqualFold(strings.TrimPrefix(v, "#"), value) }) {
			return true
		}
	}
	return false
}

// mentions reports whether text asks for verb (restart, restarts, restarting), and not as "never restart" or "without restarting".
func mentions(text, verb string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], verb)
		if j < 0 {
			return false
		}
		j += i
		i = j + len(verb)
		if j > 0 && isWordRune(rune(text[j-1])) {
			continue
		}
		rest := text[i:]
		end := strings.IndexFunc(rest, func(r rune) bool { return !isWordRune(r) })
		if end < 0 {
			end = len(rest)
		}
		if suffix := rest[:end]; suffix != "" && !slices.Contains([]string{"s", "es", "ed", "d", "ing", "ting", "ning", "ling"}, suffix) {
			continue
		}
		if !negation.MatchString(text[max(0, j-40):j]) {
			return true
		}
	}
}

// containsWord reports whether text holds word on its own, not inside a longer word or name.
func containsWord(text, word string) bool {
	if word == "" {
		return false
	}
	for i := 0; ; {
		j := strings.Index(text[i:], word)
		if j < 0 {
			return false
		}
		j += i
		end := j + len(word)
		before := j == 0 || !isNameByte(text[j-1])
		after := end == len(text) || !isNameByte(text[end])
		if before && after {
			return true
		}
		i = j + 1
	}
}

func isNameByte(b byte) bool {
	return b == '_' || b == '-' || b >= 0x80 || unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b))
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }

// clockTimes finds the times of day text names, as minutes after midnight.
func clockTimes(text string) []int {
	var out []int
	addTime := func(m int) {
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	for _, m := range ampmPattern.FindAllStringSubmatch(text, -1) {
		h, _ := strconv.Atoi(m[1])
		mins, _ := strconv.Atoi(m[2])
		if h == 12 {
			h = 0
		}
		if strings.HasPrefix(m[3], "p") {
			h += 12
		}
		addTime(h*60 + mins)
	}
	// 08:00 that is not part of 8:00 pm, already read above
	for _, loc := range clockPattern.FindAllStringSubmatchIndex(text, -1) {
		if ampmPattern.MatchString(text[loc[0]:min(len(text), loc[1]+5)]) {
			continue
		}
		h, _ := strconv.Atoi(text[loc[2]:loc[3]])
		mins, _ := strconv.Atoi(text[loc[4]:loc[5]])
		addTime(h*60 + mins)
	}
	if containsWord(text, "noon") || containsWord(text, "midday") {
		addTime(12 * 60)
	}
	if containsWord(text, "midnight") {
		addTime(0)
	}
	return out
}

// weekdays finds the days of the week text names, 0 for Sunday.
func weekdays(text string) []int {
	var out []int
	addDay := func(d int) {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	if containsWord(text, "weekday") || containsWord(text, "weekdays") {
		for d := 1; d <= 5; d++ {
			addDay(d)
		}
	}
	if containsWord(text, "weekend") || containsWord(text, "weekends") {
		addDay(0)
		addDay(6)
	}
	for d, name := range weekdayNames {
		if containsWord(text, name) || containsWord(text, name+"s") {
			addDay(d)
		}
	}
	slices.Sort(out)
	return out
}

// cronTimes are the times of day a cron's minute and hour fields fire at, when both are plain numbers or lists of them.
func cronTimes(minute, hour string) ([]int, bool) {
	var mins, hours []int
	for _, part := range strings.Split(minute, ",") {
		n, ok := cronNumber(part, 59)
		if !ok {
			return nil, false
		}
		mins = append(mins, n)
	}
	for _, part := range strings.Split(hour, ",") {
		n, ok := cronNumber(part, 23)
		if !ok {
			return nil, false
		}
		hours = append(hours, n)
	}
	var out []int
	for _, h := range hours {
		for _, m := range mins {
			out = append(out, h*60+m)
		}
	}
	return out, true
}

// cronDays are the days of the week a cron's last field allows.
func cronDays(field string) ([]int, bool) {
	if field == "*" || field == "?" {
		return []int{0, 1, 2, 3, 4, 5, 6}, true
	}
	set := map[int]bool{}
	for _, part := range strings.Split(field, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, ok := cronNumber(lo, 7)
		if !ok {
			return nil, false
		}
		b := a
		if isRange {
			if b, ok = cronNumber(hi, 7); !ok || b < a {
				return nil, false
			}
		}
		for d := a; d <= b; d++ {
			set[d%7] = true
		}
	}
	out := make([]int, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	slices.Sort(out)
	return out, true
}

func overlaps(a, b []int) bool {
	return slices.ContainsFunc(a, func(x int) bool { return slices.Contains(b, x) })
}

func subset(a, b []int) bool {
	return !slices.ContainsFunc(a, func(x int) bool { return !slices.Contains(b, x) })
}

func clockList(mins []int) string {
	parts := make([]string, 0, len(mins))
	for _, m := range mins {
		parts = append(parts, fmt.Sprintf("%02d:%02d", m/60, m%60))
	}
	return strings.Join(parts, ", ")
}

func dayList(days []int) string {
	if len(days) == 7 {
		return "every day"
	}
	parts := make([]string, 0, len(days))
	for _, d := range days {
		name := weekdayNames[d]
		parts = append(parts, strings.ToUpper(name[:1])+name[1:])
	}
	return strings.Join(parts, ", ")
}

func dedupeIssues(in []draftIssue) []draftIssue {
	var out []draftIssue
	for _, i := range in {
		if !slices.ContainsFunc(out, func(o draftIssue) bool { return o.Code == i.Code && o.Note == i.Note }) {
			out = append(out, i)
		}
	}
	return out
}

// --- asking the model to fix them ---

// repairTurn answers the model's proposal with what it should change. Every call in the reply gets a result, as the API requires; the proposal read gets the list.
func repairTurn(reply *llm.Reply, callID string, r reviewedDraft) llm.Turn {
	var b strings.Builder
	b.WriteString("The draft has problems. Change these and call " + draftToolName + " again with the whole corrected task:\n")
	n := 0
	for _, i := range r.issues {
		if i.Fix == "" {
			continue
		}
		if n == maxDraftIssues {
			break
		}
		n++
		fmt.Fprintf(&b, "%d. %s\n", n, i.Fix)
	}
	b.WriteString("Keep everything else as it was. Never add a tool, source, value, person or team that is not in the catalogue; if something cannot be fixed from the catalogue, leave it and say so in assumptions.")
	// The fixes quote catalogue and proposal names, so hidden characters are dropped before the model reads them.
	text := llm.Scrub(b.String())
	turn := llm.Turn{}
	if callID == "" {
		// The proposal came as text, so there is no call to answer
		turn.Text = text
		return turn
	}
	for _, c := range reply.Calls {
		content := "Only the first proposal was read."
		if c.ID == callID {
			content = text
		}
		turn.Results = append(turn.Results, llm.ToolResult{CallID: c.ID, Content: content, IsError: true})
	}
	return turn
}
