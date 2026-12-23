package tasks

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Reading the model's proposal loosely. Models, smaller ones most of all, often bend the tool's schema: a list written as one string, a number as text, a single object where a list was asked for, the whole input sent as a JSON string. Only the shape is loosened here; every value is still checked against the catalogue afterwards. A field that cannot be read is left empty, so one malformed optional field never loses the whole draft. Only input that is not an object at all is refused.

var errNotAnObject = errors.New("the proposal is not a JSON object")

// UnmarshalJSON reads a proposal, taking each field as loosely as its meaning allows.
func (p *proposedTask) UnmarshalJSON(b []byte) error {
	obj, err := looseObject(b)
	if err != nil {
		return err
	}
	*p = proposedTask{
		Request:      looseText(obj["is_request"], " "),
		Name:         looseText(obj["name"], " "),
		Summary:      looseText(obj["summary"], " "),
		Steps:        looseList(obj["steps"]),
		Instructions: looseText(obj["instructions"], "\n"),
		When:         looseWhen(obj["when"]),
		ReportsTo:    looseText(obj["reports_to_team"], " "),
		Assumptions:  looseList(obj["assumptions"]),
	}
	for _, raw := range looseItems(obj["tools"]) {
		if t, ok := looseTool(raw); ok {
			p.Tools = append(p.Tools, t)
		}
	}
	for _, raw := range looseItems(obj["questions"]) {
		var q proposedQuestion
		if json.Unmarshal(raw, &q) == nil {
			p.Questions = append(p.Questions, q)
		}
	}
	return nil
}

// UnmarshalJSON also takes a bare string: smaller models often write a question as text, and one loose question must not lose the whole draft.
func (q *proposedQuestion) UnmarshalJSON(b []byte) error {
	var text string
	if err := json.Unmarshal(b, &text); err == nil {
		*q = proposedQuestion{Question: text}
		return nil
	}
	obj, err := looseObject(b)
	if err != nil {
		return err
	}
	*q = proposedQuestion{Question: looseText(obj["question"], " "), Options: looseList(obj["options"])}
	if q.Question == "" {
		q.Question = looseText(obj["text"], " ")
	}
	return nil
}

// looseObject reads an object, or a string holding one.
func looseObject(b []byte) (map[string]json.RawMessage, error) {
	for range 2 {
		var obj map[string]json.RawMessage
		if json.Unmarshal(b, &obj) == nil && obj != nil {
			return obj, nil
		}
		var s string
		if json.Unmarshal(b, &s) != nil || !strings.HasPrefix(strings.TrimSpace(s), "{") {
			break
		}
		b = []byte(s)
	}
	return nil, errNotAnObject
}

// looseItems reads a list, or one item where a list was asked for.
func looseItems(raw json.RawMessage) []json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) == nil {
		return items
	}
	// A list sent as a string holding JSON
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if t := strings.TrimSpace(s); strings.HasPrefix(t, "[") && json.Unmarshal([]byte(t), &items) == nil {
			return items
		}
	}
	return []json.RawMessage{raw}
}

// textKeys are the fields of an object that hold what it is about, where text was asked for.
var textKeys = []string{"name", "event", "event_name", "id", "text", "step", "title", "value", "description", "label"}

// looseText reads text: a string, a number or true and false as written, or a list of them joined by sep.
func looseText(raw json.RawMessage, sep string) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return ""
		}
		parts := make([]string, 0, len(items))
		for _, item := range items {
			if t := strings.TrimSpace(looseText(item, sep)); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, sep)
	case '{':
		// {"name": "webhook.received"} where a name was asked for
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return ""
		}
		for _, key := range textKeys {
			if v := bytes.TrimSpace(obj[key]); len(v) > 0 && v[0] == '"' {
				return looseText(v, sep)
			}
		}
		return ""
	case 'n':
		return ""
	default:
		return string(raw)
	}
}

// looseList reads a list of short texts: a list, or one string with an item on each line, with any bullets or numbers taken off.
func looseList(raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] != '[' {
		text := looseText(raw, "\n")
		var out []string
		for _, line := range strings.Split(text, "\n") {
			if line = trimBullet(line); line != "" {
				out = append(out, line)
			}
		}
		return out
	}
	var out []string
	for _, item := range looseItems(raw) {
		if t := looseText(item, " "); strings.TrimSpace(t) != "" {
			out = append(out, t)
		}
	}
	return out
}

func trimBullet(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "-*•")
	if i := strings.IndexAny(s, ".)"); i > 0 && i <= 2 {
		if _, err := strconv.Atoi(s[:i]); err == nil {
			s = s[i+1:]
		}
	}
	return strings.TrimSpace(s)
}

// looseInt reads a whole number, written as a number or as text.
func looseInt(raw json.RawMessage) int {
	t := strings.TrimSpace(looseText(raw, ""))
	if n, err := strconv.Atoi(t); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil && f == float64(int(f)) {
		return int(f)
	}
	return 0
}

// looseBool reads true, written as true, "true", "yes" or 1.
func looseBool(raw json.RawMessage) bool {
	switch strings.ToLower(strings.TrimSpace(looseText(raw, ""))) {
	case "true", "yes", "1":
		return true
	}
	return false
}

// saysNo reads a no written as no, "No." or false.
func saysNo(s string) bool {
	s = strings.ToLower(strings.Trim(s, " ."))
	return s == "no" || s == "false"
}

// looseWhen reads when a task runs: an object, or only its type, or a cron expression on its own.
func looseWhen(raw json.RawMessage) (w proposedWhen) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		text := strings.TrimSpace(looseText(raw, " "))
		switch t := strings.ToLower(text); {
		case t == TriggerManual || t == TriggerSchedule || t == TriggerOnce || t == TriggerEvent || t == whenUnclear:
			return proposedWhen{Type: t}
		case len(strings.Fields(t)) == 5:
			if _, err := parseCron(t); err == nil {
				return proposedWhen{Type: TriggerSchedule, Cron: t}
			}
		}
		return proposedWhen{Summary: text}
	}
	obj, err := looseObject(raw)
	if err != nil {
		return proposedWhen{}
	}
	if inner := bytes.TrimSpace(obj["schedule"]); len(inner) > 0 && inner[0] == '{' {
		// {"schedule": {"cron": "0 8 * * *"}}
		if w := looseWhen(inner); w.Type != "" {
			w.Summary = cmp.Or(looseText(obj["summary"], " "), w.Summary)
			return w
		}
	}
	w = proposedWhen{
		Type:    strings.ToLower(strings.TrimSpace(looseText(obj["type"], ""))),
		Cron:    looseText(obj["cron"], " "),
		RunAt:   cmp.Or(looseText(obj["run_at"], ""), looseText(obj["at"], "")),
		Summary: looseText(obj["summary"], " "),
	}
	if ev := bytes.TrimSpace(obj["event"]); len(ev) > 0 && string(ev) != "null" {
		w.Event = looseEvent(ev)
	} else if obj["source_kind"] != nil || obj["events"] != nil || obj["event_name"] != nil {
		// The event's fields written into when itself
		w.Event = looseEvent(raw)
	}
	if w.Cron == "" {
		// {"schedule": "30 18 * * *"}, or {"type": "cron", ...}
		w.Cron = cmp.Or(looseText(obj["schedule"], " "), looseText(obj["cron_expression"], " "), looseText(obj["expression"], " "))
	}
	// A cron, a time or an event says which it is where the type does not
	if !slices.Contains([]string{TriggerManual, TriggerSchedule, TriggerOnce, TriggerEvent, whenUnclear}, w.Type) {
		written := w.Type
		w.Type = ""
		defer func() { w.Type = cmp.Or(w.Type, written) }()
	}
	if w.Type == "" {
		switch {
		case strings.TrimSpace(w.Cron) != "":
			w.Type = TriggerSchedule
		case strings.TrimSpace(w.RunAt) != "":
			w.Type = TriggerOnce
		case w.Event != nil:
			w.Type = TriggerEvent
		}
	}
	return w
}

// proposalInText finds a proposal a model wrote as text instead of calling the tool: the whole reply a JSON object, perhaps in a code fence.
func proposalInText(text string) (json.RawMessage, bool) {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "```") {
		t = strings.TrimPrefix(strings.TrimPrefix(t, "```json"), "```")
		t = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(t), "```"))
	}
	if !strings.HasPrefix(t, "{") {
		return nil, false
	}
	obj, err := looseObject([]byte(t))
	if err != nil || (obj["instructions"] == nil && obj["tools"] == nil) {
		return nil, false
	}
	return json.RawMessage(t), true
}

// looseEvent reads an event trigger, or the name of an event alone: as written where it fits, and otherwise each main field under the names models give it.
func looseEvent(raw json.RawMessage) *EventTrigger {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' || len(raw) > 0 && raw[0] == '[' {
		if events := looseList(raw); len(events) > 0 && !strings.HasPrefix(events[0], "{") {
			return &EventTrigger{Events: events}
		}
	}
	obj, err := looseObject(raw)
	if err != nil {
		return nil
	}
	text := func(keys ...string) string {
		for _, k := range keys {
			if t := strings.TrimSpace(looseText(obj[k], "")); t != "" {
				return t
			}
		}
		return ""
	}
	list := func(keys ...string) []string {
		for _, k := range keys {
			if l := looseList(obj[k]); len(l) > 0 {
				return l
			}
		}
		return nil
	}
	var on EventTrigger
	if json.Unmarshal(raw, &on) != nil {
		on = EventTrigger{}
		_ = json.Unmarshal(obj["filter"], &on.Filter)
	}
	on.SourceKind = text("source_kind", "kind")
	on.Plugin = text("plugin")
	on.Events = list("events", "event", "event_name", "name")
	on.Sources = list("sources", "source", "source_name")
	return &on
}

// looseTool reads one proposed tool. Approvers may be names alone, and a limit's values one value alone.
func looseTool(raw json.RawMessage) (proposedTool, bool) {
	if raw = bytes.TrimSpace(raw); len(raw) > 0 && raw[0] == '"' {
		// "airflow/pause_dag" on its own
		src, action, ok := strings.Cut(looseText(raw, ""), "/")
		return proposedTool{Source: strings.TrimSpace(src), Action: strings.TrimSpace(action)}, ok
	}
	obj, err := looseObject(raw)
	if err != nil {
		return proposedTool{}, false
	}
	t := proposedTool{
		Source:          strings.TrimSpace(looseText(obj["source"], "")),
		Action:          strings.TrimSpace(cmp.Or(looseText(obj["action"], ""), looseText(obj["tool"], ""), looseText(obj["name"], ""))),
		Reason:          looseText(obj["reason"], " "),
		Approvals:       looseInt(obj["approvals"]),
		NoApproval:      looseBool(obj["no_approval"]),
		DeliversResults: looseBool(obj["delivers_results"]) || looseBool(obj["deliver_results"]),
	}
	// source/action written as one
	if t.Source == "" {
		if src, action, ok := strings.Cut(t.Action, "/"); ok {
			t.Source, t.Action = strings.TrimSpace(src), strings.TrimSpace(action)
		}
	}
	for _, item := range looseItems(obj["approvers"]) {
		if a := looseApprover(item); a.Name != "" {
			t.Approvers = append(t.Approvers, a)
		}
	}
	if limit, err := looseObject(obj["limit"]); err == nil {
		names := make([]string, 0, len(limit))
		for name := range limit {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if values := looseList(limit[name]); len(values) > 0 {
				if t.Limit == nil {
					t.Limit = map[string][]string{}
				}
				t.Limit[name] = values
			}
		}
	}
	return t, t.Source != "" || t.Action != ""
}

func looseApprover(raw json.RawMessage) proposedApprover {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		return proposedApprover{Name: looseText(raw, " ")}
	}
	obj, err := looseObject(raw)
	if err != nil {
		return proposedApprover{}
	}
	a := proposedApprover{Type: strings.ToLower(strings.TrimSpace(looseText(obj["type"], ""))), Name: looseText(obj["name"], " ")}
	if a.Type != ApproverUser && a.Type != ApproverTeam {
		// A type the model made up narrows nothing
		a.Type = ""
	}
	if a.Name == "" {
		a.Name = looseText(obj["username"], "")
	}
	return a
}
