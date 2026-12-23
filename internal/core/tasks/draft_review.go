package tasks

import (
	"cmp"
	"context"
	"encoding/json"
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
	p      proposedTask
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
	if c.keep != nil && saysNo(p.Request) {
		p.When.Type = whenUnclear
	}
	unclear := p.When.Type == whenUnclear
	if c.keep != nil {
		c.keep.when = c.keep.when || c.movedTo(Trigger{Type: p.When.Type, On: p.When.Event})
		p = c.keep.proposal(c, p)
	}
	d := c.check(p, description)
	if c.keep != nil {
		// Nothing said of a new start leaves the one there is
		c.keep.draft(d, !c.keep.when || unclear)
		if c.keep.when && unclear {
			d.issues = append(d.issues, draftIssue{Code: "when_unclear", Note: "It is not clear when it should run now, so it starts as it did."})
			d.Questions = questions(append([]proposedQuestion{askWhen}, asProposed(d.Questions)...))
		}
	}
	if d.Trigger.Type == TriggerSchedule && len(c.otherZones) > 0 && (c.keep == nil || c.keep.when) {
		var others []string
		for _, z := range c.otherZones {
			others = append(others, zoneWords(z))
		}
		d.issues = append(d.issues, draftIssue{Code: "zone_second", Note: fmt.Sprintf("An agent keeps to one clock, and this one is on %s. For %s, make a second agent.", zoneWords(d.Trigger.TimeZone), andList(others))})
	}
	if name := c.unknownZone; name != "" && (d.Trigger.Type == TriggerSchedule || d.Trigger.Type == TriggerOnce) && (c.keep == nil || c.keep.when) {
		d.issues = append(d.issues, draftIssue{Code: "zone_unknown", Note: fmt.Sprintf("Marmot does not know %s time, so this agent is on %s.", name, zoneWords(d.Trigger.TimeZone))})
	}
	if c.askZone != nil && (d.Trigger.Type == TriggerSchedule || d.Trigger.Type == TriggerOnce) && (c.keep == nil || c.keep.when) {
		d.Questions = questions(append([]proposedQuestion{*c.askZone}, asProposed(d.Questions)...))
	}
	if err := s.dropStrangers(ctx, actor, d); err != nil {
		log.Debug().Err(err).Msg("Drafting a task: checking who may be named to approve failed")
	}
	issues := slices.Clone(d.issues)
	issues = append(issues, s.saveIssues(ctx, actor, d)...)
	issues = append(issues, c.consistency(p, d, issues)...)
	return reviewedDraft{d: d, p: p, issues: issues}
}

// settled is the best draft with what Marmot puts right itself once the model had its turns: a start the agent would never hear.
func (s *Service) settled(ctx context.Context, actor Actor, c *draftCatalogue, best reviewedDraft, in DraftInput) reviewedDraft {
	if !slices.Contains(append(best.codes(true), best.codes(false)...), codeCannotHear) {
		return best
	}
	description := strings.TrimSpace(in.Description + "\n" + in.Guidance)
	p, note, ok := c.settleStart(best.p, description)
	if !ok {
		return best
	}
	next := s.review(ctx, actor, c, p, description)
	next.issues = slices.DeleteFunc(next.issues, func(i draftIssue) bool { return i.Code == codeCannotHear })
	next.issues = append(next.issues, draftIssue{Code: codeSettledStart, Note: sanitizeLine(truncate(note, draftNoteRunes))})
	return next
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

// WhyUnsaved is what a save of the draft would refuse it for now, in words for the person, and empty when it would go through as far as the draft itself goes.
func (s *Service) WhyUnsaved(ctx context.Context, actor Actor, d *Draft) string {
	var ve *ValidationError
	if _, err := s.checkNew(ctx, actor, d.Input()); errors.As(err, &ve) {
		return capitalize(strings.TrimSuffix(ve.Words(), ".")) + "."
	}
	return ""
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

// happens are the words people use for something that starts an agent.
const happens = `fails?|failed|fires?|breaks?|changes?|appears?|crash(?:es|loops?)?|goes down|is down|is unhealthy|finishes|completes|calls|arrives|comes in|turns up|shows up|is (?:created|added|deleted|removed|dropped)`

// settles finds instructions to report that something cannot be known, but for what to do if it turns out so.
func settles(prompt string) string {
	for _, sentence := range strings.FieldsFunc(prompt, func(r rune) bool { return r == '.' || r == '\n' || r == ';' }) {
		if m := settleWords.FindString(sentence); m != "" && !conditional.MatchString(sentence) {
			return m
		}
	}
	return ""
}

// kept reports whether a tool is one the task had already.
func (c *draftCatalogue) kept(b ActionBinding) bool {
	return c.keep != nil && slices.ContainsFunc(c.keep.current.Actions, func(o ActionBinding) bool { return o.Source == b.Source && o.Action == b.Action })
}

type draftDestination struct {
	plugin, name string
	words        []string
}

// draftDestinations are where people ask results to go, by the plugin that posts there.
var draftDestinations = []draftDestination{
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
	// spokenPart is a time such as "half past 6 pm", whose hour alone is not the time.
	spokenPart = regexp.MustCompile(`\b(?:half(?:[ -]past)?|(?:quarter|five|ten|twenty|twenty[ -]five|\d{1,2} minutes?) (?:past|after|to|before)) \d{1,2}(?:\s?(?:am|pm|a\.m\.|p\.m\.)|(?: o'clock)? (?:in the|at night))`)
	// partPattern is an hour with its part of the day in words, as in "6 in the evening".
	partPattern = regexp.MustCompile(`\b(1[0-2]|0?[1-9])(?:[:.]([0-5]\d))?(?: o'clock)? (?:in the (morning|afternoon|evening)|at (night))\b`)
	// spokenTime is a time said in words. It only tells that a time was said: which one is for the model to read.
	spokenTime    = regexp.MustCompile(`\b(?:half(?:[ -]past)?|quarter (?:past|after|to|before)) (?:\d{1,2}|(?:one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b)|\bom (?:half|kwart (?:voor|over)) [\p{L}\d]+|\b(?:halb|viertel (?:vor|nach)) [\p{L}\d]+|\blas? [\p{L}\d]+ (?:y media|y cuarto|menos cuarto)\b`)
	eventWords    = regexp.MustCompile(`\b(whenever|as soon as|every time|each time|when (?:a|an|any|the|our|my|new|one|some) [a-z -]{0,40}(?:` + happens + `))\b|(?:^|[.\n] *)if (?:a|an|any|the|our|my) [a-z -]{0,40}(?:` + happens + `)\b`)
	scheduleWords = regexp.MustCompile(`\b(?:(?:every|each) (?:other |single |few |second |\d{1,3} |two |three |four |six |ten |fifteen |thirty )?(?:minute|hour|day|morning|afternoon|evening|night|week|weekday|weekend|month|quarter|` + strings.Join(weekdayNames, "|") + `)s?|daily|weekly|hourly|nightly|monthly|(?:once|twice) (?:a|an|per|every) (?:hour|day|week|month)|on (?:weekday|weekend|` + strings.Join(weekdayNames, "|") + `)s|(?:first|last|\d{1,2}(?:st|nd|rd|th))(?: day)? of (?:the|each|every) month)\b`)
	postWords     = regexp.MustCompile(`\b(?:post|send|message|share|publish|channel|chat|notify)\w*\b|#[a-z]`)
	settleWords   = regexp.MustCompile(`(?i)\b(?:say|state|note|record|report|mention|explain|include|tell)\b[^.\n]{0,80}\b(?:can ?not|can't|could not|couldn't|unknown|not available|unavailable)\b`)
	conditional   = regexp.MustCompile(`(?i)\b(?:if|when|where|whenever|unless|any|anything|whatever)\b`)
	negation      = regexp.MustCompile(`\b(not|never|don't|dont|do not|without|no)\s+(?:\w+\s+){0,2}$`)
	weekdayNames  = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}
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
			Fix: sanitizeLine(truncate(fix, draftFixRunes)),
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
		if c.reportsToChannel(d, func(ch draftChannel) bool { return ch.provider == dest.plugin }) {
			flagged[dest.plugin] = true
			continue
		}
		if !slices.ContainsFunc(dest.words, func(w string) bool { return containsWord(said, w) }) {
			continue
		}
		onPlugin := func(_, plugin string) bool { return plugin == dest.plugin }
		writes := c.writesOn(func(_ string, t draftTool) bool {
			return t.plugin == dest.plugin && sendsWords.MatchString(t.spec.Name)
		})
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
		if c.reportsToChannel(d, func(ch draftChannel) bool { return strings.EqualFold(ch.Name, "#"+channel) }) {
			continue
		}
		if had("limit_value") || slices.ContainsFunc(d.Writes, func(a DraftAction) bool { return limitedTo(a, channel) }) {
			continue
		}
		if len(c.channelsCalled(channel)) > 1 {
			if !had("reports_to_unknown") {
				add("channel_unbound", "", "More than one channel is called #%s, so choose where the results go.", channel)
			}
			continue
		}
		if len(c.channelsCalled(channel)) == 1 {
			add("channel_unbound", fmt.Sprintf("The description names #%s, which is one of the catalogue's channels: give it as reports_to_team.", channel),
				"The description names #%s, but the draft does not post there.", channel)
			continue
		}
		if len(c.writesOn(func(_ string, t draftTool) bool { return t.takes(channel) })) == 0 {
			add("channel_unavailable", "", "The description names #%s, but no write here may post there.", channel)
			continue
		}
		add("channel_unbound", fmt.Sprintf("The description names #%s, but no write is limited to it: limit the write that delivers results to %s.", channel, channel),
			"The description names #%s, but the draft does not post there.", channel)
	}

	// A source the person named is one the task uses, but for the one it no longer waits for
	var left []string
	if c.movedTo(d.Trigger) {
		left = startNames(c.keep.current.Trigger)
	}
	for _, src := range c.Sources {
		name := strings.ToLower(src.Name)
		// One that can be queried needs no tool of its own
		if len([]rune(name)) < 4 || !containsWord(said, name) || slices.Contains(c.CanQuery, src.Name) || slices.Contains(left, src.Name) || boundOn(func(s, _ string) bool { return s == src.Name }) ||
			(d.Trigger.On != nil && slices.ContainsFunc(append(slices.Clone(d.Trigger.On.Sources), d.Trigger.On.Filter.Pipelines...), func(s string) bool { return strings.EqualFold(s, src.Name) })) {
			continue
		}
		add("source_unbound", fmt.Sprintf("The description mentions %s, but no tool from it is bound: bind the tools the task needs from %s.", src.Name, src.Name),
			"The description mentions %s, but the draft uses nothing from it.", src.Name)
	}

	// A read that is off makes the agent wait, where it could have queried the source instead
	for _, a := range d.Reads {
		b := a.Binding
		if c.tools[toolKey(b.Source, b.Action)].off && slices.Contains(c.CanQuery, b.Source) && !c.kept(b) {
			add("read_switched_off", fmt.Sprintf("%s on %s is switched off, so the task would do nothing until someone switches it on, and it can already run SQL on %s. Take %s out and have the instructions query %s for what was asked, unless only that tool has the answer.", b.Action, b.Source, b.Source, b.Action, b.Source), "")
		}
	}

	// A post somewhere nobody asked for: the result reaches the person without it
	for _, a := range d.Writes {
		sends := a.DeliversResults || (sendsWords.MatchString(a.Binding.Action) && slices.ContainsFunc(draftDestinations, func(d draftDestination) bool { return d.plugin == a.Plugin }))
		if sends && !postWords.MatchString(said) && !containsWord(said, a.Plugin) && !containsWord(said, strings.ToLower(a.Binding.Source)) && !c.kept(a.Binding) {
			add("delivery_unasked", fmt.Sprintf("The description does not ask to post anywhere, and the person gets the result without it: take %s out of tools, and out of the instructions, steps and questions.", a.Binding.Action),
				"The draft posts to %s, which the description does not ask for.", a.Binding.Source)
		}
	}

	// Instructions that settle for no answer, where the agent can look
	if m := settles(d.Prompt); m != "" && len(c.CanQuery) > 0 {
		add("settles", fmt.Sprintf("The instructions say %q, but the agent can query %s, search the catalog with its owners and read knowledge and pipeline runs. Say where to look instead.", m, strings.Join(c.CanQuery, ", ")), "")
	}

	out = append(out, c.basisIssues(d.Prompt, said)...)
	out = append(out, c.weekIssues(d.Prompt)...)
	out = append(out, c.moneyIssues(d.Prompt)...)

	if estimateWords.MatchString(d.Prompt) && !estimateWords.MatchString(said) && len(c.CanQuery) > 0 {
		add("estimates", fmt.Sprintf("The instructions ask for an estimate, which the person did not: have them get the exact number with a query on %s.", strings.Join(c.CanQuery, " or ")), "")
	}

	// When it runs: an event, a schedule, and the time and days named
	manual := d.Trigger.Type == TriggerManual
	event := eventWords.FindString(askedWords.ReplaceAllString(said, " "))
	when := had("when_") || had("alerts_")
	out = append(out, c.notMoved(d.Trigger)...)
	if !had("alerts_") && (c.keep == nil || c.keep.when) {
		out = append(out, c.startIssues(d.Trigger)...)
	}
	switch {
	case when, had(codeCannotHear), c.keep != nil && !c.keep.when:
	case manual && event != "":
		if len(c.Events) == 0 {
			add("event_unavailable", "", "The description says it starts %q, but nothing here can start an agent when something happens, so it runs when asked.", event)
		} else {
			add("event_missing", fmt.Sprintf("The description says it starts %q, but the draft runs only when asked: set when to the matching event in the catalogue, written like %s. If only a person starts it, leave it as it is.", event, c.eventExample()),
				"The description says it starts %q, but the draft has no event for it, so it runs only when someone runs it. Set it under When.", event)
		}
	case manual && (len(clockTimes(wantedTimes(said))) > 0 || spokenTime.MatchString(wantedTimes(said)) || scheduleWords.MatchString(wantedTimes(said))):
		add("schedule_missing", "The description says when it runs, but the draft has no when.type, so it runs only when asked: set when to its schedule, written like {\"type\":\"schedule\",\"cron\":\"0 8 * * *\"}, or for one time like {\"type\":\"once\",\"run_at\":\"2027-01-31T08:00\"}.",
			"The description says when it runs, but the draft has no schedule for it, so it runs only when someone runs it. Set it under When.")
	}
	if !when && (c.keep == nil || c.keep.when) {
		out = append(out, c.timeIssues(p.When, d.Trigger, said)...)
	}

	// A change the person asked for has a write to make it. What starts the task is no request: "when a table is deleted" asks for nothing to be deleted
	asked := startClause.ReplaceAllString(said, " ")
	for _, verb := range c.writeVerbs() {
		does := func(action, title string) bool { return slices.Contains(toolVerbs(action, title), verb) }
		if !mentions(asked, verb) || slices.ContainsFunc(d.Writes, func(a DraftAction) bool { return does(a.Binding.Action, a.Binding.Title) }) {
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
		add("tool_unbound", fmt.Sprintf("The instructions use %s, but it is not bound: add {\"source\":%q,\"action\":%q} to tools, or take it out of the instructions.", name, strings.SplitN(key, "\x00", 2)[0], name),
			"The instructions use %s, which the agent is not given.", name)
	}
	return dedupeIssues(out)
}

// startClause matches the words for what starts a task, up to the comma or the end of the sentence.
var startClause = regexp.MustCompile(`\b(?:whenever|when|as soon as|every time|each time|once|after|if)\b[^,.;:\n]*`)

// estimateWords matches instructions that make do with a rough number.
var estimateWords = regexp.MustCompile(`(?i)\b(?:estimat(?:e|es|ed|ing|ion)|approximate(?:ly)?)\b`)

// askedWords matches words for a run that a person starts, which wait for no event.
var askedWords = regexp.MustCompile(`\b(?:whenever|when|every time|each time|as soon as|if) (?:i|we|you|someone|somebody|anyone) (?:asks?|says?|tells?|wants?|needs?|runs?|starts?|press(?:es)?|clicks?)\b`)

// sendsWords matches the name of a tool that posts something somewhere, whether or not the model marked it as delivering the result.
var sendsWords = regexp.MustCompile(`^(post|send)_`)

// eventExample is a trigger as it is written, on the catalogue's event that shares most words with what the person said.
func (c *draftCatalogue) eventExample() string {
	said := telling(c.said)
	best, example := -1, ""
	for _, es := range c.Events {
		for _, e := range es.Events {
			n := 0
			for w := range telling(strings.Join([]string{es.Plugin, e.Name, strings.ReplaceAll(e.Name, "_", " "), e.Title}, " ")) {
				if said[w] {
					n++
				}
			}
			if n > best {
				raw, _ := json.Marshal(map[string]any{"type": TriggerEvent, "event": map[string]any{"source_kind": es.Kind, "plugin": es.Plugin, "events": []string{e.Name}}})
				best, example = n, string(raw)
			}
		}
	}
	return example
}

// timeIssues compares the times and days the person named with the ones the model proposed, in the person's time zone.
func (c *draftCatalogue) timeIssues(w proposedWhen, tr Trigger, said string) []draftIssue {
	said = wantedTimes(said)
	times := clockTimes(said)
	days := weekdays(said)
	var out []draftIssue
	add := func(fix, note string) {
		out = append(out, draftIssue{Code: "schedule_mismatch", Note: sanitizeLine(truncate(note, draftNoteRunes)), Fix: sanitizeLine(truncate(fix, draftFixRunes))})
	}
	switch tr.Type {
	case TriggerSchedule:
		f := strings.Fields(w.Cron)
		if len(f) != 5 {
			return nil
		}
		fix, note, several := severalTimes(w.Cron, said)
		if several {
			out = append(out, draftIssue{Code: "schedule_second", Note: sanitizeLine(truncate(note, draftNoteRunes)), Fix: sanitizeLine(truncate(fix, draftFixRunes))})
			if _, perDay := listedTimes(said); perDay {
				return out
			}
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

// mentions reports whether text asks for verb (restart, restarts, restarting), and not as "never restart" or "without restarting". One that was restarted is something that happened.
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
		if suffix := rest[:end]; suffix != "" && !slices.Contains([]string{"s", "es", "ing", "ting", "ning", "ling"}, suffix) {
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
	text = spokenPart.ReplaceAllString(text, " ")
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
	for _, m := range partPattern.FindAllStringSubmatch(text, -1) {
		h, _ := strconv.Atoi(m[1])
		mins, _ := strconv.Atoi(m[2])
		h %= 12
		// 2 at night is before the morning, 10 at night is after the evening
		if m[3] == "afternoon" || m[3] == "evening" || m[4] == "night" && h >= 6 {
			h += 12
		}
		addTime(h*60 + mins)
	}
	// 08:00 that is not part of 8:00 pm or 8:00 in the evening, already read above
	for _, loc := range clockPattern.FindAllStringSubmatchIndex(text, -1) {
		if at := partPattern.FindStringIndex(text[loc[0]:]); at != nil && at[0] == 0 {
			continue
		}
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
