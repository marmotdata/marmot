package postgresql

import (
	"strings"

	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
)

// viewSources finds the tables and views the SQL of one view can mean. The reader loads everything it is given into a catalog of its own, once per view, so to give it the whole database costs views times tables.
type viewSources struct {
	// byName is folded name, then folded schema.
	byName  map[string]map[string][]*viewSource
	schemas map[string]bool
	// oddNames and oddSchemas hold a double quote, which wordsOf would split. They are tried on every view, as they are rare.
	oddNames, oddSchemas []string
}

type viewSource struct {
	sqllineage.ExtractSource
	// words are the words in its column types: a column can have another table's row as its type, and the reader needs both.
	words map[string]bool
}

func newViewSources(sources []sqllineage.ExtractSource) *viewSources {
	v := &viewSources{byName: map[string]map[string][]*viewSource{}, schemas: map[string]bool{}}
	added := make([]*viewSource, 0, len(sources))
	for _, s := range sources {
		name, schema := strings.ToLower(s.Table), strings.ToLower(s.Schema)
		if v.byName[name] == nil {
			v.byName[name] = map[string][]*viewSource{}
			if strings.Contains(name, `"`) {
				v.oddNames = append(v.oddNames, name)
			}
		}
		if !v.schemas[schema] {
			v.schemas[schema] = true
			if strings.Contains(schema, `"`) {
				v.oddSchemas = append(v.oddSchemas, schema)
			}
		}
		source := &viewSource{ExtractSource: s}
		v.byName[name][schema] = append(v.byName[name][schema], source)
		added = append(added, source)
	}
	for _, s := range added {
		for _, columnType := range s.Columns {
			for word := range v.known(columnType) {
				if s.words == nil {
					s.words = map[string]bool{}
				}
				s.words[word] = true
			}
		}
	}
	return v
}

// of gives the sources whose name stands in the SQL and whose schema does too or is one the reader looks in by itself, and what the types of their columns mean in turn.
func (v *viewSources) of(sql, viewSchema string) []sqllineage.ExtractSource {
	var found []sqllineage.ExtractSource
	taken := map[*viewSource]bool{}
	for next := []map[string]bool{v.known(sql)}; len(next) > 0; next = next[1:] {
		words := next[0]
		schemas := map[string]bool{strings.ToLower(viewSchema): true, "public": true}
		for word := range words {
			if v.schemas[word] {
				schemas[word] = true
			}
		}
		for word := range words {
			for _, s := range v.named(word, schemas) {
				if taken[s] {
					continue
				}
				taken[s] = true
				found = append(found, s.ExtractSource)
				if len(s.words) > 0 {
					next = append(next, s.words)
				}
			}
		}
	}
	return found
}

// named gives the sources of one name in the schemas. For a table it was not given, such as a foreign one, the reader settles for one of the same name if there is only one, so a name that more than one source has must keep a second.
func (v *viewSources) named(name string, schemas map[string]bool) []*viewSource {
	var found []*viewSource
	mrns := map[string]bool{}
	bySchema := v.byName[name]
	for schema := range schemas {
		for _, s := range bySchema[schema] {
			found = append(found, s)
			mrns[s.MRN] = true
		}
	}
	if len(mrns) > 1 {
		return found
	}
	for schema, sources := range bySchema {
		if schemas[schema] {
			continue
		}
		for _, s := range sources {
			if mrns[s.MRN] {
				continue
			}
			found = append(found, s)
			if mrns[s.MRN] = true; len(mrns) > 1 {
				return found
			}
		}
	}
	return found
}

// known gives the words of the text that are the name of a source or of a schema.
func (v *viewSources) known(text string) map[string]bool {
	text = strings.ToLower(text)
	found := map[string]bool{}
	wordsOf(text, func(word string) {
		if v.schemas[word] || v.byName[word] != nil {
			found[word] = true
		}
	})
	for _, odd := range [][]string{v.oddNames, v.oddSchemas} {
		for _, name := range odd {
			if strings.Contains(text, strings.ReplaceAll(name, `"`, `""`)) {
				found[name] = true
			}
		}
	}
	return found
}

// wordsOf calls each for every name the text can hold: each run of the characters a name has without quotes, and each stretch between one double quote and the next. It does not tell strings from names, as a word too many does no harm and one too few loses an edge.
func wordsOf(text string, each func(string)) {
	start := -1
	for i := 0; i <= len(text); i++ {
		if i < len(text) && (text[i] == '_' || text[i] == '$' || text[i] >= 0x80 || text[i] >= '0' && text[i] <= '9' || text[i] >= 'a' && text[i] <= 'z') {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			each(text[start:i])
			start = -1
		}
	}
	quoted := strings.Split(text, `"`)
	for i := 1; i < len(quoted)-1; i++ {
		each(quoted[i])
	}
}
