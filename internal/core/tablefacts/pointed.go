package tablefacts

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
)

const (
	// maxPointing is how many of the tables that may point to one are read.
	maxPointing = 1000
	// maxFound is the same for those with a join that Marmot found, each of which takes longer as all that may hold it back is asked again.
	maxFound = 24
	// maxPointed is how many of them are told for the same columns, and maxPointedColumns for how many a card tells any.
	maxPointed, maxPointedColumns = 8, 5
	// usedFor is how far back queries count for which table is used more.
	usedFor = 30 * 24 * time.Hour
)

// PointedFrom is what points to the same columns of a table.
type PointedFrom struct {
	// Columns are none when the source names none and the table has no key.
	Columns []string `json:"columns,omitempty"`
	// Tables are those declared or tested first, then those Marmot found, and of each the ones queried most.
	Tables []Pointing `json:"tables"`
	// More is how many are left out.
	More int `json:"more,omitempty"`
	// AtLeast is set where there may be more still, as not every table that may point here was read.
	AtLeast bool `json:"at_least,omitempty"`
} // @name PointedFrom

// Pointing is a table that points to another, and how that is known: declared, shown by a test or found by Marmot.
type Pointing struct {
	Table string `json:"table"`
	MRN   string `json:"mrn"`
	// Columns are its own, which pair with those pointed to by position. None are known where only the link of two tables is.
	Columns []string `json:"columns,omitempty"`
	// DeclaredIn is the source that declares it, TestedBy what tests it where none does and Tested the day the test last passed.
	DeclaredIn string `json:"declared_in,omitempty"`
	TestedBy   string `json:"tested_by,omitempty"`
	Tested     string `json:"tested,omitempty"`
	// CountedAt is when Marmot counted a join that nobody declared. Seen is set where people's SQL has it too, and AsText where the two match only as text.
	CountedAt *time.Time `json:"counted_at,omitempty"`
	Seen      bool       `json:"seen,omitempty"`
	AsText    bool       `json:"as_text,omitempty"`
	// Confirmed is who said that a join is right, and Against is set where what was found since speaks against it.
	Confirmed *Confirmed `json:"confirmed,omitempty"`
	Against   bool       `json:"against,omitempty"`

	from *asset.Asset
	to   []string
	// sure is 0 for one a source declares, 1 for one a test showed, 2 for one people's SQL has and 3 for one that was only counted, and used the place of its table among those queried.
	sure, used int
} // @name PointingTable

// PointedFrom gives what points to a table, to someone who may view the tables that do. Each is told as it is on the page of the table that has the key, so what somebody turned off or what is held there is not told here either. found is whether they are told of the joins Marmot found.
func (r *Reader) PointedFrom(ctx context.Context, a *asset.Asset, sees Sees, found bool) ([]PointedFrom, error) {
	if r == nil || a == nil || a.MRN == nil {
		return nil, nil
	}
	since := r.now().Add(-usedFor)
	if !found {
		// Nor which of them people query more
		since = r.now()
	}
	near, err := r.store.pointing(ctx, a, since)
	if err != nil || len(near) == 0 {
		return nil, err
	}
	mrns := []string{*a.MRN}
	for _, n := range near {
		mrns = append(mrns, n.mrn)
	}
	seen, err := sees(ctx, mrns)
	if err != nil || !seen[*a.MRN] {
		return nil, err
	}
	// Before any of them is read, so that not even an error tells of one that may not be viewed
	unread := len(near) > maxPointing
	near = near[:min(len(near), maxPointing)]
	near = slices.DeleteFunc(near, func(n nearTable) bool { return !seen[n.mrn] })
	var ids, counted []string
	place := map[string]int{}
	for i, n := range near {
		ids, place[n.id] = append(ids, n.id), i
		if n.counted {
			counted = append(counted, n.id)
		}
	}
	var all []Pointing
	for some := range slices.Chunk(ids, asset.MaxBatchIDs) {
		list, err := r.assets.GetByIDs(ctx, some)
		if err != nil {
			return nil, fmt.Errorf("reading the tables that point to one: %w", err)
		}
		told, err := r.Told(ctx, list...)
		if err != nil {
			return nil, err
		}
		for i, from := range told {
			linked := near[place[from.ID]].linked
			keys := pointsTo(from, a, linked)
			// Lineage knows of a key that the table's list has not, unless somebody turned that one off
			if linked && len(keys) == 0 && len(pointsTo(list[i], a, true)) == 0 {
				keys = []Pointing{{Table: tableName(from), MRN: *from.MRN, DeclaredIn: provider(from)}}
			}
			for _, p := range keys {
				p.used = place[from.ID]
				all = append(all, p)
			}
		}
	}
	read := 0
	if len(counted) > 0 && found && !r.countsOff {
		// What is declared stands without them
		var joins []heldJoin
		// Where people turned off most of the first ones, others are read in their place
		for some := range slices.Chunk(counted[:min(len(counted), 3*maxFound)], maxFound) {
			var next []heldJoin
			next, err = JoinReader{r}.found(ctx, some, a.ID, sees)
			joins, read = append(joins, next...), read+len(some)
			if err != nil || len(joins) >= maxPointed {
				break
			}
		}
		for _, j := range joins {
			at := j.CheckedAt
			p := Pointing{Table: tableName(j.from), MRN: *j.from.MRN, Columns: j.Columns, to: j.ToColumns, CountedAt: &at, Seen: j.Seen, AsText: j.AsText, sure: 3, used: place[j.from.ID], Confirmed: j.Confirmed, Against: j.Against}
			if j.Guess {
				continue
			}
			if j.Seen {
				p.sure = 2
			}
			all = append(all, p)
		}
	}
	out := pointedTo(a, all)
	for i := range out {
		out[i].AtLeast = unread || found && !r.countsOff && read < len(counted)
	}
	return out, err
}

// pointsTo are the keys of one table that lead to another. linked is whether lineage says that one does, so that a name that fits is enough.
func pointsTo(from, a *asset.Asset, linked bool) []Pointing {
	t, to := &known{Asset: from}, &known{Asset: a}
	keys, _ := asset.ForeignKeys(from.Metadata)
	var out []Pointing
	for _, k := range keys {
		if !t.leadsTo(k.ReferencedTable, a) && (!linked || !t.names(k.ReferencedTable, to)) {
			continue
		}
		p := Pointing{Table: tableName(t.Asset), MRN: *t.MRN, from: from, Columns: k.Columns, to: k.ReferencedColumns, TestedBy: k.TestedBy, Tested: k.Tested, sure: 1}
		if k.TestedBy == "" {
			p.DeclaredIn, p.sure = cmp.Or(k.DeclaredIn, provider(from)), 0
		}
		out = append(out, p)
	}
	return out
}

// provider is what an asset is in, such as PostgreSQL.
func provider(a *asset.Asset) string {
	if len(a.Providers) == 0 {
		return ""
	}
	return a.Providers[0]
}

// leadsTo reports whether a key of t that refers to a table by this name leads to a, by their MRNs: the name in place of the end of t's own has to give that of a, or a table of the same name in another database or system would do.
func (t *known) leadsTo(name string, a *asset.Asset) bool {
	from, err := mrn.ParseMRN(*t.MRN)
	if err != nil {
		return false
	}
	to, err := mrn.ParseMRN(*a.MRN)
	if err != nil || !strings.EqualFold(from.Provider, to.Provider) || !strings.EqualFold(from.Zone, to.Zone) {
		return false
	}
	plain := func(s string) string { return strings.ReplaceAll(strings.ToLower(s), " ", "-") }
	parts := strings.Split(from.Name, ".")
	n := strings.Count(name, ".") + 1
	if n > len(parts) {
		return false
	}
	return plain(strings.Join(append(slices.Clone(parts[:len(parts)-n]), name), ".")) == plain(to.Name)
}

// pointedTo sorts what points to a table by the columns it points to, those most is known of first.
func pointedTo(a *asset.Asset, all []Pointing) []PointedFrom {
	key := Of(a.Providers, a.Schema, a.Metadata).Key
	place, named := map[string]int{}, map[string]string{}
	for i, c := range asset.Columns(a.Schema) {
		if _, twice := named[strings.ToLower(c.Name)]; !twice {
			named[strings.ToLower(c.Name)] = c.Name
		}
		place[c.Name] = i
	}
	slices.SortStableFunc(all, func(x, y Pointing) int {
		return cmp.Or(cmp.Compare(x.sure, y.sure), cmp.Compare(x.used, y.used), strings.Compare(x.Table, y.Table), slices.Compare(x.Columns, y.Columns))
	})
	var out []PointedFrom
	at, told := map[string]int{}, map[string]bool{}
	here, own := hasColumns(asset.Columns(a.Schema)), map[string]func([]string) bool{}
	for _, p := range all {
		// A person may have written the key
		if len(p.to) > 0 && len(p.to) != len(p.Columns) || !here(p.to) {
			continue
		}
		type pair struct{ here, there string }
		var pairs []pair
		for i, c := range p.to {
			if _, ok := place[c]; !ok {
				c = cmp.Or(named[strings.ToLower(c)], c)
			}
			pairs = append(pairs, pair{c, p.Columns[i]})
		}
		slices.SortStableFunc(pairs, func(x, y pair) int { return cmp.Compare(place[x.here], place[y.here]) })
		// Without names a key leads to the key of the table
		columns := key
		if len(pairs) > 0 {
			columns, p.Columns = nil, nil
			for _, q := range pairs {
				columns, p.Columns = append(columns, q.here), append(p.Columns, q.there)
			}
		}
		one, _ := json.Marshal(columns) //nolint:errchkjson // strings
		// Two that say the same are one, and the first is the surest
		same := fmt.Sprintf("%s %s %q", one, p.MRN, p.Columns)
		if told[strings.ToLower(same)] {
			continue
		}
		told[strings.ToLower(same)] = true
		i, ok := at[string(one)]
		full := ok && len(out[i].Tables) == maxPointed
		if full && slices.ContainsFunc(out[i].Tables, p.knownAlike) {
			out[i].More++
			continue
		}
		// As for the table itself, only of those that are told, since to read the columns of hundreds takes long
		if p.from != nil {
			if own[p.MRN] == nil {
				own[p.MRN] = hasColumns(asset.Columns(p.from.Schema))
			}
			if !own[p.MRN](p.Columns) {
				continue
			}
		}
		if !ok {
			i = len(out)
			at[string(one)] = i
			out = append(out, PointedFrom{Columns: columns})
		}
		if full {
			// Each way of knowing has a place, or many declared keys would hide the one that a test showed
			for n, q := range slices.Backward(out[i].Tables) {
				if n > 0 && q.knownAlike(out[i].Tables[n-1]) {
					out[i].Tables = slices.Delete(out[i].Tables, n, n+1)
					out[i].More++
					break
				}
			}
		}
		out[i].Tables = append(out[i].Tables, p)
	}
	slices.SortStableFunc(out, func(x, y PointedFrom) int {
		return cmp.Compare(len(y.Tables)+y.More, len(x.Tables)+x.More)
	})
	return out
}

// knownAlike reports whether both are declared, both tested or both found.
func (p Pointing) knownAlike(o Pointing) bool { return min(p.sure, 2) == min(o.sure, 2) }

// WithPointedFrom is the table with what points to it, as Reader gives it.
func (t Table) WithPointedFrom(from []PointedFrom) Table {
	t.Pointed = from
	return t
}

// PointedLines are what points to the table, a line for each of its columns that something does, for a card.
func (t Table) PointedLines() []string {
	var out []string
	for _, p := range t.Pointed {
		if l := p.line(); l != "" && len(out) < maxPointedColumns {
			out = append(out, l)
		}
	}
	if n := len(t.Pointed) - len(out); n > 0 {
		out = append(out, fmt.Sprintf("and to %d more of its columns", n))
	}
	return out
}

func (p PointedFrom) line() string {
	line, before := "", ""
	more, room := p.More, maxKeyLine
	for i, from := range p.Tables {
		// The first of each way of knowing that follows keeps its room
		kept := 0
		for n, next := range p.Tables[i+1:] {
			if !next.knownAlike(p.Tables[i+n]) {
				kept += utf8.RuneCountInString("; " + next.known() + ": " + next.said(p.Columns))
			}
		}
		if kept > maxKeyLine/2 {
			kept = 0
		}
		// How it is known is said once for those that follow each other
		known, s := from.known(), from.said(p.Columns)
		switch {
		case known == before:
			s = ", " + s
		case line == "":
			s = known + ": " + s
		default:
			s = "; " + known + ": " + s
		}
		if n := utf8.RuneCountInString(s); n <= room-kept {
			line, before, room = line+s, known, room-n
		} else {
			more++
		}
	}
	if line == "" {
		return ""
	}
	to := "The table"
	switch len(p.Columns) {
	case 0:
	case 1:
		to = name(p.Columns[0])
	default:
		to = and(p.Columns) + " together"
	}
	if utf8.RuneCountInString(to) > maxKeyLine {
		return ""
	}
	line = to + " <- " + line
	if more > 0 {
		plus := ""
		if p.AtLeast {
			plus = "+"
		}
		line += fmt.Sprintf("; and %d%s more", more, plus)
	} else if p.AtLeast {
		line += "; and maybe more, as not all were read"
	}
	return line
}

// said is the table with its columns.
func (p Pointing) said(to []string) string {
	s := name(p.Table)
	switch {
	case len(p.Columns) == 1:
		s += "." + name(p.Columns[0])
	case len(p.Columns) > 1 && len(p.Columns) == len(to):
		on := make([]string, len(to))
		for i, c := range p.Columns {
			on[i] = name(c) + " = " + name(to[i])
		}
		s += " on " + strings.Join(on, " AND ")
	case len(p.Columns) > 1:
		s += " by " + and(p.Columns)
	}
	return s
}

// known is how it is known that the table points to the other.
func (p Pointing) known() string {
	if p.CountedAt == nil {
		if p.TestedBy == "" {
			return "declared"
		}
		return asset.ForeignKey{TestedBy: name(cut(line(p.TestedBy), maxSource)), Tested: p.Tested}.Said()
	}
	s := "found by Marmot"
	if p.Confirmed != nil {
		s = "a person said so on " + p.Confirmed.At.UTC().Format("2 January 2006")
		if p.Against {
			s += ", but what was found since speaks against it"
		}
	}
	if p.Seen {
		s += " and in people's SQL"
	}
	if p.AsText {
		s += " (compare as text, trimmed, in upper case and without leading zeros)"
	}
	return s
}

// nearTable is one that may point to another.
type nearTable struct {
	id, mrn string
	// linked is whether its source says so, and counted whether Marmot found a join.
	linked, counted bool
}

// pointing are the tables that may point to one, those that lineage links first and then those queried most since a time. A partition is left out where its table does too.
func (s store) pointing(ctx context.Context, a *asset.Asset, since time.Time) ([]nearTable, error) {
	var lists []string
	for _, n := range spellings(a) {
		raw, err := json.Marshal(map[string]any{foreignList: []any{map[string]string{"referenced_table": n}}})
		if err != nil {
			return nil, err
		}
		lists = append(lists, string(raw))
	}
	leads, err := json.Marshal([]any{map[string]any{"to": a.ID}})
	if err != nil {
		return nil, err
	}
	found, err := json.Marshal([]any{map[string]any{"to": a.ID, "standing": joinfinder.Fact}})
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `
		WITH near AS (
			SELECT h.id, true AS linked, false AS counted FROM lineage_edges e JOIN assets h ON h.mrn = e.source_mrn
			WHERE e.target_mrn = $1 AND e.type = 'FOREIGN_KEY'
			UNION ALL
			SELECT h.id, false, false FROM unnest($2::text[]) says JOIN assets h ON h.metadata @> says::jsonb
			UNION ALL
			SELECT f.asset_id, false, true FROM asset_facts f
			WHERE f.kind = '`+kindJoin+`' AND f.field_path <> '' AND f.fact @> $3::jsonb
				AND (f.fact @> $7::jsonb OR EXISTS (SELECT 1 FROM asset_facts r WHERE r.asset_id = f.asset_id AND r.schema_name = '' AND r.field_path = f.field_path AND r.kind = '`+kindRefused+`' AND r.fact @> '{"right": true}')) AND f.source IN (
				SELECT s.name FROM asset_schedules link JOIN ingestion_schedules s ON s.id = link.schedule_id WHERE link.asset_id = $4)
		), each AS (
			SELECT a.id, a.mrn, a.name, bool_or(n.linked) AS linked, bool_or(n.counted) AS counted FROM near n JOIN assets a ON a.id = n.id GROUP BY a.id
		)
		SELECT a.id, a.mrn, a.linked, a.counted FROM each a
		LEFT JOIN (SELECT mrn, sum(queries) AS queries FROM data_query_table_stats_hourly
			WHERE bucket >= $5 AND mrn IN (SELECT mrn FROM each) GROUP BY mrn) u ON u.mrn = a.mrn
		WHERE a.id <> $4 AND a.mrn IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM asset_partitions p WHERE p.asset_id = a.id AND p.tables && ARRAY(SELECT id::text FROM each))
		ORDER BY a.linked DESC, COALESCE(u.queries, 0) DESC, a.name, a.mrn LIMIT $6`, *a.MRN, lists, leads, a.ID, since, maxPointing+1, found)
	if err != nil {
		return nil, fmt.Errorf("reading what points to a table: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (nearTable, error) {
		var n nearTable
		return n, row.Scan(&n.id, &n.mrn, &n.linked, &n.counted)
	})
}

// spellings are the names a key may have for a table: alone, with its schema and with its database, as the catalogue writes them and in either case, since a test's source may write them in another.
func spellings(a *asset.Asset) []string {
	names := []string{tableName(a)}
	if a.Name != nil {
		names = append(names, *a.Name)
	}
	if m, err := mrn.ParseMRN(*a.MRN); err == nil {
		for at := m.Name; at != ""; {
			names = append(names, at)
			_, at, _ = strings.Cut(at, ".")
		}
	}
	for _, n := range slices.Clone(names) {
		names = append(names, strings.ToLower(n), strings.ToUpper(n))
	}
	slices.Sort(names)
	return slices.Compact(names)
}
