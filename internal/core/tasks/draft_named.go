package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// What the person named as starting an agent, held to what its trigger can hear. Marmot's own pipelines and the jobs inside another system, such as Airflow's DAGs, are both called pipelines by the people who own them, and each has events of its own: an agent that listens to the one never hears the other, and nobody finds out until the day it stays silent. A name settles which is meant, so it is looked up among Marmot's pipelines and in the catalog and never guessed from the wording around it.

// namedJob is something in the catalog that another system runs, by the name the person gave it.
type namedJob struct {
	name, typ, provider string
	// source is the pipeline it comes through, where the name is that pipeline's own.
	source string
}

// maxNamedLookups bounds the names looked up in the catalog for one draft.
const maxNamedLookups = 6

const (
	codeCannotHear = "event_elsewhere"
	codeTwoNames   = "event_two_names"
	codeNoName     = "event_unknown_name"
	// codeSettledStart is a start Marmot put right itself.
	codeSettledStart = "event_settled"
)

var (
	// startsWhen matches the words for what starts an agent, up to the comma or the end of the sentence. Its first group is the words that also open a condition inside a job.
	startsWhen = regexp.MustCompile(`\b(?:whenever|when|as soon as|every time|each time|any ?time|the (?:moment|minute|second|instant)|upon|on (?:a |any |every |each )?(?:failure|completion|success)|(if|once|after|should|in case|in the event))\b(?:[^,.;:\n]|\.[^\s])*`)
	// runWords are what can be said of a pipeline's run straight after its name.
	runWords      = regexp.MustCompile(`^\W*(?:(?:ever|next|has|have|is|was|does|not|doesn't|didn't|stops?|starts?|just|a|an|run|runs)\W+){0,3}(?:fail|break|broke|crash|error|fall|fell|die[sd]?\b|go(?:es)? (?:down|wrong|red)|went (?:down|wrong|red)|down\b|finish|complet|succeed|succeeded|done\b|end[s ]|ended|load(?:ed|s)|runs?\b)`)
	saysFailed    = regexp.MustCompile(`\b(?:fail\w*|break\w*|broke\w*|crash\w*|error\w*|fall\w* over|fell over|dies|died|go(?:es)? (?:down|wrong|red|bang)|went (?:down|wrong|red|bang)|is down|unsuccessful\w*|trouble|problem\w*)\b`)
	saysSucceeded = regexp.MustCompile(`\b(?:succeed\w*|success\w*)\b`)
	// pipelineNoun is what people call something that runs and moves data, and assetNoun what it is made of or fills, whose failure is another matter.
	pipelineNoun = `(?:pipeline|dag|job|workflow|ingestion|ingest|sync|import|load|loader|flow)s?`
	besideNoun   = regexp.MustCompile(`^\W{0,3}(?:(?:data|ingestion|nightly|daily) )?` + pipelineNoun + `\b`)
	afterNoun    = regexp.MustCompile(`\b` + pipelineNoun + `(?: (?:called|named|for|of))?\W{1,3}$`)
	assetNoun    = regexp.MustCompile(`\b(?:table|view|column|row|record|schema|field|asset|dataset|dashboard|chart|report|topic|bucket|file|deployment|pod|query|queries|test|alert)s?\b`)
	nounPhrase   = regexp.MustCompile(`((?:[\p{L}\d_.\-]+ ){1,3})` + pipelineNoun + `\b|\b` + pipelineNoun + ` (?:called |named )?["'` + "`" + `]?([\p{L}\d_.\-]+)`)
	// writtenName is a word nobody would write but as something's name.
	writtenName = regexp.MustCompile(`[\p{L}\d]+(?:[_\-.][\p{L}\d]+)+`)
	nameParts   = regexp.MustCompile(`[\s_\-.]+`)
	// jobTypes are the catalog's types for what a system runs, in lower case.
	jobTypes = []string{"pipeline", "dag", "job", "workflow", "flow", "dataflow", "notebook", "task"}
)

// oneName is a name with its words joined one way, so that "Nightly Billing" is nightly_billing.
func oneName(s string) string {
	return strings.Trim(nameParts.ReplaceAllString(strings.ToLower(s), " "), " ")
}

// findName is where text has name, its words joined in any way and not part of a longer name, or nil.
func findName(text, name string) []int {
	words := strings.Fields(oneName(name))
	if len(words) == 0 {
		return nil
	}
	for i := range words {
		words[i] = regexp.QuoteMeta(words[i])
	}
	re, err := regexp.Compile(strings.Join(words, `[\s_\-.]+`))
	if err != nil {
		return nil
	}
	for _, at := range re.FindAllStringIndex(text, -1) {
		before := at[0] == 0 || !isNameByte(text[at[0]-1])
		after := at[1] == len(text) || !isNameByte(text[at[1]])
		if before && after {
			return at
		}
	}
	return nil
}

// starting is a clause that says what starts the agent.
type starting struct {
	text string
	// sure is false for an "if" or "once" that may be a step of the job as well.
	sure bool
}

// startings finds what the person said starts the agent. A run they start themselves is none.
func startings(said string) []starting {
	said = askedWords.ReplaceAllString(said, " ")
	var out []starting
	for _, m := range startsWhen.FindAllStringSubmatchIndex(said, -1) {
		s := starting{text: said[m[0]:m[1]], sure: true}
		if m[2] >= 0 {
			before := strings.TrimSpace(said[:m[0]])
			first := !strings.ContainsAny(before, ".;\n")
			joined := strings.HasSuffix(before, " and") || strings.HasSuffix(before, " then") || strings.HasSuffix(before, " but")
			s.sure = first && !joined
		}
		out = append(out, s)
	}
	return out
}

// aboutRuns reports whether what stands around a name says it is a pipeline or what became of its run, and not that it is part of something else.
func aboutRuns(text string, at []int) bool {
	before, after := text[:at[0]], text[at[1]:]
	if besideNoun.MatchString(after) || afterNoun.MatchString(before) || runWords.MatchString(after) {
		return true
	}
	return saysFailed.MatchString(before+" "+after) && !assetNoun.MatchString(before+" "+after)
}

// ownPipelines are the names of Marmot's own pipelines, longest first so that a name inside a longer one is not taken for it.
func (c *draftCatalogue) ownPipelines() []string {
	i := slices.IndexFunc(c.Events, func(e draftEventSource) bool { return e.Kind == SourcePipelines })
	if i < 0 {
		return nil
	}
	out := slices.Clone(c.Events[i].Pipelines)
	slices.SortStableFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// draftJobs looks up in the catalog what the person named as starting the agent, so far as id may see it.
func (s *Service) draftJobs(ctx context.Context, id Identity, cat *draftCatalogue, said string) {
	if s.catalog == nil {
		return
	}
	cat.jobsKnown = true
	ctx = id.Context(ctx)
	var names []string
	add := func(name string) {
		if name = oneName(name); len(name) > 2 && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, st := range startings(strings.ToLower(said)) {
		for _, n := range writtenName.FindAllString(st.text, -1) {
			add(n)
		}
		for _, m := range nounPhrase.FindAllStringSubmatch(st.text, -1) {
			add(m[2])
			words := strings.Fields(m[1])
			for i := len(words) - 1; i >= 0; i-- {
				add(strings.Join(words[i:], " "))
			}
		}
	}
	for _, name := range names[:min(len(names), maxNamedLookups)] {
		f := asset.SearchFilter{Query: name, Limit: 50}
		if !id.NarrowSearch(&f) {
			return
		}
		found, _, _, err := s.catalog.Search(ctx, f, false)
		if err != nil {
			log.Debug().Err(err).Msg("Drafting a task: what starts it could not be looked up in the catalog")
			return
		}
		for _, a := range found {
			if a.Name == nil || len(a.Providers) == 0 || oneName(*a.Name) != name || !slices.Contains(jobTypes, strings.ToLower(a.Type)) {
				continue
			}
			cat.jobs = append(cat.jobs, namedJob{name: *a.Name, typ: a.Type, provider: a.Providers[0]})
		}
	}
}

// namedStart is what the person's words name as starting the agent.
type namedStart struct {
	pipelines []string
	job       *namedJob
	// about is false where the name is there but nothing says its runs are meant.
	about, sure bool
	// mayBeAWord is set where the name is one word that nothing beside it calls a pipeline, so that "when stock runs low" may be about stock and not the pipeline called stock.
	mayBeAWord bool
	clause     string
	// rest is the clause without the names of pipelines, whose words say nothing of what happened.
	rest string
}

// namedAsStart finds what the person named as starting the agent, nil when they named nothing Marmot knows.
func (c *draftCatalogue) namedAsStart() *namedStart {
	for _, st := range startings(c.said) {
		n, called := namedStart{sure: st.sure, clause: st.text}, false
		text := st.text
		for _, p := range c.ownPipelines() {
			at := findName(text, p)
			if at == nil {
				continue
			}
			n.about = n.about || aboutRuns(text, at)
			called = called || strings.Contains(oneName(p), " ") || besideNoun.MatchString(text[at[1]:]) || afterNoun.MatchString(text[:at[0]])
			n.pipelines = append(n.pipelines, p)
			// Taken out, so that the shorter name inside it is not found as well
			text = text[:at[0]] + strings.Repeat("·", at[1]-at[0]) + text[at[1]:]
		}
		slices.Sort(n.pipelines)
		n.mayBeAWord = len(n.pipelines) > 0 && !called
		n.rest = text
		for i := range c.jobs {
			if at := findName(st.text, c.jobs[i].name); at != nil {
				n.job, n.about = &c.jobs[i], n.about || aboutRuns(st.text, at)
				break
			}
		}
		if job := c.jobNamedAs(st.text, n.pipelines); job != nil {
			n.pipelines, n.job, n.mayBeAWord = nil, job, false
		}
		if len(n.pipelines) > 0 || n.job != nil {
			return &n
		}
	}
	return nil
}

// jobNamedAs is the job of another system a name is said to be, where the word beside the name is one that system's events have and Marmot's pipelines do not: "the brightwater DAG" is Airflow's, whatever else is called brightwater.
func (c *draftCatalogue) jobNamedAs(text string, pipelines []string) *namedJob {
	names := slices.Clone(pipelines)
	for _, j := range c.jobs {
		names = append(names, j.name)
	}
	for _, name := range names {
		at := findName(text, name)
		if at == nil {
			continue
		}
		beside := telling(lastWord(text[:at[0]]) + " " + firstWord(strings.TrimSpace(text[at[1]:])))
		for _, es := range c.Events {
			if es.Kind != SourcePlugin {
				continue
			}
			for _, e := range es.Events {
				for w := range telling(e.Name + " " + e.Title) {
					if !beside[w] || w == "pipeline" || !slices.Contains(jobTypes, w) {
						continue
					}
					job := namedJob{name: name, typ: w, provider: es.Plugin}
					if i := slices.IndexFunc(es.Sources, func(s string) bool { return s == name }); i >= 0 {
						job.source = name
					}
					return &job
				}
			}
		}
	}
	return nil
}

func lastWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[len(f)-1]
	}
	return ""
}

// sameSystem reports whether a catalog provider and a plugin are the same system: Azure Data Factory is azuredatafactory.
func sameSystem(provider, plugin string) bool {
	return strings.ReplaceAll(oneName(provider), " ", "") == strings.ReplaceAll(oneName(plugin), " ", "")
}

// speaksOf reports whether the clause has a word of a plugin's event that is not said of any run, such as DAG or deployment.
func (c *draftCatalogue) speaksOf(on *EventTrigger, clause string) bool {
	said := telling(clause)
	words := on.Plugin
	for _, es := range c.Events {
		if es.Kind != on.SourceKind || es.Plugin != on.Plugin {
			continue
		}
		for _, e := range es.Events {
			if slices.ContainsFunc(on.Events, func(x string) bool { trigger, _, _ := strings.Cut(x, "/"); return trigger == e.Name }) {
				words += " " + e.Name + " " + e.Title
			}
		}
	}
	for w := range telling(words) {
		if said[w] && !saysFailed.MatchString(w) && !saysSucceeded.MatchString(w) && !slices.Contains([]string{"finished", "completed", "pipeline"}, w) {
			return true
		}
	}
	return false
}

// hears reports whether a trigger starts on the runs of what was named.
func (c *draftCatalogue) hears(tr Trigger, n *namedStart) bool {
	on := tr.On
	if tr.Type != TriggerEvent || on == nil {
		return false
	}
	switch on.SourceKind {
	case SourcePipelines:
		if len(n.pipelines) == 0 {
			return false
		}
		for _, p := range n.pipelines {
			if len(on.Filter.Pipelines) > 0 && !slices.Contains(on.Filter.Pipelines, p) {
				return false
			}
		}
		// One that waits for success never hears the failure it was made for
		return on.Filter.Result != ResultSucceeded || !saysFailed.MatchString(n.clause)
	case SourcePlugin:
		return (n.job != nil && sameSystem(n.job.provider, on.Plugin)) || c.speaksOf(on, n.rest)
	}
	return false
}

// rightStart is the trigger that hears what was named, nil when the catalogue leaves no single one.
func (c *draftCatalogue) rightStart(n *namedStart) *EventTrigger {
	if len(n.pipelines) > 0 {
		on := &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Pipelines: n.pipelines}}
		// Where the words say neither, it hears every run: too often is seen, silence is not
		if saysFailed.MatchString(n.clause) {
			on.Filter.Result = ResultFailed
		} else if saysSucceeded.MatchString(n.clause) {
			on.Filter.Result = ResultSucceeded
		}
		return on
	}
	for _, es := range c.Events {
		if es.Kind == SourcePlugin && sameSystem(n.job.provider, es.Plugin) && len(es.Events) == 1 && saysFailed.MatchString(n.clause) == saysFailed.MatchString(strings.ReplaceAll(es.Events[0].Name, "_", " ")) {
			on := &EventTrigger{SourceKind: SourcePlugin, Plugin: es.Plugin, Events: []string{es.Events[0].Name}}
			if n.job.source != "" {
				on.Sources = []string{n.job.source}
			}
			return on
		}
	}
	return nil
}

// whatIs names what was named for a note: the pipeline brightwater, or the Airflow DAG nightly_billing.
func (n *namedStart) whatIs() string {
	switch {
	case len(n.pipelines) == 1:
		return "the pipeline " + n.pipelines[0]
	case len(n.pipelines) > 1:
		return "the pipelines " + andList(n.pipelines)
	}
	typ := strings.ToLower(n.job.typ)
	if slices.Contains(titleCapitals, typ) {
		typ = strings.ToUpper(typ)
	}
	return fmt.Sprintf("the %s %s %s", capitalize(n.job.provider), typ, n.job.name)
}

// other names the job of another system that shares a pipeline's name.
func (n *namedStart) other() string {
	return (&namedStart{job: n.job}).whatIs()
}

// startIssues checks that the draft starts on what the person named. One that would never hear it goes back with the trigger that does.
func (c *draftCatalogue) startIssues(tr Trigger) []draftIssue {
	n := c.namedAsStart()
	moved := c.movedTo(tr)
	if n == nil && moved {
		return nil
	}
	if n == nil {
		return c.unknownStart(tr)
	}
	issue := func(code, fix, format string, args ...any) []draftIssue {
		return []draftIssue{{Code: code, Note: sanitizeLine(truncate(fmt.Sprintf(format, args...), draftNoteRunes)), Fix: sanitizeLine(truncate(fix, draftFixRunes))}}
	}
	if moved {
		if !slices.ContainsFunc(startNames(c.keep.current.Trigger), func(name string) bool { return !slices.Contains(startNames(tr), name) }) || insteadWords.MatchString(c.keep.added) {
			return nil
		}
		return issue("event_moved", "", "It starts on %s now and no longer on %s. Change it under When if you only meant to mention it.", andList(startNames(tr)), n.whatIs())
	}
	if c.stays(tr, n) {
		return nil
	}
	if c.hears(tr, n) {
		if len(n.pipelines) == 1 && n.job != nil && !c.speaksOf(tr.On, n.rest) {
			other := strings.TrimSuffix(n.other(), " "+n.job.name)
			if tr.On.SourceKind == SourcePlugin {
				return issue(codeTwoNames, "", "A pipeline of Marmot's and %s are both called %s. This agent listens to %s; change When if you meant the pipeline.", other, n.pipelines[0], other)
			}
			return issue(codeTwoNames, "", "A pipeline of Marmot's and %s are both called %s. This agent listens to Marmot's pipeline; change When if you meant the other.", other, n.pipelines[0])
		}
		return nil
	}
	scheduled := tr.Type == TriggerSchedule || tr.Type == TriggerOnce
	switch {
	case scheduled && (scheduleWords.MatchString(wantedTimes(c.said)) || len(clockTimes(wantedTimes(c.said))) > 0):
		return nil
	case !n.about && (tr.On == nil || tr.On.SourceKind != SourcePipelines):
		// The name is where something else happens: a table appears, an alert fires
		return nil
	}
	right := c.rightStart(n)
	if right == nil {
		return issue(codeCannotHear, fmt.Sprintf("What the description says starts the task is %s, which the draft's when never hears. Use an event of the catalogue that comes from it, or set when to manual and say so in assumptions.", n.whatIs()),
			"Nothing here can start an agent on %s, so this one runs only when someone runs it.", n.whatIs())
	}
	raw, _ := json.Marshal(proposedWhenJSON{Type: TriggerEvent, Event: right})
	return issue(codeCannotHear, fmt.Sprintf("What the description says starts the task is %s, and the draft's when never hears it. Set when to %s, and take out the instructions, steps and tools that are for something else.", n.whatIs(), raw),
		"The description says it starts on %s, which this agent would never hear. Set it under When.", n.whatIs())
}

// startNames are the pipelines and sources a trigger waits for by name.
func startNames(tr Trigger) []string {
	if tr.On == nil {
		return nil
	}
	return append(slices.Clone(tr.On.Sources), tr.On.Filter.Pipelines...)
}

// insteadWords are how a person says that an agent should wait for something else.
var insteadWords = regexp.MustCompile(`\b(?:instead|rather than|watch|switch|swap|change|move|listen|wait|follow|go back|forget|in plaats van|voortaan|statt|stattdessen|en vez de|en lugar de|au lieu|no longer|(?:start|run)s? (?:it )?(?:on|when|after))\b`)

// movedTo reports whether a changed agent waits for what the new words name and it did not before: "watch orders-load instead" stands beside the sentence that named the pipeline it watched until then.
func (c *draftCatalogue) movedTo(tr Trigger) bool {
	if c.keep == nil || tr.Type != TriggerEvent {
		return false
	}
	was, moved := startNames(c.keep.current.Trigger), false
	for _, name := range startNames(tr) {
		switch {
		case slices.Contains(was, name):
		case findName(c.keep.added, name) == nil:
			return false
		default:
			moved = true
		}
	}
	return moved
}

// stays reports whether a changed agent waits for what it did, and the words that name another start are ones it had already when it was saved so.
func (c *draftCatalogue) stays(tr Trigger, n *namedStart) bool {
	if c.keep == nil || !strings.Contains(strings.ToLower(c.keep.current.Prompt), n.clause) {
		return false
	}
	names := startNames(tr)
	return len(names) > 0 && slices.Equal(names, startNames(c.keep.current.Trigger))
}

// notMoved notes a pipeline the new words tell the agent to wait for, where it does not.
func (c *draftCatalogue) notMoved(tr Trigger) []draftIssue {
	if c.keep == nil || tr.On == nil {
		return nil
	}
	was, now := startNames(c.keep.current.Trigger), startNames(tr)
	for _, sentence := range strings.Split(c.keep.added, ". ") {
		if !insteadWords.MatchString(sentence) {
			continue
		}
		for _, p := range c.ownPipelines() {
			if findName(sentence, p) != nil && !slices.Contains(now, p) && !slices.Contains(was, p) {
				note := fmt.Sprintf("The new words name %s, and it still starts %s. Change it under When if %s should start it.", p, tr.On.words(), p)
				return []draftIssue{{Code: "event_not_moved", Note: sanitizeLine(truncate(note, draftNoteRunes))}}
			}
		}
	}
	return nil
}

// proposedWhenJSON is a trigger as propose_task takes it.
type proposedWhenJSON struct {
	Type  string        `json:"type"`
	Event *EventTrigger `json:"event"`
}

// unknownStart notes a name the person gave for what starts the agent that nothing here has, when the draft listens for every run instead.
func (c *draftCatalogue) unknownStart(tr Trigger) []draftIssue {
	if tr.Type != TriggerEvent || tr.On == nil || (tr.On.SourceKind != SourcePipelines && tr.On.SourceKind != SourcePlugin) || !c.jobsKnown {
		return nil
	}
	for _, st := range startings(c.said) {
		for _, name := range writtenName.FindAllString(st.text, -1) {
			at := findName(st.text, name)
			if at == nil || !aboutRuns(st.text, at) || c.knows(name) {
				continue
			}
			return []draftIssue{{Code: codeNoName, Note: sanitizeLine(truncate(fmt.Sprintf("Nothing here is called %s, so check that this agent will hear it: it listens %s.", name, tr.On.words()), draftNoteRunes))}}
		}
	}
	return nil
}

// knows reports whether a name is one of the catalogue's sources.
func (c *draftCatalogue) knows(name string) bool {
	return slices.ContainsFunc(c.Events, func(es draftEventSource) bool {
		return slices.ContainsFunc(append(slices.Clone(es.Sources), es.Plugin), func(s string) bool { return oneName(s) == oneName(name) })
	}) || slices.ContainsFunc(c.CanQuery, func(s string) bool { return oneName(s) == oneName(name) })
}

// settleStart puts right a proposal that still would not hear what the person named after the model was asked to: it listens to that, does what the person wrote and nothing the model built around something else. Without a trigger that is certain it runs when asked. It reports false when the words leave room for doubt, and the note alone stands.
func (c *draftCatalogue) settleStart(p proposedTask, description string) (proposedTask, string, bool) {
	n := c.namedAsStart()
	if n == nil {
		return p, "", false
	}
	if n.mayBeAWord || !n.sure && p.When.Type != TriggerEvent {
		return p, "", false
	}
	// An alert or a table can be about a pipeline, so where the model chose one the note alone stands
	if on := p.When.Event; p.When.Type == TriggerEvent && on != nil && on.SourceKind != SourcePipelines && on.SourceKind != SourcePlugin {
		return p, "", false
	}
	right := c.rightStart(n)
	if right == nil {
		p.When = proposedWhen{Type: TriggerManual}
		return p, fmt.Sprintf("Nothing here can start an agent on %s, so this one runs only when someone runs it.", n.whatIs()), true
	}
	p.When = proposedWhen{Type: TriggerEvent, Event: right}
	p.Instructions, p.Summary, p.Steps, p.Assumptions, p.Questions = description, firstSentence(description), nil, nil, nil
	before := len(p.Tools)
	p.Tools = slices.DeleteFunc(slices.Clone(p.Tools), func(t proposedTool) bool {
		plugin := c.tools[toolKey(t.Source, t.Action)].plugin
		return !slices.Contains(n.pipelines, t.Source) && !containsWord(c.said, strings.ToLower(t.Source)) && (plugin == "" || !containsWord(c.said, strings.ToLower(plugin)))
	})
	tools := ""
	if len(p.Tools) < before {
		tools = " Tools on sources you did not name were taken out."
	}
	return p, fmt.Sprintf("The model had it wait for something else, so Marmot set it to start on %s and kept your own words as its instructions.%s It starts %s.", n.whatIs(), tools, right.words()), true
}

// firstSentence is the first sentence of a text, for a summary.
func firstSentence(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.IndexAny(text, "\n"); i > 0 {
		text = text[:i]
	}
	if i := strings.Index(text, ". "); i > 0 {
		text = text[:i+1]
	}
	return text
}
