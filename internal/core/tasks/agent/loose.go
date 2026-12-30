package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Reading a submission loosely. A result is refused for what it says and never for how it is wrapped: a list sent as one object or as text, a row number in quotes, an optional field left empty, a label too long for its place. What is put right here is form alone. Which cell a figure points at is never guessed: a query, row or column that is missing or wrong is refused.

// looseSubmission puts the form of a submission right. Input it cannot read comes back as it was, for the strict reading to say what is wrong.
func looseSubmission(raw json.RawMessage) json.RawMessage {
	sub, ok := looseObject(raw)
	if !ok {
		return raw
	}
	if s, ok := sub["outcome"].(string); ok {
		sub["outcome"] = strings.NewReplacer(" ", "_", "-", "_").Replace(strings.ToLower(strings.TrimSpace(s)))
	}
	renamed := map[string]string{}
	for _, list := range []string{"figures", "tables"} {
		items := looseEntries(sub[list])
		for _, item := range items {
			f, ok := item.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"id", "label", "title", "query"} {
				if f[key] == nil {
					delete(f, key)
				}
			}
			looseNumber(f, "row")
			looseNumber(f, "decimals")
			if n, ok := f["decimals"].(json.Number); !ok || strings.ContainsAny(string(n), "-.eE") || len(n) > 1 {
				delete(f, "decimals")
			}
			if _, ok := f["columns"]; ok {
				f["columns"] = looseNames(f["columns"])
			}
			if id, ok := f["id"].(string); ok && !idPattern.MatchString(id) {
				if to := plainID(id); to != "" {
					renamed[id], f["id"] = to, to
				}
			}
		}
		sub[list] = items
	}
	if s, ok := sub["summary"].(string); ok {
		for from, to := range renamed {
			s = regexp.MustCompile(`\{\{\s*(table:)?\s*`+regexp.QuoteMeta(from)+`\s*\}\}`).ReplaceAllString(s, "{{${1}"+to+"}}")
		}
		sub["summary"] = s
	}
	out, err := json.Marshal(sub)
	if err != nil {
		return raw
	}
	return out
}

func decodeLoose(raw []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err == nil && !dec.More()
}

// looseObject reads an object, or a string that holds one.
func looseObject(raw []byte) (map[string]any, bool) {
	v, ok := decodeLoose(raw)
	if !ok {
		return nil, false
	}
	if s, ok := v.(string); ok && strings.HasPrefix(strings.TrimSpace(s), "{") {
		return looseObject([]byte(s))
	}
	obj, ok := v.(map[string]any)
	return obj, ok
}

// looseEntries reads a list of figures or tables: a list, one alone, several named by their ids, or any of these as text.
func looseEntries(v any) []any {
	switch x := v.(type) {
	case []any:
		return slices.DeleteFunc(x, func(e any) bool { return e == nil })
	case string:
		if inner, ok := decodeLoose([]byte(x)); ok {
			if _, text := inner.(string); !text {
				return looseEntries(inner)
			}
		}
	case map[string]any:
		if x["query"] != nil || x["id"] != nil {
			return []any{x}
		}
		out := []any{}
		for id, e := range x {
			if f, ok := e.(map[string]any); ok {
				if f["id"] == nil {
					f["id"] = id
				}
				out = append(out, f)
			}
		}
		return out
	}
	return []any{}
}

// looseNumber reads a whole number written as text or with a fraction of nothing.
func looseNumber(f map[string]any, key string) {
	switch x := f[key].(type) {
	case nil:
		delete(f, key)
	case json.Number:
		f[key] = json.Number(strings.TrimSuffix(string(x), ".0"))
	case string:
		if n := strings.TrimSpace(x); wholeNumber.MatchString(n) {
			f[key] = json.Number(n)
		}
	}
}

func looseNames(v any) []any {
	if s, ok := v.(string); ok {
		v = []any{s}
	}
	list, _ := v.([]any)
	return slices.DeleteFunc(slices.Clone(list), func(e any) bool { return e == nil || e == "" })
}

var (
	wholeNumber = regexp.MustCompile(`^(?:0|[1-9]\d{0,8})$`)
	notInID     = regexp.MustCompile(`[^a-z0-9_]+`)
)

// plainID is id as an id may be written, such as total_orders for "Total-Orders".
func plainID(id string) string {
	id = strings.Trim(notInID.ReplaceAllString(strings.ToLower(strings.TrimSpace(id)), "_"), "_")
	if id != "" && (id[0] < 'a' || id[0] > 'z') {
		id = "f_" + id
	}
	return strings.TrimRight(id[:min(len(id), 40)], "_")
}

// labelFrom is a label for a figure that has none: its id in words.
func labelFrom(id string) string {
	words := strings.ReplaceAll(id, "_", " ")
	return strings.ToUpper(words[:1]) + words[1:]
}

// fit cuts a label or title to the length there is room for.
func fit(s string) string {
	r := []rune(s)
	if len(r) <= maxLabelRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxLabelRunes-1])) + "…"
}

var (
	taggedObject  = regexp.MustCompile(`(?s)^(?:<[^<>]*>\s*)+(\{.*\})\s*(?:<[^<>]*>\s*)*$`)
	taggedSummary = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	taggedOutcome = regexp.MustCompile(`<outcome>\s*([a-z_ ]+?)\s*</outcome>`)
)

// resultInText finds a result a model wrote as text instead of handing it in: the whole message a JSON object of submit_result's own fields, perhaps in a code fence or between tags, or those fields as tags.
func resultInText(text string) (json.RawMessage, bool) {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "```") {
		t = strings.TrimPrefix(strings.TrimPrefix(t, "```json"), "```")
		t = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(t), "```"))
	}
	if strings.HasPrefix(t, "<") {
		if m := taggedObject.FindStringSubmatch(t); m != nil {
			t = m[1]
		} else {
			summary, outcome := taggedSummary.FindStringSubmatch(t), taggedOutcome.FindStringSubmatch(t)
			if summary == nil || outcome == nil {
				return nil, false
			}
			raw, err := json.Marshal(map[string]string{"summary": strings.TrimSpace(summary[1]), "outcome": outcome[1]})
			return raw, err == nil && strings.TrimSpace(summary[1]) != ""
		}
	}
	if !strings.HasPrefix(t, "{") {
		return nil, false
	}
	obj, ok := looseObject([]byte(t))
	if !ok {
		return nil, false
	}
	summary, _ := obj["summary"].(string)
	return json.RawMessage(t), summary != "" && obj["outcome"] != nil
}

// shape is what a figure looks like, by a query this run made, for a model that got one wrong.
func shape(queries map[string]*ranQuery) string {
	made := sortedQueries(queries)
	if len(made) == 0 {
		return "This run has made no query, so it has no figures: leave figures and tables empty and write the summary without numbers, or call run_query first."
	}
	var b strings.Builder
	b.WriteString("The queries to cite are")
	for _, q := range made {
		fmt.Fprintf(&b, " %s with %d row(s) and the columns %s;", q.handle, len(q.rows), strings.Join(q.columns, ", "))
	}
	for i := len(made) - 1; i >= 0; i-- {
		if q := made[i]; len(q.rows) > 0 && len(q.columns) > 0 {
			example, _ := json.Marshal(map[string]any{"id": "some_name", "label": "What it is", "query": q.handle, "row": 1, "column": q.columns[len(q.columns)-1]})
			fmt.Fprintf(&b, " a figure is written %s and used in the summary as {{some_name}}.", example)
			break
		}
	}
	return b.String()
}
