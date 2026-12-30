package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// The tables a draft may be about, so that it settles which table and which columns its task works from instead of asking the person or leaving each run to choose again. The model is given names and types alone: never a description, a tag or a value, which someone else may have written as text, and only names that are plain identifiers.

const (
	// draftTablesListed bounds the tables of one source that are looked at, draftTablesTold those the model is told of and draftTablesRead those it is told the columns of.
	draftTablesListed = 200
	draftTablesTold   = 40
	draftTablesRead   = 8
	draftColumnsTold  = 40
	// draftTableSources bounds the sources whose tables are listed.
	draftTableSources = 10
)

// draftTable is a table a task may query, as the drafting model is told it.
type draftTable struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	// Columns are each its name and its type.
	Columns []string `json:"columns,omitempty"`
	// ReplacedBy is the name of the table that people said to use in its place.
	ReplacedBy string `json:"replaced_by,omitempty"`
	id, mrn    string
	score      int
	// dates are the columns that hold a day or a time.
	dates []string
	// money are the columns that hold an amount.
	money []string
}

var (
	plainTable  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.$-]{0,99}$`)
	plainColumn = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,62}$`)
	plainType   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_ (),]{0,39}$`)
	// quotedText is a quoted part of a type with the comma before it and an enum's number after it.
	quotedText = regexp.MustCompile(`(?:,\s*)?'(?:[^'\\]|\\.|'')*'(?:\s*=\s*-?\d+)?`)
	dateType   = regexp.MustCompile(`(?i)date|time`)
)

// toldType is a column's type as the drafting model is told it: without what it has in quotes, such as the time zone of DateTime('UTC'), and empty when the rest could be text posing as a type.
func toldType(typ string) string {
	typ = strings.ReplaceAll(quotedText.ReplaceAllString(typ, ""), "()", "")
	if !plainType.MatchString(typ) {
		return ""
	}
	return typ
}

// draftTables adds the tables id may query to the catalogue, those that share a word with what the person said first and with their columns. One that cannot be read is left out: the draft is only the poorer for it.
func (s *Service) draftTables(ctx context.Context, id Identity, cat *draftCatalogue, said string) {
	if s.queries == nil || s.catalog == nil {
		return
	}
	ctx = id.Context(ctx)
	asked := stems(said)
	var all []draftTable
	replaced := map[string]*asset.Replaced{}
	for _, src := range cat.CanQuery[:min(len(cat.CanQuery), draftTableSources)] {
		tables, err := s.queries.ListSourceTables(ctx, id.Principal(), src, "", draftTablesListed)
		if err != nil {
			log.Debug().Err(err).Str("source", src).Msg("Drafting a task: a source's tables could not be listed")
			continue
		}
		for _, t := range tables {
			if !plainTable.MatchString(t.Name) {
				continue
			}
			out := draftTable{Source: src, Name: t.Name, id: t.AssetID, mrn: t.MRN}
			if r := t.Replaced; r != nil && r.Confirmed {
				replaced[t.AssetID] = r
				if plainTable.MatchString(r.Name) {
					out.ReplacedBy = r.Name
				}
			}
			for w := range stems(t.Name) {
				if asked[w] {
					out.score++
				}
			}
			all = append(all, out)
		}
	}
	slices.SortStableFunc(all, func(a, b draftTable) int { return b.score - a.score })
	all = asset.NewFirst(all, func(t draftTable) string { return t.id }, replaced)
	all = all[:min(len(all), draftTablesTold)]
	for i := range all[:min(len(all), draftTablesRead)] {
		t := &all[i]
		if ok, err := id.SeesAsset(ctx, "view", t.mrn); err != nil || !ok {
			continue
		}
		a, err := s.catalog.GetByMRN(ctx, t.mrn)
		if err != nil {
			log.Debug().Err(err).Msg("Drafting a task: a table's columns could not be read")
			continue
		}
		for _, c := range schemaColumns(a.Schema) {
			if len(t.Columns) == draftColumnsTold {
				break
			}
			if !plainColumn.MatchString(c.Name) {
				continue
			}
			told := c.Name
			typ := toldType(c.Type)
			if typ != "" {
				told += " " + typ
			}
			if dateType.MatchString(quotedText.ReplaceAllString(c.Type, "")) {
				t.dates = append(t.dates, c.Name)
			}
			if holdsMoney(c.Name, c.Type) {
				t.money = append(t.money, c.Name)
			}
			t.Columns = append(t.Columns, told)
		}
	}
	cat.Tables = all
}

// schemaColumn is one column as a plugin described it in an asset's schema.
type schemaColumn struct{ Name, Type string }

// schemaColumns reads the columns from an asset's schema: SQL column lists (column_name), dbt-style lists (name) and JSON Schema properties. What does not parse is skipped.
func schemaColumns(schema map[string]string) []schemaColumn {
	var out []schemaColumn
	for _, raw := range schema {
		var list []map[string]any
		if json.Unmarshal([]byte(raw), &list) == nil {
			for _, item := range list {
				if name := firstString(item, "column_name", "name"); name != "" {
					out = append(out, schemaColumn{Name: name, Type: firstString(item, "data_type", "type")})
				}
			}
			continue
		}
		var obj struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal([]byte(raw), &obj) == nil {
			for name := range obj.Properties {
				out = append(out, schemaColumn{Name: name})
			}
		}
	}
	slices.SortFunc(out, func(a, b schemaColumn) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// stems are the words of a text or a name without their plural endings, so that "loans" finds loan_items.
func stems(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if strings.HasSuffix(w, "ies") && len(w) > 4 {
			w = w[:len(w)-3] + "y"
		} else if !strings.HasSuffix(w, "ss") {
			w = strings.TrimSuffix(w, "s")
		}
		if len(w) > 2 {
			out[w] = true
		}
	}
	return out
}

var (
	// asksCatalog finds a question the catalog or a look at the data answers.
	asksCatalog = regexp.MustCompile(`(?i)\b(?:which|what|where)\b[^?]*\b(?:tables?|views?|columns?|fields?|schemas?|datasets?|sql|query|queries)\b|\b(?:table|column|field)(?:'s)? names?\b`)
	asksSource  = regexp.MustCompile(`(?i)\b(?:which|what|where)\b[^?]*\b(?:database|source|warehouse)\b`)
	periodWords = regexp.MustCompile(`\b(?:day|week|month|quarter|year|weekend|fortnight|hour)s?'?s?\b|\b(?:today|yesterday|overdue|latest|recent|late|newest|oldest)\b`)
)

// answerable reports whether a question is one the task can answer itself, by looking.
func (c *draftCatalogue) answerable(q DraftQuestion) bool {
	return len(c.Tables) > 0 && (asksCatalog.MatchString(q.Question) || len(c.CanQuery) == 1 && asksSource.MatchString(q.Question))
}

// basisIssues holds the instructions to one way of measuring: a period needs the column it is taken from, or one run goes by when a booking was made and the next by when it starts.
func (c *draftCatalogue) basisIssues(prompt, said string) []draftIssue {
	if c.keep != nil || !periodWords.MatchString(scheduleWords.ReplaceAllString(said, " ")) {
		return nil
	}
	var dates []string
	for _, t := range c.Tables {
		if !containsWord(strings.ToLower(prompt), strings.ToLower(t.Name)) && !containsWord(strings.ToLower(prompt), strings.ToLower(lastPart(t.Name))) {
			continue
		}
		for _, d := range t.dates {
			if containsWord(strings.ToLower(prompt), strings.ToLower(d)) {
				return nil
			}
			dates = append(dates, lastPart(t.Name)+"."+d)
		}
	}
	if len(dates) == 0 {
		return nil
	}
	return []draftIssue{{Code: "basis_open", Fix: sanitizeLine(truncate(fmt.Sprintf("The instructions speak of a period and do not say which column it is taken from, so two runs could count differently. Say which, of %s, and where the period starts and ends, and put the choice in assumptions.", strings.Join(dates[:min(len(dates), 12)], ", ")), draftFixRunes))}}
}

// lastPart is a table's own name without its schema.
func lastPart(name string) string { return name[strings.LastIndex(name, ".")+1:] }
