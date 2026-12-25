package tablefacts

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
)

const (
	// testedList is the metadata that holds them.
	testedList = "unique_keys"
	// maxTestedRead is how many of them are read, past what a person would write for one table.
	maxTestedRead = 200
	// maxTested is how many of them are told.
	maxTested = 2
	// maxSource is the characters of the name of whoever tests or counts.
	maxSource = 40
)

// Tested is a set of columns that a test looks at to hold one row for each value, which is no declaration: the source keeps nobody from writing a second.
type Tested struct {
	// ID names the line for turning it off, where that can be kept.
	ID      string   `json:"id,omitempty"`
	Columns []string `json:"columns"`
	// Source is what ran the test, such as dbt.
	Source string `json:"source"`
	// Day is when it last passed, and empty when no result of it is known.
	Day string `json:"tested,omitempty"`
	// types are those of the columns in the order of their names, since a test may list them another way round tomorrow.
	types [][2]string
} // @name TestedKey

// ListsTested reports whether metadata has a list of tested keys, which is told in words of its own.
func ListsTested(metadata map[string]any) bool { return len(testedIn(metadata)) > 0 }

func testedIn(metadata map[string]any) []Tested {
	if metadata[testedList] == nil {
		return nil
	}
	raw, err := json.Marshal(metadata[testedList])
	var entries []json.RawMessage
	if err != nil || json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var out []Tested
	for _, entry := range entries[:min(len(entries), maxTestedRead)] {
		var k Tested
		// Whoever tests it has to be named, as the line says who
		if json.Unmarshal(entry, &k) == nil && line(k.Source) != "" && len(k.Columns) > 0 && len(k.Columns) <= maxKeyColumns {
			out = append(out, Tested{Columns: k.Columns, Source: k.Source, Day: k.Day})
		}
	}
	return out
}

// testedOf are the tested keys of a table's metadata, each once with its latest day and with the names its columns have in the schema. One that names a column the table lacks is left out, and so is one with a day nobody can read.
func testedOf(schema map[string]string, metadata map[string]any) []Tested {
	listed := testedIn(metadata)
	if len(listed) == 0 {
		return nil
	}
	columns := asset.Columns(schema)
	var out []Tested
	for _, k := range listed {
		if _, err := time.Parse(time.DateOnly, k.Day); err != nil && k.Day != "" {
			continue
		}
		names, typeOf, ok := columnsNamed(columns, k.Columns)
		if !ok {
			continue
		}
		k.Columns = names
		names = k.byName()
		if len(columns) == 0 {
			// Nothing says how the table writes them
			names = slices.Sorted(slices.Values(strings.Split(strings.ToLower(strings.Join(names, "\x00")), "\x00")))
		}
		k.ID = lineID(testedList, "", names...)
		for _, n := range k.byName() {
			k.types = append(k.types, [2]string{typeOf[n]})
		}
		if i := slices.IndexFunc(out, func(o Tested) bool { return o.ID == k.ID }); i < 0 {
			out = append(out, k)
		} else if k.Day > out[i].Day {
			out[i] = k
		}
	}
	return out
}

// columnsNamed are the columns that go by some names, each once as the schema writes it, with their types. ok is false when the schema has not all of them; without a schema the names stand as they are.
func columnsNamed(columns []asset.SchemaColumn, listed []string) (names []string, typeOf map[string]string, ok bool) {
	typeOf = map[string]string{}
	for _, n := range listed {
		c := asset.SchemaColumn{Name: n}
		if len(columns) > 0 {
			// The last of several lists of columns gives the type, as everywhere here
			i := lastColumn(columns, func(name string) bool { return name == n })
			if i < 0 {
				i = lastColumn(columns, func(name string) bool { return strings.EqualFold(name, n) })
			}
			if i < 0 {
				return nil, nil, false
			}
			c = columns[i]
		}
		if strings.TrimSpace(c.Name) == "" {
			return nil, nil, false
		}
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
			typeOf[c.Name] = c.Type
		}
	}
	return names, typeOf, true
}

func (k Tested) byName() []string { return slices.Sorted(slices.Values(k.Columns)) }

func lastColumn(columns []asset.SchemaColumn, is func(name string) bool) int {
	for i, c := range slices.Backward(columns) {
		if is(c.Name) {
			return i
		}
	}
	return -1
}

// covers reports whether some columns are all among others, so that one row for each value of the first is one for each of the others too.
func covers(some, others []string) bool {
	return len(some) > 0 && !slices.ContainsFunc(some, func(a string) bool {
		return !slices.ContainsFunc(others, func(b string) bool { return strings.EqualFold(a, b) })
	})
}

// told are the tested keys that say something the rest does not: none that follows from the primary key or a shorter one that stands as well, those with a result first and of these the shortest.
func (t Table) told() []Tested {
	keys := slices.SortedStableFunc(slices.Values(t.Tested), func(a, b Tested) int {
		if (a.Day == "") != (b.Day == "") {
			return strings.Compare(b.Day, a.Day)
		}
		return cmp.Or(cmp.Compare(len(a.Columns), len(b.Columns)), strings.Compare(b.Day, a.Day), slices.Compare(a.Columns, b.Columns))
	})
	var out []Tested
	for _, k := range keys {
		// A key that is only written down says less than a test that passed, and more than one of which nobody knows
		known := (t.Unique || k.Day == "") && covers(t.Key, k.Columns)
		if !known && !slices.ContainsFunc(out, func(o Tested) bool { return covers(o.Columns, k.Columns) }) {
			out = append(out, k)
		}
	}
	return out[:min(len(out), maxTested)]
}

// ofKey is the test of the primary key where the source only writes that down, or false when there is none that passed.
func (t Table) ofKey() (Tested, bool) {
	for _, k := range t.told() {
		if sameNames(k.Columns, t.Key) {
			return k, true
		}
	}
	return Tested{}, false
}

func (k Tested) said() string {
	who := name(cut(line(k.Source), maxSource))
	what := name(k.Columns[0]) + " has one row for each value"
	if len(k.Columns) > 1 {
		what = and(k.Columns) + " together have one row for each combination"
	}
	if at, err := time.Parse(time.DateOnly, k.Day); err == nil {
		return who + " tested on " + at.Format("2 January 2006") + " that " + what
	}
	return who + " has a test that " + what + ", but no result of it is known"
}

func (k Tested) line() string {
	if l := k.said() + "."; utf8.RuneCountInString(l) <= maxKeyLine {
		return l
	}
	return ""
}

// keyLines are what is always said of what one row is, and the tested keys that only bear on a statement that names one of their columns.
func (t Table) keyLines() (always []string, others []Tested) {
	always = []string{t.KeyLine()}
	_, tested := t.ofKey()
	known := t.Unique || tested
	for _, k := range t.told() {
		switch {
		case tested && sameNames(k.Columns, t.Key):
		case !known:
			always, known = append(always, k.line()), true
		default:
			others = append(others, k)
		}
	}
	return always, others
}

// KeyLines are KeyLine and the tested keys, one a line, for a card.
func (t Table) KeyLines() []string {
	lines, others := t.keyLines()
	for _, k := range others {
		lines = append(lines, k.line())
	}
	return slices.DeleteFunc(lines, func(l string) bool { return l == "" })
}

// WithTested is the table with the tested keys that Reader gives, which leaves out those somebody turned off.
func (t Table) WithTested(keys []Tested) Table {
	t.Tested = keys
	return t
}

// Tested are the tested keys of a table that are told. Without a reader nothing is known of what was turned off, so none is.
func (r *Reader) Tested(ctx context.Context, a *asset.Asset) ([]Tested, error) {
	if r == nil || a == nil {
		return nil, nil
	}
	told, err := r.Told(ctx, a)
	if err != nil {
		return nil, err
	}
	return Of(a.Providers, a.Schema, told[0].Metadata).told(), nil
}
