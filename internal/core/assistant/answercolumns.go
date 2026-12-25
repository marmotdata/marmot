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
	columnsTold = "\nEach schema here is only the names and types of its columns. fetch tells the rest of what the catalogue says of them."
	// wordsLeftOut stands for what people wrote of a column when the card for the asset leaves it out.
	wordsLeftOut = "(left out, as the column is held as sensitive)"
	// schemaLeftOut stands for a schema that is no JSON and lists the values of a type.
	schemaLeftOut = "(left out)"
)

// enumInText is an enum as a schema in Protobuf, GraphQL or YAML has one, and not a type that stands by itself.
var enumInText = regexp.MustCompile(`(?is)\benum\b.*[{:\n]|[{:\n].*\benum\b`)

// describeAnswer is describeResult for an operation's answer. The answer has every schema as its source wrote it and everything people wrote of the columns, so of a schema only names and types are told, and people's words only where the asset's card has them.
func describeAnswer(ctx context.Context, tr *transport, path string, res *apiResult) string {
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	var body any
	if res.Status >= 400 || dec.Decode(&body) != nil {
		return describeResult(res)
	}
	schemas, changed := false, false
	of, _, _ := strings.Cut(path, "?")
	eachObject(body, func(o map[string]any) bool {
		id, _ := o["id"].(string)
		if schema, ok := texts(o["schema"]); ok && id != "" {
			for key, raw := range schema {
				if !json.Valid([]byte(raw)) && enumInText.MatchString(raw) {
					schema[key] = schemaLeftOut
					continue
				}
				one := noteAsset{Schema: map[string]string{key: raw}, held: func(string) bool { return true }}
				schema[key] = one.columns(maxNoteColumns)
			}
			o["schema"], schemas = schema, schemas || len(schema) > 0
		}
		marks, _ := o["field_annotations"].([]any)
		if marks == nil {
			marks, _ = o["annotations"].([]any)
			id, _ = url.PathUnescape(of[strings.LastIndex(of, "/")+1:])
		}
		changed = leaveOutWords(ctx, tr, id, marks) || changed
		return true
	})
	if part, _, _ := strings.Cut(strings.TrimPrefix(of, "/api/v1/"), "/"); slices.Contains(catalogRoutes, part) {
		// Any text of an asset's may be the SQL that made it
		if asset.ListsValuesIn(body) {
			body, changed = asset.WithoutListedValuesIn(body), true
		}
	}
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
