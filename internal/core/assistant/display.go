package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Display is what a change's card says: a sentence naming the change, the word on its approve button and one line per field it changes, with the value before and after. It is built from the request that runs and from what the person may read now, never from the model's words, so it cannot say something the request does not do.
type Display struct {
	Title string `json:"title"`
	// DoneTitle is the title once the change has run, such as "Switched to dark mode". Empty keeps Title.
	DoneTitle string        `json:"done_title,omitempty"`
	Verb      string        `json:"verb"`
	Changes   []FieldChange `json:"changes,omitempty"`
	// Whole says the lines are everything the request writes, in full, so they can be shown in place of the request.
	Whole bool `json:"whole,omitempty"`
} // @name AssistantChangeDisplay

// FieldChange is one line of a change's card: a field and its value before and after. Before is empty when there was nothing before or it could not be read, and Field is empty for a line that is only a consequence, such as "3 lose this term".
type FieldChange struct {
	Field  string `json:"field,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after"`
} // @name AssistantFieldChange

// Limits on what a card shows.
const (
	maxValueRunes   = 60
	maxChangeLines  = 8
	maxNamesLookups = 5
)

// describer builds one change's display from its request.
type describer struct {
	ctx    context.Context
	tr     *transport
	p      *preparedCall
	params map[string]string
	body   map[string]any
	// opens is set for a change that takes away a personal data mark, a tag or a glossary term which kept data from models outside the network.
	opens bool
}

// opened is said on the card of such a change.
const opened = "Models outside your network may then be sent this data"

// describeChange builds the card for a change and, where it can be put back by one allowed request, that request. Lookups run as the person, so a name they may not read is never shown.
func describeChange(ctx context.Context, tr *transport, p *preparedCall, params map[string]string) (*Display, *apiCall) {
	d := newDescriber(ctx, tr, p, params)
	disp, undo := d.describe()
	if disp == nil {
		disp = d.fallback()
		undo = nil
	}
	if len(disp.Changes) > maxChangeLines && !disp.Whole {
		more := len(disp.Changes) - (maxChangeLines - 1)
		disp.Changes = append(disp.Changes[:maxChangeLines-1], FieldChange{After: fmt.Sprintf("%d more fields", more)})
	}
	if d.opens {
		disp.Changes = append(disp.Changes, FieldChange{After: opened})
	}
	return disp, undo
}

func newDescriber(ctx context.Context, tr *transport, p *preparedCall, params map[string]string) *describer {
	d := &describer{ctx: ctx, tr: tr, p: p, params: map[string]string{}}
	for k, v := range params {
		d.params[k] = strings.TrimSpace(v)
	}
	if len(p.body) > 0 {
		dec := json.NewDecoder(bytes.NewReader(p.body))
		dec.UseNumber()
		_ = dec.Decode(&d.body) //nolint:errcheck // prepare checked it is a JSON object; anything else describes as no fields
	}
	if d.body == nil {
		d.body = map[string]any{}
	}
	return d
}

// describers build the card of a change a build adds with RegisterOperations, by the operation's name, with the request that puts it back where there is one. An operation with none says what the API's summary says and offers no undo.
var describers = map[string]func(*describer) (*Display, *apiCall){}

func (d *describer) describe() (*Display, *apiCall) {
	id := d.params["id"]
	switch d.p.op.Name {
	case "putUsersPreferences":
		return d.preferences()
	case "postAssetsTagsID", "deleteAssetsTagsID":
		return d.assetTag(d.p.op.Name == "postAssetsTagsID")
	case "putAssetsID":
		return d.assetUpdate()
	case opAddOwner, opRemoveOwner:
		return d.assetOwner(d.p.op.Name == opAddOwner)
	case "postAssetsTermsID", "deleteAssetsTermsID":
		return d.assetTerms(d.p.op.Name == "postAssetsTermsID")
	case "putAssetsFieldAnnotationsID":
		return d.fieldAnnotation(), nil
	case "postGlossary":
		return d.create("glossary term", "Add term", "Added", "Add"), nil
	case "putGlossaryID":
		if n, ok := d.body["name"].(string); ok && !sensitivity.Protects(n) {
			d.opens = sensitivity.Protects(d.termName(id))
		}
		return d.update("glossary term", "/api/v1/glossary/"+url.PathEscape(id))
	case "deleteGlossaryID":
		var total struct {
			Total int `json:"total"`
		}
		d.opens = sensitivity.Protects(d.termName(id))
		var affected []FieldChange
		if d.get("/api/v1/assets/by-glossary-term/"+url.PathEscape(id)+"?limit=1", &total) && total.Total > 0 {
			affected = append(affected, FieldChange{Field: "Assets", After: plural(total.Total, "loses this term", "lose this term")})
		}
		return d.remove("glossary term", "Glossary", "/api/v1/glossary/"+url.PathEscape(id), affected), nil
	case "postProducts":
		return d.create("data product", "Create", "Created", "Create"), nil
	case "putProductsID":
		return d.update("data product", "/api/v1/products/"+url.PathEscape(id))
	case "deleteProductsID":
		var r struct {
			Total int `json:"total"`
		}
		var affected []FieldChange
		if d.get("/api/v1/products/resolved-assets/"+url.PathEscape(id)+"?limit=1", &r) && r.Total > 0 {
			affected = append(affected, FieldChange{Field: "Assets", After: plural(r.Total, "leaves this product", "leave this product")})
		}
		return d.remove("data product", "Data product", "/api/v1/products/"+url.PathEscape(id), affected), nil
	case "postProductsAssetsID", "deleteProductsAssetsIDAssetID":
		return d.productAssets(d.p.op.Name == "postProductsAssetsID")
	case "createSavedQuery":
		return d.create("query", "Save", "Saved", "Save"), nil
	case "updateSavedQuery":
		return d.update("saved query", "/api/v1/query/saved/"+url.PathEscape(id))
	case "deleteSavedQuery":
		return d.remove("saved query", "Saved query", "/api/v1/query/saved/"+url.PathEscape(id), nil), nil
	case opCreateEntry:
		return d.newEntry(), nil
	case "postDocsEntityPages":
		return d.docsPageCreate(), nil
	case "putDocsPage":
		return d.update("page", "/api/v1/docs/pages/"+url.PathEscape(d.params["pageId"]))
	case "putDocsPageMove":
		return d.docsPageMove(), nil
	case "deleteDocsPage":
		return d.remove("page", "Page", "/api/v1/docs/pages/"+url.PathEscape(d.params["pageId"]), nil), nil
	case "postTeams":
		return d.create("team", "Create", "Created", "Create"), nil
	case "putTeamsID":
		return d.update("team", "/api/v1/teams/"+url.PathEscape(id))
	}
	if describe, ok := describers[d.p.op.Name]; ok {
		return describe(d)
	}
	return nil, nil
}

// fallback describes any other change by the operation's own summary and the fields its body sets.
func (d *describer) fallback() *Display {
	verb := "Apply"
	if d.p.op.Effect == EffectRemove {
		verb = "Remove"
	}
	return &Display{Title: d.p.op.Summary, Verb: verb, Changes: diffFields(d.body, nil, nil)}
}

func (d *describer) get(target string, dst any) bool {
	if d.tr == nil {
		return false
	}
	return getJSON(d.ctx, d.tr, target, dst)
}

// record reads a JSON object, or nil when the person may not read it.
func (d *describer) record(target string) map[string]any {
	var out map[string]any
	if !d.get(target, &out) {
		return nil
	}
	return out
}

// --- Preferences

var themeWords = map[string]string{"light": "Light", "dark": "Dark", "auto": "Match your device"}

var languageNames = map[string]string{
	"en": "English", "es": "Spanish", "fr": "French", "de": "German", "it": "Italian", "pt": "Portuguese",
	"pt-br": "Portuguese (Brazil)", "nl": "Dutch", "ja": "Japanese", "zh": "Chinese", "ko": "Korean", "pl": "Polish", "sv": "Swedish",
}

func languageName(tag string) string {
	if n, ok := languageNames[strings.ToLower(tag)]; ok {
		return n
	}
	return tag
}

func (d *describer) preferences() (*Display, *apiCall) {
	next, _ := d.body["preferences"].(map[string]any)
	if len(next) == 0 {
		return nil, nil
	}
	var me struct {
		Preferences map[string]any `json:"preferences"`
	}
	known := d.get("/api/v1/users/me", &me)
	prev := me.Preferences
	undo := map[string]any{}
	undoable := known
	var changes []FieldChange
	var title, verb, done string
	parts := 0

	if v, ok := next["theme"].(string); ok {
		parts++
		before, had := prev["theme"].(string)
		changes = append(changes, FieldChange{Field: "Theme", Before: themeWords[before], After: orRaw(themeWords[v], v)})
		if had {
			undo["theme"] = before
		} else {
			undoable = false
		}
		switch v {
		case "auto":
			title, done = "Match your device's theme", "Now matching your device's theme"
		default:
			title, done = "Switch to "+strings.ToLower(orRaw(themeWords[v], v))+" mode", "Switched to "+strings.ToLower(orRaw(themeWords[v], v))+" mode"
		}
		verb = "Switch"
	}
	if v, ok := next["language"].(string); ok {
		parts++
		before, had := prev["language"].(string)
		b := ""
		if had {
			b = languageName(before)
			undo["language"] = before
		} else {
			undoable = false
		}
		changes = append(changes, FieldChange{Field: "Language", Before: b, After: languageName(v)})
		title, verb, done = "Switch the language to "+languageName(v), "Switch", "Switched the language to "+languageName(v)
	}
	if n, ok := next["notifications"].(map[string]any); ok && len(n) > 0 {
		prevN, _ := prev["notifications"].(map[string]any)
		undoN := map[string]any{}
		// A kind already set the way it is asked for is no change, so the card leaves it out unless there is nothing else to show
		kinds := slices.DeleteFunc(orderedKeys(n), func(kind string) bool {
			was, had := prevN[kind].(bool)
			on, ok := n[kind].(bool)
			return had && ok && was == on
		})
		if len(kinds) == 0 {
			kinds = orderedKeys(n)
		}
		for _, kind := range kinds {
			parts++
			on, _ := n[kind].(bool)
			before := ""
			if b, had := prevN[kind].(bool); had {
				before = onOff(b)
				undoN[kind] = b
			} else {
				undoable = false
			}
			changes = append(changes, FieldChange{Field: capitalise(keyWords(kind)) + " notifications", Before: before, After: onOff(on)})
		}
		// The API keeps the kinds a request leaves out, so only the ones this changes go back
		undo["notifications"] = undoN
		if len(kinds) == 1 {
			on, _ := n[kinds[0]].(bool)
			verb = "Turn " + strings.ToLower(onOff(on))
			title = verb + " " + keyWords(kinds[0]) + " notifications"
			done = "Turned " + strings.ToLower(onOff(on)) + " " + keyWords(kinds[0]) + " notifications"
		} else {
			title, verb, done = "Change your notification settings", "Save", "Changed your notification settings"
		}
	}
	for _, key := range orderedKeys(next) {
		if key == "theme" || key == "language" || key == "notifications" {
			continue
		}
		parts++
		undoable = false
		before := ""
		if b, had := prev[key]; had {
			before = showValue(key, b)
		}
		changes = append(changes, FieldChange{Field: fieldLabel(key), Before: before, After: showValue(key, next[key])})
	}
	if parts != 1 || title == "" {
		title, verb, done = "Change your preferences", "Save", "Changed your preferences"
	}
	disp := &Display{Title: title, Verb: verb, DoneTitle: done, Changes: changes}
	if !undoable {
		return disp, nil
	}
	return disp, &apiCall{Operation: "putUsersPreferences", Body: mustJSON(map[string]any{"preferences": undo})}
}

// --- Assets

type assetView struct {
	ID              string         `json:"id"`
	Name            *string        `json:"name"`
	Description     *string        `json:"description"`
	UserDescription *string        `json:"user_description"`
	Tags            []string       `json:"tags"`
	Metadata        map[string]any `json:"metadata"`
}

func (d *describer) asset(id string) (*assetView, bool) {
	var a assetView
	if !d.get("/api/v1/assets/"+url.PathEscape(id), &a) || a.ID == "" {
		return &a, false
	}
	return &a, true
}

func (a *assetView) name() string {
	if a != nil && a.Name != nil && strings.TrimSpace(*a.Name) != "" {
		return flat(*a.Name)
	}
	return "the asset"
}

func (d *describer) assetTag(add bool) (*Display, *apiCall) {
	tag, _ := d.body["tag"].(string)
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil, nil
	}
	a, known := d.asset(d.params["id"])
	had := false
	after := make([]string, 0, len(a.Tags)+1)
	for _, t := range a.Tags {
		if t == tag {
			had = true
			if !add {
				continue
			}
		}
		after = append(after, t)
	}
	if add && !had {
		after = append(after, tag)
	}
	change := FieldChange{Field: "Tags", After: listOrNone(after)}
	if known {
		change.Before = listOrNone(a.Tags)
	} else {
		change.After = tag
		if !add {
			change.After = "Without " + tag
		}
	}
	var disp *Display
	var undo *apiCall
	if add {
		disp = &Display{Title: "Tag " + a.name() + " as " + tag, Verb: "Add tag", DoneTitle: "Tagged " + a.name() + " as " + tag}
		if known && !had {
			undo = &apiCall{Operation: "deleteAssetsTagsID", PathParams: map[string]string{"id": d.params["id"]}, Body: mustJSON(map[string]string{"tag": tag})}
		}
	} else {
		d.opens = sensitivity.Protects(tag)
		disp = &Display{Title: "Remove the tag " + tag + " from " + a.name(), Verb: "Remove", DoneTitle: "Removed the tag " + tag + " from " + a.name()}
		if known && had {
			undo = &apiCall{Operation: "postAssetsTagsID", PathParams: map[string]string{"id": d.params["id"]}, Body: mustJSON(map[string]string{"tag": tag})}
		}
	}
	disp.Changes = []FieldChange{change}
	return disp, undo
}

func (d *describer) assetUpdate() (*Display, *apiCall) {
	before := d.record("/api/v1/assets/" + url.PathEscape(d.params["id"]))
	a := &assetView{}
	if n := recordName(before); n != "" {
		a.Name = &n
	}
	keys := orderedKeys(d.body)
	disp := &Display{Title: "Update " + a.name(), Verb: "Update", DoneTitle: "Updated " + a.name()}
	if len(keys) == 1 {
		switch keys[0] {
		case "description", "user_description":
			disp = &Display{Title: "Update the description of " + a.name(), Verb: "Update", DoneTitle: "Updated the description of " + a.name()}
		case "name":
			if n, ok := d.body["name"].(string); ok {
				disp = &Display{Title: "Rename " + a.name() + " to " + flat(n), Verb: "Rename", DoneTitle: "Renamed " + a.name() + " to " + flat(n)}
			}
		case "tags":
			disp = &Display{Title: "Change the tags on " + a.name(), Verb: "Save", DoneTitle: "Changed the tags on " + a.name()}
		}
	}
	if tags, ok := d.body["tags"]; ok {
		d.opens = slices.ContainsFunc(asSlice(before["tags"]), func(t any) bool {
			tag, _ := t.(string)
			return sensitivity.Protects(tag) && !slices.Contains(asSlice(tags), t)
		})
	}
	disp.Changes = diffFields(d.body, before, nil)
	return disp, undoStrings("putAssetsID", map[string]string{"id": d.params["id"]}, d.body, before)
}

func (d *describer) termName(id string) string {
	var g namedRecord
	if d.get("/api/v1/glossary/"+url.PathEscape(id), &g) && g.Name != "" {
		return flat(g.Name)
	}
	return ""
}

// termIDs are the glossary terms a change links to an asset, or the one it unlinks.
func (d *describer) termIDs() []string {
	var ids []string
	for _, v := range append(asSlice(d.body["term_ids"]), d.body["term_id"]) {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			ids = append(ids, strings.TrimSpace(s))
		}
	}
	return ids
}

func (d *describer) assetTerms(add bool) (*Display, *apiCall) {
	assetID := d.params["id"]
	a, _ := d.asset(assetID)
	ids := d.termIDs()
	if len(ids) == 0 {
		return nil, nil
	}
	var current []struct {
		TermID   string `json:"term_id"`
		TermName string `json:"term_name"`
	}
	known := d.get("/api/v1/assets/terms/"+url.PathEscape(assetID), &current)
	names := map[string]string{}
	var before []string
	linked := map[string]bool{}
	for _, t := range current {
		names[t.TermID] = t.TermName
		linked[t.TermID] = true
		before = append(before, t.TermName)
	}
	for i, id := range ids {
		if names[id] == "" && i < maxNamesLookups {
			names[id] = d.termName(id)
		}
	}
	label := func(id string) string {
		if n := names[id]; n != "" {
			return n
		}
		return "a term"
	}
	var after []string
	if add {
		after = append(after, before...)
		for _, id := range ids {
			if !linked[id] {
				after = append(after, label(id))
			}
		}
	} else {
		for _, t := range current {
			if t.TermID != ids[0] {
				after = append(after, t.TermName)
			}
		}
		d.opens = sensitivity.Protects(names[ids[0]])
	}
	change := FieldChange{Field: "Glossary terms", After: listOrNone(after)}
	if known {
		change.Before = listOrNone(before)
	} else {
		labels := make([]string, 0, len(ids))
		for _, id := range ids {
			labels = append(labels, label(id))
		}
		change.After = joinNames(labels)
		if !add {
			change.After = "Without " + label(ids[0])
		}
	}
	params := map[string]string{"id": assetID}
	if add {
		title := "Link the term " + label(ids[0]) + " to " + a.name()
		if len(ids) > 1 {
			title = fmt.Sprintf("Link %d glossary terms to %s", len(ids), a.name())
		}
		disp := &Display{Title: title, Verb: "Link", DoneTitle: "Linked " + strings.TrimPrefix(title, "Link "), Changes: []FieldChange{change}}
		if known && len(ids) == 1 && !linked[ids[0]] {
			return disp, &apiCall{Operation: "deleteAssetsTermsID", PathParams: params, Body: mustJSON(map[string]string{"term_id": ids[0]})}
		}
		return disp, nil
	}
	disp := &Display{Title: "Unlink the term " + label(ids[0]) + " from " + a.name(), Verb: "Unlink",
		DoneTitle: "Unlinked the term " + label(ids[0]) + " from " + a.name(), Changes: []FieldChange{change}}
	if known && linked[ids[0]] {
		return disp, &apiCall{Operation: "postAssetsTermsID", PathParams: params, Body: mustJSON(map[string][]string{"term_ids": {ids[0]}})}
	}
	return disp, nil
}

func (d *describer) fieldAnnotation() *Display {
	assetID := d.params["id"]
	a, _ := d.asset(assetID)
	path, _ := d.body["path"].(string)
	schema, _ := d.body["schema"].(string)
	path = flat(path)
	if path == "" {
		return nil
	}
	var current struct {
		Annotations []struct {
			Schema      string  `json:"schema"`
			Path        string  `json:"path"`
			PII         bool    `json:"pii"`
			Certified   bool    `json:"certified"`
			Description *string `json:"description"`
			Terms       []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"glossary_terms"`
		} `json:"annotations"`
	}
	known := d.get("/api/v1/assets/field-annotations/"+url.PathEscape(assetID), &current)
	before := map[string]any{"pii": false, "certified": false, "description": "", "glossary_term_ids": []any{}}
	marked := !known
	kept, terms := d.body["glossary_term_ids"]
	for _, an := range current.Annotations {
		if an.Path == path && an.Schema == schema {
			before["pii"], before["certified"] = an.PII, an.Certified
			if an.Description != nil {
				before["description"] = *an.Description
			}
			marked = an.PII
			names := make([]any, 0, len(an.Terms))
			for _, t := range an.Terms {
				names = append(names, t.Name)
				d.opens = d.opens || terms && sensitivity.Protects(t.Name) && !slices.Contains(asSlice(kept), any(t.ID))
			}
			before["glossary_term_ids"] = names
		}
	}
	if on, said := d.body["pii"].(bool); said && !on && marked {
		d.opens = true
	}
	var changes []FieldChange
	set := map[string]bool{}
	for _, key := range []string{"pii", "certified", "description", "glossary_term_ids"} {
		v, ok := d.body[key]
		if !ok {
			continue
		}
		set[key] = true
		after := showValue(key, v)
		if key == "glossary_term_ids" {
			var names []string
			for i, item := range asSlice(v) {
				id, _ := item.(string)
				n := ""
				if i < maxNamesLookups {
					n = d.termName(id)
				}
				names = append(names, orRaw(n, "a term"))
			}
			after = listOrNone(names)
		}
		if key == "description" && after == "Empty" {
			after = "None"
		}
		c := FieldChange{Field: annotationLabels[key], After: after}
		if known {
			c.Before = showValue(key, before[key])
			if key == "description" && c.Before == "Empty" {
				c.Before = "None"
			}
		}
		changes = append(changes, c)
	}
	where := path + " in " + a.name()
	disp := &Display{Title: "Update the column " + where, Verb: "Update", DoneTitle: "Updated the column " + where}
	if len(set) == 1 {
		switch {
		case set["pii"]:
			if on, _ := d.body["pii"].(bool); on {
				disp = &Display{Title: "Mark " + where + " as personal data", Verb: "Mark", DoneTitle: "Marked " + where + " as personal data"}
			} else {
				disp = &Display{Title: "Clear the personal data mark on " + where, Verb: "Clear", DoneTitle: "Cleared the personal data mark on " + where}
			}
		case set["certified"]:
			if on, _ := d.body["certified"].(bool); on {
				disp = &Display{Title: "Certify " + where, Verb: "Certify", DoneTitle: "Certified " + where}
			} else {
				disp = &Display{Title: "Remove the certification from " + where, Verb: "Remove", DoneTitle: "Removed the certification from " + where}
			}
		case set["description"]:
			disp = &Display{Title: "Describe " + where, Verb: "Save", DoneTitle: "Described " + where}
		}
	}
	disp.Changes = changes
	return disp
}

var annotationLabels = map[string]string{"pii": "Personal data", "certified": "Certified", "description": "Description", "glossary_term_ids": "Glossary terms"}

// --- Things with a name: glossary terms, data products, saved queries, pages and teams

// named is "the glossary term Churn", or "a glossary term" when the name could not be read.
func named(noun, name string) string {
	if name == "" {
		return article(noun) + " " + noun
	}
	return "the " + noun + " " + name
}

func article(noun string) string {
	if noun != "" && strings.ContainsRune("aeiou", rune(noun[0])) {
		return "an"
	}
	return "a"
}

func recordName(r map[string]any) string {
	for _, k := range []string{"name", "title"} {
		if s, ok := r[k].(string); ok && strings.TrimSpace(s) != "" {
			return flat(s)
		}
	}
	return ""
}

func (d *describer) create(noun, verb, doneVerb, titleVerb string) *Display {
	name := recordName(d.body)
	rest := map[string]any{}
	for k, v := range d.body {
		if k != "name" && k != "title" {
			rest[k] = v
		}
	}
	return &Display{
		Title:     titleVerb + " " + named(noun, name),
		Verb:      verb,
		DoneTitle: doneVerb + " " + named(noun, name),
		Changes:   diffFields(rest, nil, nil),
	}
}

func (d *describer) update(noun, target string) (*Display, *apiCall) {
	before := d.record(target)
	name := recordName(before)
	keys := orderedKeys(d.body)
	disp := &Display{Title: "Update " + named(noun, name), Verb: "Update", DoneTitle: "Updated " + named(noun, name)}
	if len(keys) == 1 && (keys[0] == "name" || keys[0] == "title") {
		if n, ok := d.body[keys[0]].(string); ok && name != "" {
			disp = &Display{Title: "Rename " + named(noun, name) + " to " + flat(n), Verb: "Rename", DoneTitle: "Renamed " + named(noun, name) + " to " + flat(n)}
		}
	}
	disp.Changes = diffFields(d.body, before, before)
	var params map[string]string
	if len(d.params) > 0 {
		params = d.params
	}
	return disp, undoStrings(d.p.op.Name, params, d.body, before)
}

func (d *describer) remove(noun, field, target string, affected []FieldChange) *Display {
	name := recordName(d.record(target))
	disp := &Display{Title: "Delete " + named(noun, name), Verb: "Delete", DoneTitle: "Deleted " + named(noun, name)}
	if name != "" {
		disp.Changes = append(disp.Changes, FieldChange{Field: field, Before: name, After: "Deleted"})
	}
	disp.Changes = append(disp.Changes, affected...)
	return disp
}

func (d *describer) productAssets(add bool) (*Display, *apiCall) {
	productID := d.params["id"]
	product := named("data product", recordName(d.record("/api/v1/products/"+url.PathEscape(productID))))
	if !add {
		assetID := d.params["assetId"]
		a, _ := d.asset(assetID)
		disp := &Display{Title: "Remove " + a.name() + " from " + product, Verb: "Remove", DoneTitle: "Removed " + a.name() + " from " + product,
			Changes: []FieldChange{{Field: "Assets", After: a.name() + " leaves this product"}}}
		if in, known := d.inProduct(productID, assetID); !known || !in {
			return disp, nil
		}
		return disp, &apiCall{Operation: "postProductsAssetsID", PathParams: map[string]string{"id": productID}, Body: mustJSON(map[string][]string{"asset_ids": {assetID}})}
	}
	var ids []string
	for _, v := range asSlice(d.body["asset_ids"]) {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			ids = append(ids, strings.TrimSpace(s))
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(ids))
	for i, id := range ids {
		if i >= maxNamesLookups {
			break
		}
		a, _ := d.asset(id)
		names = append(names, a.name())
	}
	list := joinNames(names)
	if len(ids) > len(names) {
		list += fmt.Sprintf(", and %d more", len(ids)-len(names))
	}
	what := names[0]
	if len(ids) > 1 {
		what = fmt.Sprintf("%d assets", len(ids))
	}
	return &Display{Title: "Add " + what + " to " + product, Verb: "Add", DoneTitle: "Added " + what + " to " + product,
		Changes: []FieldChange{{Field: "Assets", After: list}}}, nil
}

// --- Docs pages

func (d *describer) docsPageCreate() *Display {
	entityType, entityID := d.params["entityType"], d.params["entityId"]
	entity := ""
	switch {
	case strings.Contains(entityType, "product"):
		entity = named("data product", recordName(d.record("/api/v1/products/"+url.PathEscape(entityID))))
	case strings.Contains(entityID, "://"):
		var a assetView
		d.get("/api/v1/assets/qualified-name?name="+url.QueryEscape(entityID), &a)
		entity = a.name()
	default:
		a, _ := d.asset(entityID)
		entity = a.name()
	}
	title, _ := d.body["title"].(string)
	page := named("page", flat(title))
	rest := map[string]any{}
	for k, v := range d.body {
		if k != "title" {
			rest[k] = v
		}
	}
	return &Display{Title: "Add " + page + " to " + entity, Verb: "Add page", DoneTitle: "Added " + page + " to " + entity, Changes: diffFields(rest, nil, nil)}
}

func (d *describer) docsPageMove() *Display {
	page := d.record("/api/v1/docs/pages/" + url.PathEscape(d.params["pageId"]))
	title := named("page", recordName(page))
	parentName := func(v any) string {
		id, _ := v.(string)
		if id == "" {
			return "Top level"
		}
		if n := recordName(d.record("/api/v1/docs/pages/" + url.PathEscape(id))); n != "" {
			return n
		}
		return "Another page"
	}
	var changes []FieldChange
	if v, ok := d.body["parent_id"]; ok {
		c := FieldChange{Field: "Under", After: parentName(v)}
		if page != nil {
			c.Before = parentName(page["parent_id"])
		}
		changes = append(changes, c)
	}
	if v, ok := d.body["position"]; ok {
		c := FieldChange{Field: "Position", After: showValue("position", v)}
		if page != nil {
			c.Before = showValue("position", page["position"])
		}
		changes = append(changes, c)
	}
	return &Display{Title: "Move " + title, Verb: "Move", DoneTitle: "Moved " + title, Changes: changes}
}

// --- Field lines and values

// fieldOrder is the order a card lists fields in; the rest follow alphabetically.
var fieldOrder = []string{"name", "title", "emoji", "definition", "description", "user_description", "sql", "source", "content", "tags", "owners", "parent_term_id", "related_term_ids", "metadata"}

var fieldLabels = map[string]string{
	"user_description": "Description", "sql": "SQL", "parent_term_id": "Parent term", "related_term_ids": "Related terms",
	"parent_id": "Under", "term_ids": "Glossary terms", "asset_ids": "Assets",
}

func fieldLabel(key string) string {
	if l, ok := fieldLabels[key]; ok {
		return l
	}
	return capitalise(keyWords(key))
}

// diffFields is a line per field the body sets, with the value before from before when there is a record to read it from. owners names who the body's owners are, where the record already lists them.
func diffFields(body, before, owners map[string]any) []FieldChange {
	keys := orderedKeys(body)
	var out []FieldChange
	known := before != nil
	for _, key := range keys {
		v := body[key]
		if known && emptyValue(v) && emptyValue(before[key]) {
			// A model fills in fields it has nothing for: writing nothing over nothing is no change to show
			continue
		}
		if key == "metadata" {
			if m, ok := v.(map[string]any); ok {
				prev, _ := before["metadata"].(map[string]any)
				for _, k := range orderedKeys(m) {
					c := FieldChange{Field: fieldLabel(k), After: showValue(k, m[k])}
					if known {
						c.Before = valueOrNone(k, prev[k])
					}
					out = append(out, c)
				}
				continue
			}
		}
		c := FieldChange{Field: fieldLabel(key), After: showValue(key, v)}
		if key == "owners" {
			c.After = ownerNames(v, owners)
		}
		if known {
			prev, had := before[key]
			if key == "user_description" && (!had || prev == nil || prev == "") {
				prev = before["description"]
			}
			c.Before = valueOrNone(key, prev)
			if key == "owners" {
				c.Before = ownerNames(prev, before)
			}
		}
		out = append(out, c)
	}
	return out
}

func valueOrNone(key string, v any) string {
	s := showValue(key, v)
	if s == "Empty" {
		return "None"
	}
	return s
}

// ownerNames names a list of owners, by the names the record gives where it has them.
func ownerNames(v any, record map[string]any) string {
	known := map[string]string{}
	for _, o := range asSlice(record["owners"]) {
		if m, ok := o.(map[string]any); ok {
			id, _ := m["id"].(string)
			name, _ := m["name"].(string)
			if id != "" && name != "" {
				known[id] = name
			}
		}
	}
	var names []string
	for _, o := range asSlice(v) {
		m, ok := o.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		switch {
		case known[id] != "":
			names = append(names, known[id])
		case m["name"] != nil && fmt.Sprint(m["name"]) != "":
			names = append(names, flat(fmt.Sprint(m["name"])))
		case m["type"] == "team":
			names = append(names, "a team")
		default:
			names = append(names, "a person")
		}
	}
	return listOrNone(names)
}

// showValue is a value as a card line shows it: short, on one line.
func showValue(key string, v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		s := flat(x)
		if s == "" {
			return "Empty"
		}
		if key == "content" {
			return plural(len(strings.Fields(x)), "word", "words")
		}
		return truncate(s, maxValueRunes)
	case bool:
		return yesNo(x)
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				if n := recordName(m); n != "" {
					parts = append(parts, n)
					continue
				}
			}
			parts = append(parts, showValue("", item))
		}
		return truncate(listOrNone(parts), maxValueRunes)
	case []string:
		return truncate(listOrNone(x), maxValueRunes)
	case map[string]any:
		if n := recordName(x); n != "" {
			return n
		}
		return truncate(string(mustJSON(x)), maxValueRunes)
	}
	return truncate(fmt.Sprint(v), maxValueRunes)
}

// undoStrings is the request that puts back an update whose every field is text the record had: the same operation with the old values. Anything else cannot be put back by one request, and gets none.
func undoStrings(op string, params map[string]string, body, before map[string]any) *apiCall {
	if before == nil || len(body) == 0 {
		return nil
	}
	back := map[string]any{}
	for k, v := range body {
		if emptyValue(v) && emptyValue(before[k]) {
			continue
		}
		if _, ok := v.(string); !ok {
			return nil
		}
		prev, _ := before[k].(string)
		// An empty description people write is the same as none, so a first one can be taken back; other fields may refuse to be emptied
		if prev == "" && (k != "user_description" || !emptyValue(before[k])) {
			return nil
		}
		back[k] = prev
	}
	if len(back) == 0 {
		return nil
	}
	return &apiCall{Operation: op, PathParams: params, Body: mustJSON(back)}
}

// lostDescription is what is wrong with an update that writes an asset's description where it would not last or show: a source writes that field again on its next run, and what people wrote in user_description is shown over it.
func lostDescription(ctx context.Context, tr *transport, p *preparedCall, params map[string]string) spoken {
	if p.op.Name != "putAssetsID" {
		return nil
	}
	var body struct {
		Description string `json:"description"`
	}
	if json.Unmarshal(p.body, &body) != nil || body.Description == "" {
		return nil
	}
	d := &describer{ctx: ctx, tr: tr}
	before := d.record("/api/v1/assets/" + url.PathEscape(params["id"]))
	if emptyValue(before["sources"]) && emptyValue(before["user_description"]) {
		return nil
	}
	return told(notAsked + "description is what the asset's source says about it, which the source writes again on its next run. Make the call again with the text in user_description instead.")
}

// emptyValue reports whether a JSON value holds nothing: null, or an empty text, list or object.
func emptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// --- Small words

func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

func keyWords(key string) string {
	return strings.ToLower(strings.TrimSpace(strings.NewReplacer("_", " ", "-", " ", ".", " ").Replace(key)))
}

func capitalise(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

func yesNo(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}

func onOff(b bool) string {
	if b {
		return "On"
	}
	return "Off"
}

func orRaw(s, raw string) string {
	if s != "" {
		return s
	}
	return raw
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func listOrNone(items []string) string {
	if len(items) == 0 {
		return "None"
	}
	return strings.Join(items, ", ")
}

// joinNames is "a", "a and b" or "a, b and c".
func joinNames(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func orderedKeys[V any](m map[string]V) []string {
	rank := map[string]int{}
	for i, k := range fieldOrder {
		rank[k] = i + 1
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := rank[keys[i]], rank[keys[j]]
		if ri == 0 {
			ri = len(fieldOrder) + 1
		}
		if rj == 0 {
			rj = len(fieldOrder) + 1
		}
		if ri != rj {
			return ri < rj
		}
		return keys[i] < keys[j]
	})
	return keys
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
