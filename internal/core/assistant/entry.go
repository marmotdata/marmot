package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/llm"
)

// A knowledge entry is read by the whole company and its text is often from a chat thread, so its card says everything the request would write, whole and in words, and the model hears of anything Marmot would refuse before the person is asked.

const (
	opCreateEntry = "postKnowledgeEntry"
	// maxEntryLinks bounds how many assets are named on a card, each of which is read. A rule covers more.
	maxEntryLinks = 20
)

// entryTarget is an asset an entry names.
type entryTarget struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Providers []string `json:"providers"`
}

func (a entryTarget) label() string {
	if a.Name == "" {
		return "an asset with the ID " + a.ID
	}
	return a.Name + " (" + strings.Join(append([]string{a.Type}, a.Providers...), ", ") + ")"
}

func readTarget(ctx context.Context, tr *transport, id string) (a entryTarget, ok bool) {
	ok = tr != nil && getJSON(ctx, tr, "/api/v1/assets/"+url.PathEscape(id), &a) && a.ID != "" && a.Name != ""
	return a, ok
}

// idOf is the asset an MRN names, or the id as it is.
func idOf(ctx context.Context, tr *transport, id string) string {
	id = strings.TrimSpace(id)
	var found struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if strings.HasPrefix(id, "mrn://") && getJSON(ctx, tr, "/api/v1/mrn/resolve?mrn="+url.QueryEscape(id), &found) && found.Kind == "asset" {
		return found.ID
	}
	return id
}

// readyEntry puts a new knowledge entry's request in the form its card describes. problem is what the model hears when Marmot would refuse it or the card could not say what it holds.
func readyEntry(ctx context.Context, tr *transport, c *apiCall) (problem spoken) {
	ops, list, err := Operations()
	if err != nil {
		return nil
	}
	if op := lookupOperation(ops, list, c.Operation); op == nil || op.Name != opCreateEntry {
		return nil
	}
	var in notes.CreateInput
	dec := json.NewDecoder(bytes.NewReader(c.Body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return told(notAsked+"the body cannot be read as an entry:\n%s", inTag(err.Error()))
	}
	if in.Owners != nil && len(*in.Owners) > 0 {
		return told(notAsked + "leave owners out. The person asking owns the entry, and others are added with " + opAddOwner + " once it exists.")
	}
	in.Owners = nil
	for _, date := range []**string{&in.EffectiveFrom, &in.ReviewBy, &in.Supersedes} {
		if *date == nil {
			continue
		}
		if v := strings.TrimSpace(**date); v != "" {
			*date = &v
		} else {
			*date = nil
		}
	}
	kind, err := in.Prepare()
	if err != nil {
		return told(notAsked+"the entry is not whole or not valid:\n%s\ngetKnowledgeKinds lists each kind's fields and statuses.", inTag(strings.TrimPrefix(err.Error(), knowledge.ErrInvalid.Error()+": ")))
	}
	if in.Fields, err = knowledge.CheckFields(kind, in.Status, in.Fields); err != nil {
		return told(notAsked+"a field of the entry is not right:\n%s\ngetKnowledgeKinds lists each kind's fields and statuses.", inTag(err.Error()))
	}
	if slices.ContainsFunc(entryTexts(kind, in), func(text string) bool { return llm.CheckNoSureSecrets(text) != nil }) {
		return told(notAsked + "the entry holds a password or key, which the whole company could read. Leave it out and say where it is kept instead.")
	}
	if len(in.Links) > maxEntryLinks {
		return told(notAsked+"link at most %s assets, or use a rule to cover every asset with a tag, of a type or from a provider.", maxEntryLinks)
	}
	seen := map[knowledge.LinkInput]bool{}
	links := make([]knowledge.LinkInput, 0, len(in.Links))
	for _, l := range in.Links {
		l.TargetID = idOf(ctx, tr, l.TargetID)
		if l.Relation = strings.TrimSpace(l.Relation); l.Relation == "" {
			l.Relation = knowledge.RelationAppliesTo
		}
		if _, ok := readTarget(ctx, tr, l.TargetID); !ok {
			return told(notAsked+"there is no asset %s to link to. Find it with search and use its id, or leave the link out.", l.TargetID)
		}
		if !seen[l] {
			seen[l] = true
			links = append(links, l)
		}
	}
	in.Links = links
	if in.Supersedes != nil {
		id := idOf(ctx, tr, *in.Supersedes)
		old, ok := readTarget(ctx, tr, id)
		if other, _ := knowledge.KindOfType(old.Type); !ok || other.ID != kind.ID {
			return told(notAsked+"there is no %s with the id %s for this one to replace. Find it with search_knowledge and use its id, or leave supersedes out.", ownWords(strings.ToLower(kind.Label)), id)
		}
		in.Supersedes = &id
	}
	var same struct {
		ID string `json:"id"`
	}
	if getJSON(ctx, tr, "/api/v1/mrn/resolve?mrn="+url.QueryEscape(notes.MRN(kind, in.Title)), &same) && same.ID != "" {
		return told(notAsked+"a %s called %s already exists, with the id %s. Read it, and either change that one or give this one a title that says how it differs.", ownWords(strings.ToLower(kind.Label)), in.Title, same.ID)
	}
	c.Body = mustJSON(in)
	return nil
}

// entryTexts is every text an entry holds that someone wrote.
func entryTexts(kind knowledge.Kind, in notes.CreateInput) []string {
	texts := []string{in.Title, in.Summary, in.Content}
	for _, f := range kind.Fields {
		texts = append(texts, entryField(f, in.Fields[f.Key]))
	}
	for _, r := range in.Rules {
		texts = append(texts, r.SelectorValue)
	}
	return texts
}

// newEntry is the card of a new knowledge entry, with nothing of it left out or cut.
func (d *describer) newEntry() *Display {
	var in notes.CreateInput
	if json.Unmarshal(d.p.body, &in) != nil {
		return nil
	}
	kind, ok := knowledge.KindByID(in.Kind)
	if !ok {
		return nil
	}
	name := named(strings.ToLower(kind.Label), flat(in.Title))
	disp := &Display{Title: "Add " + name, Verb: "Add entry", DoneTitle: "Added " + name, Whole: true}
	line := func(field, value string) {
		if value != "" {
			disp.Changes = append(disp.Changes, FieldChange{Field: field, After: value})
		}
	}
	line("Title", in.Title)
	line("Kind", kind.Label)
	inForce := false
	for _, s := range kind.Statuses {
		if s.Value != in.Status {
			continue
		}
		inForce = s.State == knowledge.StateCurrent && (in.EffectiveFrom == nil || *in.EffectiveFrom <= time.Now().UTC().Format(time.DateOnly))
		words := "not in force yet"
		switch {
		case inForce:
			words = "in force"
		case s.State == knowledge.StateHistorical:
			words = "no longer in force"
		}
		line("Status", s.Label+", "+words)
	}
	line("Summary", in.Summary)
	for _, f := range kind.Fields {
		line(f.Label, entryField(f, in.Fields[f.Key]))
	}
	for _, r := range knowledge.Relations() {
		var about []string
		for _, l := range in.Links {
			if l.Relation == r.ID {
				a, ok := readTarget(d.ctx, d.tr, l.TargetID)
				if !ok {
					a = entryTarget{ID: l.TargetID}
				}
				about = append(about, a.label())
			}
		}
		for _, rule := range in.Rules {
			if orRaw(rule.Relation, knowledge.RelationAppliesTo) == r.ID {
				words := map[string]string{knowledge.SelectorTag: "tagged ", knowledge.SelectorType: "of the type ", knowledge.SelectorProvider: "from "}
				about = append(about, "every asset "+words[rule.SelectorType]+rule.SelectorValue)
			}
		}
		line("Asset link: "+strings.ToLower(r.Label), strings.Join(about, "\n"))
	}
	if in.Supersedes != nil {
		old, ok := readTarget(d.ctx, d.tr, *in.Supersedes)
		if !ok {
			old = entryTarget{ID: *in.Supersedes}
		}
		then := ", which stays as it is for now"
		if inForce {
			then = ", which is marked superseded"
		}
		line("Replaces", orRaw(old.Name, old.label())+then)
	}
	if in.EffectiveFrom != nil {
		line("In force from", *in.EffectiveFrom)
	}
	if in.ReviewBy != nil {
		line("Review by", *in.ReviewBy)
	}
	line("Owner", "The person who approves it")
	line("Text", in.Content)
	return disp
}

// entryField is the value of one of a kind's own fields in words, with a line for each item of a list and row of a table.
func entryField(f knowledge.Field, v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case []any:
		lines := make([]string, 0, len(x))
		for _, item := range x {
			row, ok := item.(map[string]any)
			if !ok {
				lines = append(lines, fmt.Sprint(item))
				continue
			}
			var cells []string
			for _, c := range f.Columns {
				if cell := entryField(c, row[c.Key]); cell != "" {
					cells = append(cells, c.Label+": "+cell)
				}
			}
			lines = append(lines, strings.Join(cells, "; "))
		}
		return strings.Join(lines, "\n")
	case string:
		for _, o := range f.Options {
			if o.Value == x {
				return o.Label
			}
		}
		return x
	}
	return fmt.Sprint(v)
}
