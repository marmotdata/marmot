package tasks

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Changing an agent's instructions changes only what the new words speak of. The model proposes the whole task again, and here what it changed besides is put back: when the task runs unless the words about time or what starts it differ, each tool with its limits and approvals unless a changed word is about it, and the instructions exactly as the person wrote them. Everything put back is checked like any other proposal, so a draft that starts from a task grants nothing more than a new one.

// draftKeep is the task a draft starts from and what the person changed about its words.
type draftKeep struct {
	current DraftCurrent
	// prompt is the person's new instructions, empty when they answered a question too and the model has to work the answer in.
	prompt string
	// added is what the person newly wrote, in lower case.
	added string
	// words are those in only one of the old and the new text.
	words map[string]bool
	// when is set when the new words say another time or event, and approval when they speak differently of approval.
	when, approval bool
}

func newDraftKeep(in DraftInput) *draftKeep {
	if in.Current == nil || strings.TrimSpace(in.Current.Prompt) == "" {
		return nil
	}
	was, now := strings.ToLower(in.Current.Prompt), strings.ToLower(in.Description+"\n"+in.Guidance)
	k := &draftKeep{current: *in.Current, words: map[string]bool{}, when: saysWhen(was) != saysWhen(now) || !slices.Equal(zonesIn(in.Current.Prompt), zonesIn(in.Description+"\n"+in.Guidance)),
		approval: strings.Join(approvalWords.FindAllString(was, -1), " ") != strings.Join(approvalWords.FindAllString(now, -1), " ")}
	if in.Guidance == "" {
		k.prompt = in.Description
	}
	for _, sentence := range sentenceEnd.Split(now, -1) {
		if sentence = strings.TrimSpace(sentence); !strings.Contains(was, sentence) {
			k.added += sentence + ". "
		}
	}
	before, after := telling(was), telling(now)
	for w := range before {
		if !after[w] {
			k.words[w] = true
		}
	}
	for w := range after {
		if !before[w] {
			k.words[w] = true
		}
	}
	return k
}

var (
	approvalWords = regexp.MustCompile(`\b(approv\w*|without asking|ask first)`)
	manualWords   = regexp.MustCompile(`\b(manually|by hand|when (?:asked|i run it|i ask)|only when)\b`)
	// plainWords say nothing of which tool a sentence is about.
	plainWords = []string{"the", "and", "for", "its", "with", "from", "that", "this", "into", "read", "list", "get", "table", "data", "run", "show", "how", "are", "used"}
)

// saysWhen is everything text says of when a task runs, to compare with another text.
func saysWhen(text string) string {
	said := append(scheduleWords.FindAllString(text, -1), eventWords.FindAllString(text, -1)...)
	said = append(said, manualWords.FindAllString(text, -1)...)
	said = append(said, spokenTime.FindAllString(text, -1)...)
	return strings.Join(said, "|") + clockList(clockTimes(text)) + dayList(weekdays(text))
}

// telling are the words of text that say what it is about, in the singular.
func telling(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if w = strings.TrimSuffix(w, "s"); len(w) >= 3 && !slices.Contains(plainWords, w) {
			out[w] = true
		}
	}
	return out
}

// about reports whether a changed word is about one of texts.
func (k *draftKeep) about(texts ...string) bool {
	for w := range telling(strings.Join(texts, " ")) {
		if k.words[w] {
			return true
		}
	}
	return false
}

// proposal puts back what the model changed besides what the person did. A tool it took away stays unless a changed word is about it, and one it added goes.
func (k *draftKeep) proposal(c *draftCatalogue, p proposedTask) proposedTask {
	p.Name = k.current.Name
	if k.prompt != "" {
		p.Instructions = k.prompt
	}
	if !k.when || p.When.Type == whenUnclear {
		p.When = proposedWhen{}
	}
	is := func(t proposedTool, b ActionBinding) bool { return t.Source == b.Source && t.Action == b.Action }
	about := func(source, action string) bool {
		t := c.tools[toolKey(source, action)]
		return k.about(source, action, t.spec.Title, t.plugin)
	}
	var tools []proposedTool
	for _, t := range p.Tools {
		if slices.ContainsFunc(k.current.Actions, func(b ActionBinding) bool { return is(t, b) }) || about(t.Source, t.Action) {
			tools = append(tools, t)
		}
	}
	for _, b := range k.current.Actions {
		if _, offered := c.tools[toolKey(b.Source, b.Action)]; !offered {
			continue
		}
		i := slices.IndexFunc(tools, func(t proposedTool) bool { return is(t, b) })
		if i < 0 {
			if about(b.Source, b.Action) {
				continue
			}
			tools = append(tools, proposedTool{Source: b.Source, Action: b.Action})
			i = len(tools) - 1
		}
		k.limits(&tools[i], b)
	}
	p.Tools = tools
	return p
}

// limits gives a tool that stays its limits and approvals back, but for what a changed word is about.
func (k *draftKeep) limits(t *proposedTool, b ActionBinding) {
	limit := map[string][]string{}
	for name, n := range b.Params {
		if len(n.Values) > 0 {
			limit[name] = n.Values
		}
	}
	for name, values := range t.Limit {
		if k.about(append(slices.Clone(values), limit[name]...)...) {
			limit[name] = values
		}
	}
	t.Limit = limit
	if k.approval {
		return
	}
	t.Approvals, t.NoApproval, t.Approvers = b.Approvals, b.Approvals == 0, nil
	for _, a := range b.Approvers {
		name := a.Username
		if a.Type == ApproverTeam || name == "" {
			name = a.Name
		}
		t.Approvers = append(t.Approvers, proposedApprover{Type: a.Type, Name: name})
	}
}

// draft puts back what a proposal cannot say: the trigger as it was saved where start is set, the least and most a number may be, and that a tool may act on any target.
func (k *draftKeep) draft(d *Draft, start bool) {
	if start {
		if tr, err := validateTrigger(k.current.Trigger); err == nil {
			d.Trigger, d.When = tr, ""
		}
	}
	for _, list := range [][]DraftAction{d.Reads, d.Writes} {
		for i := range list {
			b := &list[i].Binding
			j := slices.IndexFunc(k.current.Actions, func(o ActionBinding) bool { return o.Source == b.Source && o.Action == b.Action })
			if j < 0 {
				continue
			}
			was := k.current.Actions[j]
			b.AnyTarget = was.AnyTarget
			for name, n := range was.Params {
				if n.Min == nil && n.Max == nil {
					continue
				}
				if b.Params == nil {
					b.Params = map[string]ParamNarrowing{}
				}
				b.Params[name] = ParamNarrowing{Values: b.Params[name].Values, Min: n.Min, Max: n.Max}
			}
		}
	}
}
