package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
)

const (
	// columnsTold follows an answer whose schemas were cut to what a note has of a table's columns.
	columnsTold = "\nEach schema here is only the names and types of its columns, as many as fit. fetch tells more of what the catalogue says of them."
	// wordsLeftOut stands for what people wrote of a column when the card for the asset leaves it out.
	wordsLeftOut = "(left out, as on the asset's card)"
	// schemaLeftOut stands for a schema that cannot be read as one, and may list the values of a type or be a row.
	schemaLeftOut = "(left out)"
	// valuesLeftOut stands for the values that a test allows in a column.
	valuesLeftOut = "(left out)"
	// answerLeftOut stands for an answer of the catalogue that cannot be read, as one that was cut for its length.
	answerLeftOut = "(The answer is too long to be told. Ask for less, or use search and fetch.)"
)

// schemaInText is a schema in Protobuf, GraphQL, YAML or XML, and not a type that stands by itself.
var schemaInText = regexp.MustCompile(`(?i)[\n{]|:(?:\s|$)|^\s*<`)

// describeAnswer is describeResult for an operation's answer. The answer has every schema as its source wrote it and everything people wrote of the columns, so of a schema only names and types are told, and people's words only where the asset's card has them.
func describeAnswer(ctx context.Context, tr *transport, path string, res *apiResult) string {
	of, _, _ := strings.Cut(path, "?")
	part, _, _ := strings.Cut(strings.TrimPrefix(of, "/api/v1/"), "/")
	catalog := slices.Contains(catalogRoutes, part)
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	var body any
	if res.Status >= 400 {
		return describeResult(res)
	}
	if dec.Decode(&body) != nil {
		if raw := bytes.TrimSpace(res.Body); catalog && len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') {
			return describeResult(&apiResult{Status: res.Status, Body: []byte(answerLeftOut)})
		}
		return describeResult(res)
	}
	schemas, changed := false, false
	eachObject(body, func(o map[string]any) bool {
		id, _ := o["id"].(string)
		if id != "" {
			schemas = onlyNamesAndTypes(o) || schemas
		}
		sources, _ := o["sources"].([]any)
		for _, v := range sources {
			source, _ := v.(map[string]any)
			if said, ok := source["properties"].(map[string]any); ok {
				schemas = onlyNamesAndTypes(said) || schemas
			}
		}
		marks, _ := o["field_annotations"].([]any)
		if marks == nil {
			marks, _ = o["annotations"].([]any)
			id, _ = url.PathUnescape(of[strings.LastIndex(of, "/")+1:])
		}
		changed = leaveOutWords(ctx, tr, id, marks) || changed
		if catalog {
			if accepted := o["accepted_values"]; accepted != nil {
				o["accepted_values"], changed = withoutValues(accepted), true
			}
			// Where an asset keeps the SQL that made it, and each source what it said of the asset
			for _, key := range []string{"query", "metadata", "sources"} {
				if asset.ListsValuesIn(o[key]) {
					o[key], changed = asset.WithoutListedValuesIn(o[key]), true
				}
			}
		}
		return true
	})
	if !schemas && !changed {
		return describeResult(res)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(body) != nil {
		return describeResult(&apiResult{Status: res.Status})
	}
	said := describeResult(&apiResult{Status: res.Status, Body: b.Bytes()})
	if schemas {
		said += columnsTold
	}
	return said
}

// onlyNamesAndTypes puts the names and types of its columns in the place of each schema that an object has.
func onlyNamesAndTypes(o map[string]any) bool {
	schema, ok := texts(o["schema"])
	if !ok || len(schema) == 0 {
		return false
	}
	for key, raw := range schema {
		alone := map[string]string{key: raw}
		if !json.Valid([]byte(raw)) && schemaInText.MatchString(raw) || slices.ContainsFunc(asset.Columns(alone), func(c asset.SchemaColumn) bool { return asset.Unread(alone, c) }) {
			schema[key] = schemaLeftOut
			continue
		}
		one := noteAsset{Schema: alone, held: func(string) bool { return true }}
		schema[key] = one.columns(maxNoteColumns)
	}
	o["schema"] = schema
	return true
}

// withoutValues is the tests of the values that columns may hold with only what else they say, so that a reader still knows of them.
func withoutValues(accepted any) any {
	tests, ok := accepted.([]any)
	if !ok {
		return valuesLeftOut
	}
	out := make([]any, len(tests))
	for i, v := range tests {
		test, _ := v.(map[string]any)
		out[i] = map[string]any{"column": test["column"], "source": test["source"], "tested": test["tested"], "values": valuesLeftOut}
	}
	return out
}

// leaveOutWords takes what people wrote out of the markers of an asset's fields, but for those whose words its card has.
func leaveOutWords(ctx context.Context, tr *transport, id string, marks []any) (changed bool) {
	told := map[string]bool{}
	read := false
	for _, v := range marks {
		m, _ := v.(map[string]any)
		terms, _ := m["glossary_terms"].([]any)
		said, _ := m["description"].(string)
		if said == "" && len(terms) == 0 {
			continue
		}
		if !read {
			read = true
			if a := readNoteAsset(ctx, tr, id); a != nil {
				a.judge(ctx, tr, id)
				for _, w := range a.facts(false).Without(a.held).Words {
					told[asset.FieldPath(w.Path)] = true
				}
			}
		}
		if path, _ := m["path"].(string); !told[asset.FieldPath(path)] {
			m["description"], changed = wordsLeftOut, true
			delete(m, "glossary_terms")
		}
	}
	return changed
}

// texts is an object whose every value is a text.
func texts(v any) (map[string]string, bool) {
	o, ok := v.(map[string]any)
	out := make(map[string]string, len(o))
	for key, v := range o {
		if out[key], ok = v.(string); !ok {
			return nil, false
		}
	}
	return out, ok
}
