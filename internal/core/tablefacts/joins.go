package tablefacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
	"github.com/marmotdata/marmot/internal/fault"
)

// joinRow is what some columns of a table may refer to: every table that was considered, since one that was left out may be what people's SQL joins.
type joinRow struct {
	assetID string
	// columns are in the order of their names.
	columns []string
	joins   []joinFact
	source  string
	// at is when they were counted.
	at time.Time
}

// joinFact is one of them as it is stored.
type joinFact struct {
	To string `json:"to"`
	// ToColumns pair with the row's columns by position, and so do Types, the types of the two.
	ToColumns []string    `json:"to_columns"`
	Types     [][2]string `json:"types"`
	AsText    bool        `json:"as_text,omitempty"`
	// Counted is what the count alone makes of it, and Standing what is made of it with what people's SQL says.
	Counted  joinfinder.Standing `json:"counted"`
	Standing joinfinder.Standing `json:"standing"`
	Doubts   []joinfinder.Doubt  `json:"doubts,omitempty"`
	// Elsewhere is set where people's SQL joins the columns to another table and not to this one.
	Elsewhere bool             `json:"elsewhere,omitempty"`
	Match     joinfinder.Match `json:"match"`
	asked
	Witness *joinWitness `json:"witness,omitempty"`
}

// asked is the statement that counted a join.
type asked struct {
	Statement string `json:"statement,omitempty"`
	QueryID   string `json:"query_id,omitempty"`
}

// joinWitness is where people's SQL has the join.
type joinWitness struct {
	Where string    `json:"where"`
	Asset string    `json:"asset,omitempty"`
	At    time.Time `json:"at"`
}

// joinLook is how far a source was looked through for joins. It is kept beside one of its tables, with an empty column.
type joinLook struct {
	// settled is when what was counted was last held against people's SQL.
	settled time.Time
	// Tables stands for the tables there were with what bears on their joins, and Changed is when that last became something else.
	Tables  string    `json:"tables"`
	Changed time.Time `json:"changed"`
	// Tried is when the joins of some columns were last tried, by joinRow.key.
	Tried map[string]joinTry `json:"tried"`
	// Broken means that the source stopped answering or the server ended, so that the next run goes on at once.
	Broken bool `json:"broken,omitempty"`
	// Asked is how many statements the source was asked since Day, which begins anew after minAge.
	Day   time.Time `json:"day"`
	Asked int       `json:"asked"`
}

// joinTry is when and how the joins of some columns were tried.
type joinTry struct {
	At time.Time `json:"at"`
	// Open means that a count gave no result, and Slow that it took too long.
	Open bool `json:"open,omitempty"`
	Slow bool `json:"slow,omitempty"`
}

// due reports whether columns are to be tried again. What was counted stands for a time and until the tables change, what was not is due at once and what was too slow is left alone for long.
func (t joinTry) due(now, changed time.Time, again time.Duration) bool {
	switch {
	case t.Slow:
		return now.Sub(t.At) >= unusedAge
	case t.Open:
		return true
	}
	return t.At.Before(changed) || now.Sub(t.At) >= again
}

// path is how a set of columns is kept.
func (r joinRow) path() string {
	raw, _ := json.Marshal(r.columns) //nolint:errchkjson // strings
	return string(raw)
}

// key is what a row is about.
func (r joinRow) key() string { return r.assetID + " " + r.path() }

const (
	// lapsingAge is from when on what was counted is counted again before anything new. It is half of toldAge, so that a run a month is enough and what one run counted another can count again in time.
	lapsingAge = toldAge / 2
	// triedAge is how long such a count waits after a try that gave nothing, so that those that never do don't take every run.
	triedAge = 7 * 24 * time.Hour
	// maxAsked is how many statements for joins a source is asked in a day, however many runs it has.
	maxAsked = 400
	// maxColumns is how many columns of a source are looked at, those of the tables used most.
	maxColumns = 500_000
	// maxSaveTime is how long what was counted may take to be checked again and kept, and maxStopTime how long of that a server that stops waits for it.
	maxSaveTime, maxStopTime = time.Minute, 5 * time.Second
)

// maxJoinPath is what fits the index of what is kept.
const maxJoinPath = 1000

// known is a table with what bears on its joins.
type known struct {
	*asset.Asset
	columns map[string]string
	keys    []asset.ForeignKey
	// wrong are the keys that only a test showed and somebody turned off.
	wrong []asset.ForeignKey
	about *table
}

// tables reads each table once.
type tables struct {
	JoinReader
	read map[string]*known
}

func (r JoinReader) tables() tables { return tables{r, map[string]*known{}} }

// get is a table, or nil when it is gone.
func (ts tables) get(ctx context.Context, id string) (*known, error) {
	err := ts.load(ctx, []string{id})
	return ts.read[id], err
}

// load reads those of some tables that were not read yet, in one go. One that is gone is nil.
func (ts tables) load(ctx context.Context, ids []string) error {
	var missing []string
	for _, id := range ids {
		if _, ok := ts.read[id]; !ok {
			ts.read[id] = nil
			missing = append(missing, id)
		}
	}
	for some := range slices.Chunk(missing, asset.MaxBatchIDs) {
		list, err := ts.reader.assets.GetByIDs(ctx, some)
		if err != nil {
			return fmt.Errorf("reading the tables of joins: %w", err)
		}
		told, err := ts.reader.Told(ctx, list...)
		if err != nil {
			return err
		}
		for i, a := range list {
			t := &known{Asset: a, columns: map[string]string{}}
			for _, c := range asset.Columns(a.Schema) {
				t.columns[c.Name] = c.Type
			}
			t.keys, _ = asset.ForeignKeys(told[i].Metadata)
			if told[i] != a {
				all, _ := asset.ForeignKeys(a.Metadata)
				t.wrong = slices.DeleteFunc(all, func(k asset.ForeignKey) bool {
					return slices.ContainsFunc(t.keys, func(o asset.ForeignKey) bool { return reflect.DeepEqual(k, o) })
				})
			}
			ts.read[a.ID] = t
		}
	}
	return nil
}

// describe reads what is said of those of some tables of which it was not read yet, in one go.
func (ts tables) describe(ctx context.Context, ids ...string) error {
	var list []*asset.Asset
	for _, id := range slices.Compact(slices.Sorted(slices.Values(ids))) {
		if t := ts.read[id]; t != nil && t.about == nil {
			list = append(list, t.Asset)
		}
	}
	if len(list) == 0 {
		return nil
	}
	about, err := ts.reader.describeAll(ctx, list)
	for _, a := range list {
		ts.read[a.ID].about = about[a.ID]
	}
	return err
}

// know is load with what is said of each.
func (ts tables) know(ctx context.Context, ids []string) error {
	if err := ts.load(ctx, ids); err != nil {
		return err
	}
	return ts.describe(ctx, ids...)
}

// marked reports whether something says of a table or of one of the columns that it is sensitive. Its name alone does not, since only the numbers of a count leave the source.
func (ts tables) marked(ctx context.Context, t *known, columns []string) (bool, error) {
	if err := ts.describe(ctx, t.ID); err != nil {
		return false, err
	}
	return slices.ContainsFunc(columns, t.about.ColumnMarked), nil
}

// declares reports whether the source says itself what the columns refer to, alone or with others.
func (t *known) declares(columns []string) bool {
	return slices.ContainsFunc(t.keys, func(k asset.ForeignKey) bool {
		return !slices.ContainsFunc(columns, func(c string) bool {
			return !slices.ContainsFunc(k.Columns, func(d string) bool { return strings.EqualFold(c, d) })
		})
	})
}

// turnedOff reports whether somebody turned off a tested key that says the same as a join.
func (t *known) turnedOff(columns []string, to *known, toColumns []string) bool {
	return slices.ContainsFunc(t.wrong, func(k asset.ForeignKey) bool {
		if len(k.Columns) != len(columns) || !t.names(k.ReferencedTable, to) {
			return false
		}
		for i, c := range columns {
			at := slices.IndexFunc(k.Columns, func(d string) bool { return strings.EqualFold(c, d) })
			if at < 0 || len(k.ReferencedColumns) > 0 && !strings.EqualFold(k.ReferencedColumns[at], toColumns[i]) {
				return false
			}
		}
		return true
	})
}

// names reports whether a key of t that refers to a table by this name means to. A name alone is that of a table in t's own schema, and one with a database is that of a table there.
func (t *known) names(name string, to *known) bool {
	if to.Name == nil && to.MRN == nil {
		return false
	}
	schema := func(k *known) string { s, _ := k.Metadata["schema"].(string); return strings.ToLower(s) }
	said, is := "."+strings.ToLower(name), "."+strings.ToLower(tableName(to.Asset))
	switch {
	case to.Name != nil && strings.EqualFold(name, *to.Name):
		return schema(t) == "" || schema(to) == "" || schema(t) == schema(to)
	case said == is || schema(to) == "":
		return strings.HasSuffix(said, is)
	case strings.HasSuffix(said, is) && to.MRN != nil:
		// Names in an MRN have no blanks, and it may not name the database
		in := "." + strings.ToLower((*to.MRN)[strings.LastIndex(*to.MRN, "/")+1:])
		said, is = strings.ReplaceAll(said, " ", "-"), strings.ReplaceAll(is, " ", "-")
		return in == is || strings.HasSuffix(in, said)
	}
	return false
}

// without leaves the joins out of a row that a tested key said and somebody turned off.
func (ts tables) without(r joinRow) joinRow {
	from := ts.read[r.assetID]
	if from == nil || len(from.wrong) == 0 {
		return r
	}
	r.joins = slices.DeleteFunc(slices.Clone(r.joins), func(j joinFact) bool {
		to := ts.read[j.To]
		return to != nil && len(j.ToColumns) == len(r.columns) && from.turnedOff(r.columns, to, j.ToColumns)
	})
	return r
}

// holds reports whether a join can still be true and told: its tables and columns are there with the types that were counted, nobody marked one and the source declares none.
func (ts tables) holds(ctx context.Context, r joinRow, j joinFact) (bool, error) {
	from, err := ts.get(ctx, r.assetID)
	if err != nil {
		return false, err
	}
	to, err := ts.get(ctx, j.To)
	if err != nil || from == nil || to == nil || from.declares(r.columns) || len(j.Types) != len(r.columns) || len(j.ToColumns) != len(r.columns) {
		return false, err
	}
	for i, c := range r.columns {
		a, hasA := from.columns[c]
		b, hasB := to.columns[j.ToColumns[i]]
		if !hasA || !hasB || j.Types[i] != [2]string{a, b} {
			return false, nil
		}
	}
	if marked, err := ts.marked(ctx, from, r.columns); err != nil || marked {
		return false, err
	}
	marked, err := ts.marked(ctx, to, j.ToColumns)
	return !marked, err
}

// allHold reports whether every join of a row holds.
func (ts tables) allHold(ctx context.Context, r joinRow) (bool, error) {
	for _, j := range r.joins {
		if holds, err := ts.holds(ctx, r, j); err != nil || !holds {
			return false, err
		}
	}
	return true, nil
}

// JoinReader gives the joins between tables that Marmot found.
type JoinReader struct{ reader *Reader }

// Sees tells which assets someone may view, by MRN.
type Sees func(ctx context.Context, mrns []string) (map[string]bool, error)

// SeesAll is Sees for someone who may view every asset or none.
func SeesAll(ok bool) Sees {
	return func(_ context.Context, mrns []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, m := range mrns {
			out[m] = ok
		}
		return out, nil
	}
}

// Joins is JoinReader.Of over what the reader reads. A nil reader gives none, as with data queries off.
func (r *Reader) Joins(ctx context.Context, a *asset.Asset, sees Sees) ([]KnownJoin, error) {
	if r == nil || r.countsOff {
		return nil, nil
	}
	return JoinReader{r}.Of(ctx, a, sees)
}

// KnownJoin is a join nobody declared that can be told.
type KnownJoin struct {
	// ID names the line for turning it off.
	ID      string       `json:"id"`
	Columns []string     `json:"columns"`
	To      *asset.Asset `json:"-"`
	// Table is To with its schema, as SQL names it.
	Table     string   `json:"to"`
	ToMRN     string   `json:"to_mrn"`
	ToColumns []string `json:"to_columns"`
	// AsText is set where the two are written differently, so that they match as text without blanks, capitals and zeros in front.
	AsText bool `json:"as_text,omitempty"`
	// All is set where every value was found in the other table, and otherwise nearly every row's was. Seen is set where people's SQL has the join too.
	All  bool `json:"all,omitempty"`
	Seen bool `json:"seen,omitempty"`
	// Values is how many different values the columns had, ValuesFound how many of them the other table has, and SeenIn where people's SQL has the join, for who may view that.
	Values      int64  `json:"values,omitempty"`
	ValuesFound int64  `json:"values_found,omitempty"`
	SeenIn      string `json:"seen_in,omitempty"`
	// Why says in a few words what it rests on.
	Why string `json:"why"`
	// Guess is set where only a count that may be chance speaks for it, which a person alone is shown, and Doubt says what leaves it open.
	Guess bool   `json:"guess,omitempty"`
	Doubt string `json:"doubt,omitempty" enums:"counts_up,few"`
	// Confirmed is who said that it is right. Against is set where the last count, or SQL that people wrote since, doesn't bear that out.
	Confirmed *Confirmed `json:"confirmed,omitempty"`
	Against   bool       `json:"against,omitempty"`
	CheckedAt time.Time  `json:"checked_at"`
	Source    string     `json:"source"`
	// Proved is set where it needs nobody's word.
	Proved bool `json:"-"`
	types  [][2]string
} // @name KnownJoin

// What leaves a guess open: values that count up are found in any list that does, and few are found in many.
const (
	DoubtCountsUp = "counts_up"
	DoubtFew      = "few"
)

// Of gives what the columns of a table refer to, as found by Marmot, to someone who may view both tables. A place in people's SQL is named only to who may view that too. What no longer fits the tables is left out and deleted. A guess is told only by a reader for a person, or once somebody said that it is right, nor is a join of which either table is no longer in the source it was counted in or that source is not checked now. However many joins there are, it reads as often as for one.
func (r JoinReader) Of(ctx context.Context, a *asset.Asset, sees Sees) ([]KnownJoin, error) {
	if a == nil || a.MRN == nil {
		return nil, nil
	}
	found, err := r.found(ctx, []string{a.ID}, "", sees)
	if err != nil {
		return nil, err
	}
	var out []KnownJoin
	for _, j := range found {
		out = append(out, j.KnownJoin)
	}
	return out, nil
}

// heldJoin is a join with the table that holds the key.
type heldJoin struct {
	KnownJoin
	from *asset.Asset
	// personal is set where a column of either side is named or marked as something about one person.
	personal bool
}

// mayTell is one join of a row that may be told.
type mayTell struct {
	joinRow
	j joinFact
	// right is who said that it is.
	right *Confirmed
}

// candidates are what may be told of a row: the join that is a fact, those a person said are right and that were counted and, where there is neither and guesses is set, one that is worth asking about.
func (r joinRow) candidates(off refusals, guesses bool) []mayTell {
	var out []mayTell
	for _, j := range r.joins {
		if right := off.right(r.lineID(j), j.Types); right != nil && j.Counted != joinfinder.NotChecked || j.Standing == joinfinder.Fact {
			out = append(out, mayTell{r, j, right})
		}
	}
	if len(out) == 0 && guesses {
		for _, j := range r.joins {
			if j.Counted == joinfinder.Guess && j.Standing == joinfinder.Guess && !j.Elsewhere {
				out = append(out, mayTell{r, j, nil})
			}
		}
	}
	return out
}

// worthAsking reports whether a guess between two tables is good enough to ask a person about.
func (c mayTell) worthAsking(from, to *known) bool {
	v := joinfinder.Verdict{Join: joinfinder.Join{From: joinTable(from), To: joinTable(to), FromColumns: c.columns, ToColumns: c.j.ToColumns}, Standing: c.j.Standing, Doubts: c.j.Doubts, Match: c.j.Match}
	return v.WorthAsking()
}

// found is Of for several tables, or for their joins to one table alone where that is given.
func (r JoinReader) found(ctx context.Context, from []string, only string, sees Sees) ([]heldJoin, error) {
	rows, err := r.reader.store.joins(ctx, "asset_id", from...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	off, err := r.reader.store.refusedOf(ctx, from)
	if err != nil {
		return nil, err
	}
	// Of two sources that hold a table the last to be counted is right, as in Reader.Of
	newest := map[string]joinRow{}
	for _, row := range rows {
		if n, ok := newest[row.assetID]; !ok || row.at.After(n.at) {
			newest[row.assetID] = row
		}
	}
	var ids []string
	for i, row := range rows {
		if row.source != newest[row.assetID].source {
			rows[i].joins = nil
			continue
		}
		rows[i].joins = slices.DeleteFunc(row.joins, func(j joinFact) bool { return off[row.assetID].has(row.lineID(j), j.Types...) })
		for _, c := range rows[i].candidates(off[row.assetID], r.reader.guesses) {
			if only != "" && c.j.To != only {
				continue
			}
			ids = append(ids, row.assetID, c.j.To)
			if w := c.j.Witness; w != nil {
				ids = append(ids, w.Asset)
			}
		}
	}
	ts := r.tables()
	if err := ts.load(ctx, ids); err != nil {
		return nil, err
	}
	var list []mayTell
	for _, row := range rows {
		row = ts.without(row)
		// Nor once the test is gone that somebody turned off
		row.joins = slices.DeleteFunc(slices.Clone(row.joins), func(j joinFact) bool {
			from, to := ts.read[row.assetID], ts.read[j.To]
			return from != nil && to != nil && off[from.ID].hasTest(asset.Columns(from.Schema), asset.ForeignKey{Columns: row.columns, ReferencedTable: tableName(to.Asset), ReferencedColumns: j.ToColumns})
		})
		for _, c := range row.candidates(off[row.assetID], r.reader.guesses) {
			if only == "" || c.j.To == only {
				list = append(list, c)
			}
		}
	}
	// One that comes up in the place of another was not among them, and is held against what may be viewed just the same
	ids = nil
	for _, c := range list {
		ids = append(ids, c.assetID, c.j.To)
	}
	if err := ts.load(ctx, ids); err != nil {
		return nil, err
	}
	var mrns []string
	for _, t := range ts.read {
		if t != nil && t.MRN != nil {
			mrns = append(mrns, *t.MRN)
		}
	}
	seen, err := sees(ctx, mrns)
	if err != nil {
		return nil, err
	}
	// Before anything else of the other tables is read, so that not even an error tells of one that may not be viewed
	list = slices.DeleteFunc(list, func(c mayTell) bool {
		return slices.ContainsFunc([]string{c.assetID, c.j.To}, func(id string) bool {
			t := ts.read[id]
			return t != nil && (t.MRN == nil || !seen[*t.MRN])
		})
	})
	joined := map[string][]string{}
	var all []string
	for _, c := range list {
		joined[c.source] = append(joined[c.source], c.assetID, c.j.To)
		all = append(all, c.assetID, c.j.To)
	}
	if err := ts.describe(ctx, all...); err != nil {
		return nil, err
	}
	checked := map[string]bool{}
	for source, ids := range joined {
		are, err := r.reader.store.checked(ctx, source, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range are {
			checked[source+" "+id] = true
		}
	}
	var out []heldJoin
	for _, c := range list {
		row, j := c.joinRow, c.j
		holds, err := ts.holds(ctx, row, j)
		if err != nil {
			return nil, err
		}
		if !holds || r.reader.now().Sub(row.at) > toldAge {
			if err := r.reader.store.forgetJoin(context.WithoutCancel(ctx), row); err != nil {
				log.Warn().Err(err).Str("asset_id", row.assetID).Msg("Could not delete a join that no longer fits its tables")
			}
			continue
		}
		if !checked[row.source+" "+row.assetID] || !checked[row.source+" "+j.To] {
			continue
		}
		from, to := ts.read[row.assetID], ts.read[j.To]
		fact, why, seenIn := j.Standing == joinfinder.Fact, "the name fits and the values are there", ""
		if j.Witness != nil {
			if place := ts.read[j.Witness.Asset]; place == nil {
				// Without the place the join is a guess again
				fact = false
			} else {
				why = "also joined this way in a query"
				if place.MRN != nil && seen[*place.MRN] {
					seenIn = j.Witness.Where
					why = "also joined this way in " + seenIn
				}
			}
		}
		personal := slices.ContainsFunc(row.columns, from.about.ColumnHeld) || slices.ContainsFunc(j.ToColumns, to.about.ColumnHeld)
		k := KnownJoin{ID: row.lineID(j), types: j.Types, Values: j.Match.Values, ValuesFound: j.Match.ValuesFound, SeenIn: seenIn, Columns: row.columns, To: to.Asset, Table: tableName(to.Asset), ToMRN: *to.MRN, ToColumns: j.ToColumns, AsText: j.AsText, All: j.Match.Values > 0 && j.Match.ValuesFound == j.Match.Values, Seen: fact && j.Witness != nil, Why: why, CheckedAt: row.at, Source: row.source, Confirmed: c.right, Proved: fact}
		if !fact {
			switch {
			case c.right != nil:
				k.Why = "somebody said that it is right"
				k.Against = j.Standing == joinfinder.Dropped || j.Elsewhere
			case j.Witness == nil && c.worthAsking(from, to):
				k.Guess, k.Doubt, k.Why = true, DoubtCountsUp, "the values are there, but may be by chance"
				if j.Match.TooFew() {
					k.Doubt = DoubtFew
				}
			default:
				continue
			}
			if personal {
				k.Values, k.ValuesFound = 0, 0
			}
		}
		out = append(out, heldJoin{personal: personal, from: from.Asset, KnownJoin: k})
	}
	return out, nil
}

// tableName is a table's name with its schema, where that is known.
func tableName(a *asset.Asset) string {
	name := a.MRN
	if a.Name != nil {
		name = a.Name
	}
	if schema, _ := a.Metadata["schema"].(string); schema != "" {
		return schema + "." + *name
	}
	return *name
}

// line says a join in words that are the same for every one, with nothing a person wrote but the names of the tables and columns.
func (j KnownJoin) line() string {
	found := "nearly every row has its match"
	if j.All {
		found = "every value is found there"
	}
	if j.Seen {
		found += " and people's SQL joins them too"
	}
	how := "counted on " + j.CheckedAt.UTC().Format("2 January 2006") + ": " + found
	switch {
	case j.Confirmed != nil && j.Against:
		how = "a person said on " + j.Confirmed.At.UTC().Format("2 January 2006") + " that it is right, but what was found on " + j.CheckedAt.UTC().Format("2 January 2006") + " speaks against it, so check it before relying on it"
	case j.Confirmed != nil:
		how = "a person said on " + j.Confirmed.At.UTC().Format("2 January 2006") + " that it is right; " + how
	}
	said := strings.TrimSuffix(referenceLine(asset.ForeignKey{Columns: j.Columns, ReferencedTable: j.Table, ReferencedColumns: j.ToColumns}), ".") +
		" (not declared; " + how + ")."
	if j.AsText {
		said += " They are written differently, so compare both as text, trimmed, in upper case and without leading zeros."
	}
	return said
}

// WithJoins is the table with the joins Marmot found, as Reader gives them, without guesses, since models read the lines of it.
func (t Table) WithJoins(joins []KnownJoin) Table {
	t.Joins = slices.DeleteFunc(slices.Clone(joins), func(j KnownJoin) bool { return j.Guess })
	return t
}

// maxJoins is how many joins a card lists, and maxJoinsBeside how many stand beside one query's result.
const maxJoins, maxJoinsBeside = 10, 2

// JoinLines are the joins Marmot found, one a line, for a card.
func (t Table) JoinLines() []string {
	var out []string
	for _, j := range t.Joins {
		if l := j.line(); utf8.RuneCountInString(l) <= maxKeyLine && len(out) < maxJoins {
			out = append(out, l)
		}
	}
	return out
}

// MoreJoins says how many joins JoinLines leaves out, or nothing where it lists them all.
func (t Table) MoreJoins() string {
	if n := len(t.Joins) - len(t.JoinLines()); n > 0 {
		return fmt.Sprintf("and %d more", n)
	}
	return ""
}

// joinPlugins are those whose sources take the SQL that counts a join.
var joinPlugins = []string{"postgresql", "timescale"}

// findJoins looks for joins between the tables of a source by counting, and holds what was counted against the SQL people wrote.
func (c *Checker) findJoins(ctx context.Context, run *sourceRun, list []dataquery.CheckTable) error {
	if ctx.Err() != nil {
		return nil
	}
	if len(list) == 0 || !slices.Contains(joinPlugins, list[0].Plugin) {
		// Those of tables it had or of a plugin it had
		return c.store.forgetJoins(ctx, run.source)
	}
	last, err := c.store.joinLook(ctx, run.source)
	if err != nil {
		return err
	}
	rows, err := c.store.joins(ctx, "source", run.source)
	if err != nil {
		return err
	}
	ts := JoinReader{c.reader}.tables()
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.assetID)
		for _, j := range r.joins {
			ids = append(ids, j.To)
		}
	}
	if err := ts.know(ctx, ids); err != nil {
		return err
	}
	kept, known := rows[:0:0], map[string]bool{}
	for _, r := range rows {
		r = ts.without(r)
		if holds, err := ts.allHold(ctx, r); err != nil {
			return err
		} else if holds && len(r.joins) > 0 {
			kept = append(kept, r)
			known[r.key()] = true
		} else if err := c.store.forgetJoin(ctx, r); err != nil {
			return err
		}
	}
	now := c.now()
	if now.Sub(last.Day) >= minAge {
		last.Day, last.Asked = now, 0
	}
	if now.Sub(last.settled) < minAge && !last.Broken || last.Asked >= maxAsked {
		return nil
	}
	if list, err = ts.knowMost(ctx, run.source, list, maxColumns); err != nil || len(list) == 0 {
		return err
	}
	// Kept before anything is asked and as if all were, so that a run whose counts cannot be kept is not made again at once
	begun := last
	begun.settled, begun.Broken, begun.Asked = now, false, maxAsked
	look := func(l joinLook) error {
		save, cancel := saving(ctx)
		defer cancel()
		return c.store.saveLook(save, run.source, list[0].AssetID, l)
	}
	if err := look(begun); err != nil {
		return err
	}

	j := &joinCounter{checker: c, run: run, tables: ts, list: map[string]dataquery.CheckTable{}, asked: map[string]asked{}, busy: map[string]int{}, before: last.Tried, tried: map[string]joinTry{}, counted: map[string]time.Time{}, now: now, again: unusedAge, daily: map[string]bool{}, known: known, stepped: map[string]bool{}, beside: list[0].AssetID}
	var found []*joinfinder.Table
	var named []sqlwitness.Table
	for _, t := range list {
		a := ts.read[t.AssetID]
		if a == nil || a.Name == nil || a.MRN == nil {
			continue
		}
		j.list[t.AssetID] = t
		table := joinTable(a)
		named = append(named, namedTable(a, table))
		if t.Database != "" {
			// Schemas of one name in two databases have nothing to do with each other
			table.Database, table.Schema = t.Database, t.Database+"."+table.Schema
		}
		found = append(found, table)
	}
	// What was counted with a table that is not of the source any more
	kept = slices.DeleteFunc(kept, func(r joinRow) bool {
		_, from := j.list[r.assetID]
		return !from || slices.ContainsFunc(r.joins, func(f joinFact) bool { _, to := j.list[f.To]; return !to })
	})
	// First, so that nothing is counted for a result that could not be kept
	seen, err := c.seen(ctx, named)
	if err != nil {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// Nothing was asked yet, so the next run may
			err = errors.Join(err, look(last))
		}
		return err
	}
	for _, r := range kept {
		j.counted[r.key()] = r.at
		j.daily[r.key()] = slices.ContainsFunc(r.joins, func(f joinFact) bool { return j.list[f.To].Queries > 0 })
	}
	if print := ts.print(found); print != last.Tables {
		last.Tables, last.Changed = print, now
	}
	j.changed = last.Changed
	begun.Tables, begun.Changed = last.Tables, last.Changed
	j.begun, j.found, j.declared, j.seen, j.next = begun, found, ts.declared(found), seen, time.Now().Add(c.pause(0))
	verdicts := joinfinder.Find(ctx, found, j, joinfinder.Limits{Statements: maxAsked - last.Asked, Line: j, Wrong: j.wrong, Decided: j.step})
	if j.off {
		return nil
	}
	before, counted := kept, j.rows(verdicts, now)
	kept = merged(before, counted, j.stays)
	save, cancel := saving(ctx)
	defer cancel()
	said, err := c.store.saidRight(save, slices.Concat(before, counted))
	if err != nil {
		return err
	}
	kept = withSaid(kept, before, counted, said)
	settle(kept, found, j.declared, seen)
	last.settled, last.Tried, last.Asked = now, j.tried, last.Asked+j.count
	last.Broken = j.broken || len(j.busy) > 0 || errors.Is(ctx.Err(), context.Canceled)
	// What was marked or changed since the run began is not kept
	fresh := JoinReader{c.reader}.tables()
	ids = nil
	for _, r := range kept {
		ids = append(ids, r.assetID)
		for _, j := range r.joins {
			ids = append(ids, j.To)
		}
	}
	if err := fresh.know(save, ids); err != nil {
		return err
	}
	var still []joinRow
	for _, r := range kept {
		r = fresh.without(r)
		if holds, err := fresh.allHold(save, r); err != nil {
			return err
		} else if holds && len(r.joins) > 0 {
			still = append(still, r)
		}
	}
	return errors.Join(j.err, c.store.saveJoins(save, run.source, list[0].AssetID, last, still))
}

// saving is a context to keep what was counted in, also when the time of the run is over. A server that stops does not wait for all of it.
func saving(ctx context.Context) (context.Context, context.CancelFunc) {
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), maxSaveTime)
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			time.AfterFunc(maxStopTime, cancel)
		}
	})
	return save, func() { stop(); cancel() }
}

// knowMost reads the tables of a source, those used most first, until they have most columns, and gives those it read.
func (ts tables) knowMost(ctx context.Context, source string, list []dataquery.CheckTable, most int) ([]dataquery.CheckTable, error) {
	columns, n := 0, 0
	for some := range slices.Chunk(list, asset.MaxBatchIDs) {
		var ids []string
		for _, t := range some {
			ids = append(ids, t.AssetID)
		}
		if err := ts.know(ctx, ids); err != nil {
			return nil, err
		}
		for _, id := range ids {
			if t := ts.read[id]; t != nil {
				columns += len(t.columns)
			}
			if columns > most {
				log.Info().Str("source", source).Int("tables", n).Int("of", len(list)).Msg("Marmot looks for joins only between the tables of a source that are used most, as all have too many columns")
				return list[:n], nil
			}
			n++
		}
	}
	return list, nil
}

// joinTable is a table as the finder takes it.
func joinTable(a *known) *joinfinder.Table {
	t := &joinfinder.Table{ID: a.ID, Name: *a.Name}
	t.Schema, _ = a.Metadata["schema"].(string)
	for _, c := range asset.Columns(a.Schema) {
		t.Columns = append(t.Columns, joinfinder.Column{Name: c.Name, Type: c.Type})
	}
	if facts := Of(a.Providers, a.Schema, a.Metadata); facts.Unique {
		for _, k := range facts.Key {
			if i := slices.IndexFunc(t.Columns, func(c joinfinder.Column) bool { return strings.EqualFold(c.Name, k) }); i >= 0 {
				t.Key = append(t.Key, t.Columns[i].Name)
			}
		}
		if len(t.Key) < len(facts.Key) {
			t.Key = nil
		}
	}
	return t
}

// namedTable is a table as SQL names it.
func namedTable(a *known, t *joinfinder.Table) sqlwitness.Table {
	out := sqlwitness.Table{ID: t.ID, Path: []string{t.Schema, t.Name}}
	if m, err := mrn.ParseMRN(*a.MRN); err == nil {
		out.Path = m.Path()
	}
	for _, c := range t.Columns {
		out.Columns = append(out.Columns, sqlwitness.Column{Name: c.Name, Type: c.Type})
	}
	return out
}

// print stands for the tables, their columns with their types and marks, and the keys their source declares.
func (ts tables) print(tables []*joinfinder.Table) string {
	var all []asset.SchemaColumn
	for _, t := range slices.SortedFunc(slices.Values(tables), func(a, b *joinfinder.Table) int { return strings.Compare(a.ID, b.ID) }) {
		k := ts.read[t.ID]
		all = append(all, asset.SchemaColumn{Name: t.ID, Type: fmt.Sprint(t.Key, places(k.keys))})
		if len(k.wrong) > 0 {
			all = append(all, asset.SchemaColumn{Name: t.ID, Type: fmt.Sprint("wrong", places(k.wrong))})
		}
		for _, c := range t.Columns {
			if k.about.ColumnMarked(c.Name) {
				c.Type += " marked"
			}
			all = append(all, asset.SchemaColumn{Name: c.Name, Type: c.Type})
		}
	}
	return fingerprint(all)
}

// place is what a key joins, without who says so and the day a test of it last passed, which change without the tables.
type place struct {
	Columns           []string
	ReferencedTable   string
	ReferencedColumns []string
}

func places(keys []asset.ForeignKey) []place {
	var out []place
	for _, k := range keys {
		out = append(out, place{k.Columns, k.ReferencedTable, k.ReferencedColumns})
	}
	return out
}

// declared are the keys the source declares, as far as they name one of the tables. They are told as such already, and here they say which tables refer to the same one.
func (ts tables) declared(list []*joinfinder.Table) []joinfinder.Verdict {
	var out []joinfinder.Verdict
	// By the last part of their name, which is that of any reference to them
	last := func(name string) string { return strings.ToLower(name[strings.LastIndex(name, ".")+1:]) }
	called := map[string][]*joinfinder.Table{}
	for _, t := range list {
		called[last(t.Name)] = append(called[last(t.Name)], t)
	}
	for _, from := range list {
		for _, k := range ts.read[from.ID].keys {
			name := "." + strings.ToLower(k.ReferencedTable)
			var to []*joinfinder.Table
			for _, t := range called[last(k.ReferencedTable)] {
				if t.Schema == from.Schema && strings.EqualFold(t.Name, k.ReferencedTable) {
					to = []*joinfinder.Table{t}
					break
				}
				if strings.HasSuffix("."+strings.ToLower(t.Schema+"."+t.Name), name) || strings.HasSuffix(name, "."+strings.ToLower(t.Schema+"."+t.Name)) {
					to = append(to, t)
				}
			}
			if len(to) == 1 && len(k.ReferencedColumns) == len(k.Columns) {
				out = append(out, joinfinder.Verdict{Join: joinfinder.Join{From: from, To: to[0], FromColumns: k.Columns, ToColumns: k.ReferencedColumns}, Standing: joinfinder.Fact})
			}
		}
	}
	return out
}

// settle holds what was counted against the joins that were seen, and writes into the rows how each stands.
func settle(rows []joinRow, list []*joinfinder.Table, declared []joinfinder.Verdict, seen []joinfinder.Seen) {
	byID := map[string]*joinfinder.Table{}
	for _, t := range list {
		byID[t.ID] = t
	}
	var verdicts []joinfinder.Verdict
	for _, r := range rows {
		for _, j := range r.joins {
			v := joinfinder.Verdict{Join: joinfinder.Join{From: byID[r.assetID], To: byID[j.To], FromColumns: r.columns, ToColumns: j.ToColumns}, Standing: j.Counted, Doubts: j.Doubts, Match: j.Match, At: r.at}
			if j.AsText {
				v.Compare = joinfinder.AsText
			}
			verdicts = append(verdicts, v)
		}
	}
	settled := joinfinder.Settle(append(verdicts, declared...), seen)
	n := 0
	for _, r := range rows {
		for i := range r.joins {
			v := settled[n]
			n++
			r.joins[i].Standing, r.joins[i].Witness, r.joins[i].Elsewhere = v.Standing, nil, slices.Contains(v.Doubts, joinfinder.JoinedElsewhere)
			if v.Witness != nil {
				r.joins[i].Witness = &joinWitness{Where: v.Witness.Where, Asset: v.Witness.Asset, At: v.Witness.At}
			}
		}
	}
}

// merged puts new counts in the place of those kept. One that was not made says nothing, so what is kept of the same columns stays when it had counted that and knows of every table the new one does. Of what was not counted now, that stays which stays says.
func merged(kept, counted []joinRow, stays func(joinRow) bool) []joinRow {
	before := map[string]joinRow{}
	for _, r := range kept {
		before[r.key()] = r
	}
	var out []joinRow
	for _, r := range counted {
		old, was := before[r.key()]
		delete(before, r.key())
		// One that was never checked may stay so, as with too many to ask
		open := slices.ContainsFunc(r.joins, func(j joinFact) bool {
			return j.Counted == joinfinder.NotChecked && slices.ContainsFunc(old.joins, func(o joinFact) bool {
				return o.To == j.To && slices.Equal(o.ToColumns, j.ToColumns) && o.Counted != joinfinder.NotChecked
			})
		})
		knew := !slices.ContainsFunc(r.joins, func(j joinFact) bool {
			return !slices.ContainsFunc(old.joins, func(o joinFact) bool { return o.To == j.To && slices.Equal(o.ToColumns, j.ToColumns) })
		})
		switch {
		case was && open && knew:
			out = append(out, old)
		case slices.ContainsFunc(r.joins, joinFact.matters):
			out = append(out, r)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(before)) {
		if stays(before[k]) {
			out = append(out, before[k])
		}
	}
	return out
}

// withSaid adds the rows that are kept for nothing but the word of a person that a join in them is right, with the last count there was of it, so that both can be told where the count no longer bears it out.
func withSaid(kept, before, counted []joinRow, said func(joinRow) bool) []joinRow {
	has := map[string]bool{}
	for _, r := range kept {
		has[r.key()] = true
	}
	for _, r := range slices.Concat(counted, before) {
		if !has[r.key()] && said(r) {
			has[r.key()] = true
			kept = append(kept, r)
		}
	}
	return kept
}

// saidRight tells which rows hold a join that somebody said is right, with a count of it.
func (s store) saidRight(ctx context.Context, rows []joinRow) (func(joinRow) bool, error) {
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.assetID)
	}
	of, err := s.refusedOf(ctx, slices.Compact(slices.Sorted(slices.Values(ids))))
	return func(r joinRow) bool {
		return slices.ContainsFunc(r.joins, func(j joinFact) bool {
			return j.Counted != joinfinder.NotChecked && of[r.assetID].right(r.lineID(j), j.Types) != nil
		})
	}, err
}

// matters reports whether a join can come to be told or bears on one that is.
func (j joinFact) matters() bool {
	v := joinfinder.Verdict{Doubts: j.Doubts}
	return j.Counted == joinfinder.Fact || j.Counted == joinfinder.Guess || v.AwaitsWitness()
}

// joinCounter counts for the finder what may be counted. What it refuses comes out as not checked, so that a table that may not be read still stands in the way of another that would fit.
type joinCounter struct {
	checker *Checker
	run     *sourceRun
	tables  tables
	list    map[string]dataquery.CheckTable
	asked   map[string]asked
	// before is when columns were tried in earlier runs and tried the same as it is after this one, of those there are now.
	before, tried map[string]joinTry
	// counted is when what is kept of columns was counted.
	counted      map[string]time.Time
	now, changed time.Time
	// again is how long a count stands, and daily are the columns that lead to a table people query, whose counts stand for a day like those of its own columns.
	again time.Duration
	daily map[string]bool
	// count is how many statements were asked.
	count int
	// late is how many counts in a row took too long.
	late int
	// busy is how many counts in a row somebody was changing a table for. Of two it is not known which, so each has a few tries.
	busy map[string]int
	// stopped means that the source is to be asked nothing more, broken that this is for want of an answer and off that it was switched off. err is what went wrong in Marmot.
	stopped, broken, off bool
	err                  error
	// known are the columns of which earlier runs kept something, which stays until the end of this one, and stepped those of which this run did, see step.
	known, stepped map[string]bool
	// begun is the look that was kept before anything was asked, and beside the table it is kept beside.
	begun    joinLook
	beside   string
	found    []*joinfinder.Table
	declared []joinfinder.Verdict
	seen     []joinfinder.Seen
	// next is when the next step is due.
	next time.Time
}

// stepPause is about how long it takes until somebody who watches sees more joins, and longer where Marmot's own database is slow, so that keeping them takes a tenth of the time at most.
func stepPause(took time.Duration) time.Duration { return max(3*time.Second, 10*took) }

// step keeps what was found so far while the run goes on, so that it is told at once and a server that ends loses little of it.
func (c *joinCounter) step(ctx context.Context, all []joinfinder.Verdict) {
	begun := time.Now()
	if c.stopped || ctx.Err() != nil || begun.Before(c.next) {
		return
	}
	if err := c.keepSettled(ctx, c.rows(all, c.now)); err != nil && ctx.Err() == nil {
		log.Warn().Err(err).Str("source", c.run.source).Msg("Could not keep the joins found so far, which are kept at the end")
	}
	c.next = time.Now().Add(c.checker.pause(time.Since(begun)))
}

// unsettled reports whether more counts can change how a row stands, once settle held it against those there are: a table that refers to the same one may take JoinedElsewhere away again. Nothing else about a row hangs on others.
func (r joinRow) unsettled() bool {
	return slices.ContainsFunc(r.joins, func(j joinFact) bool { return j.Elsewhere })
}

// keepSettled keeps those of some rows that the rest of the run cannot change, and only adds: of columns that earlier runs knew something of, that stays until the end.
func (c *joinCounter) keepSettled(ctx context.Context, counted []joinRow) error {
	ctx, cancel := context.WithTimeout(ctx, maxStopTime)
	defer cancel()
	said, err := c.checker.store.saidRight(ctx, counted)
	if err != nil {
		return err
	}
	// Columns count as tried only where what came of it is kept
	look := c.begun
	look.Broken, look.Tried = true, maps.Clone(c.tried)
	var rows []joinRow
	for _, r := range counted {
		key := r.key()
		if known := c.known[key]; known || slices.ContainsFunc(r.joins, joinFact.matters) || said(r) {
			if !c.stepped[key] {
				look.Tried[key] = c.before[key]
			}
			if !known {
				rows = append(rows, r)
			}
		}
	}
	settle(rows, c.found, c.declared, c.seen)
	rows = slices.DeleteFunc(rows, func(r joinRow) bool {
		return c.stepped[r.key()] || r.unsettled()
	})
	var from, ids []string
	for _, r := range rows {
		from = append(from, r.assetID)
		for _, j := range r.joins {
			ids = append(ids, j.To)
		}
	}
	// The source counted last is the one that is told of a table, so a part would hide all that another knows of it
	others, err := c.checker.store.joins(ctx, "asset_id", from...)
	if err != nil {
		return err
	}
	fresh := c.tables.tables()
	if err := fresh.know(ctx, slices.Concat(from, ids)); err != nil {
		return err
	}
	var still []joinRow
	for _, r := range rows {
		if slices.ContainsFunc(others, func(o joinRow) bool { return o.assetID == r.assetID && o.source != c.run.source }) {
			continue
		}
		r = fresh.without(r)
		if holds, err := fresh.allHold(ctx, r); err != nil {
			return err
		} else if holds && len(r.joins) > 0 {
			still = append(still, r)
			look.Tried[r.key()] = c.tried[r.key()]
		}
	}
	if err := c.checker.store.saveLook(ctx, c.run.source, c.beside, look, still...); err != nil {
		return err
	}
	for _, r := range still {
		c.stepped[r.key()] = true
	}
	return nil
}

func keyOf(t *joinfinder.Table, columns []string) string {
	return joinRow{assetID: t.ID, columns: slices.Sorted(slices.Values(columns))}.key()
}

// Turn implements joinfinder.Line.
func (c *joinCounter) Turn(from *joinfinder.Table, columns []string) (time.Time, joinfinder.Due) {
	key := keyOf(from, columns)
	last, was := c.before[key]
	if c.tried[key] = last; !was {
		return time.Time{}, joinfinder.IsDue
	}
	again := c.again
	if c.daily[key] || c.list[from.ID].Queries > 0 {
		again = minAge
	}
	switch at, kept := c.counted[key]; {
	case !last.due(c.now, c.changed, again):
		return last.At, joinfinder.NotDue
	case kept && c.now.Sub(at) >= lapsingAge && c.now.Sub(last.At) >= triedAge:
		return last.At, joinfinder.Lapses
	}
	return last.At, joinfinder.IsDue
}

// Tried implements joinfinder.Line.
func (c *joinCounter) Tried(from *joinfinder.Table, columns []string, err error) {
	slow := errors.Is(err, dataquery.ErrCheckTimeout)
	c.tried[keyOf(from, columns)] = joinTry{At: c.now, Open: err != nil && !slow, Slow: slow}
}

// stays reports whether what is kept of some columns still stands although nothing was counted for them now: they are there, and their turn did not come or gave no result.
func (c *joinCounter) stays(r joinRow) bool {
	t, there := c.tried[r.key()]
	return there && (t == c.before[r.key()] || t.Open || t.Slow)
}

func (c *joinCounter) sql() joinfinder.Postgres {
	return joinfinder.Postgres{Quote: c.run.quote, From: func(t *joinfinder.Table) string { return c.list[t.ID].From }}
}

// may says why the columns of some tables may not be read, if so. What is marked is read anew each time, as a run takes minutes.
func (c *joinCounter) may(ctx context.Context, sides ...joinfinder.Side) error {
	if c.stopped {
		return joinfinder.ErrStop
	}
	refused := func(ts tables) bool {
		return slices.ContainsFunc(sides, func(s joinfinder.Side) bool {
			t, rows := ts.read[s.Table], c.list[s.Table].RowCount
			return t == nil || rows != nil && *rows > maxTableRows || slices.ContainsFunc(s.Columns, t.about.ColumnMarked)
		})
	}
	if refused(c.tables) {
		return joinfinder.ErrMayNot
	}
	fresh := c.tables.tables()
	var ids []string
	for _, s := range sides {
		ids = append(ids, s.Table)
	}
	if err := fresh.know(ctx, ids); err != nil {
		if ctx.Err() == nil {
			c.err = err
		}
		c.stopped, c.broken = true, !errors.Is(ctx.Err(), context.DeadlineExceeded)
		return err
	}
	if refused(fresh) {
		return joinfinder.ErrMayNot
	}
	return nil
}

// ask runs one statement, which gives a row of n numbers.
func (c *joinCounter) ask(ctx context.Context, statement string, n int, tables ...dataquery.CheckTable) ([]int64, string, error) {
	if slices.ContainsFunc(tables, func(t dataquery.CheckTable) bool { return c.busy[t.AssetID] == maxFailures }) {
		return nil, "", dataquery.ErrCheckTableBusy
	}
	c.count++
	c.checker.at(c.run.source, true, tables...)
	res, err := c.run.checks.RunCheck(ctx, c.run.source, statement, 1, &c.run.budget, tables...)
	c.checker.at(c.run.source, false)
	switch {
	case err == nil:
		c.late = 0
		for _, t := range tables {
			delete(c.busy, t.AssetID)
		}
	case errors.Is(err, dataquery.ErrCheckTableBusy):
		for _, t := range tables {
			c.busy[t.AssetID]++
		}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		// The time of the run is over, which another run at once would only use up again
		c.stopped = true
	case ctx.Err() != nil, errors.Is(err, dataquery.ErrCheckUnplanned), errors.Is(err, dataquery.ErrCheckBusy):
		c.stopped, c.broken = true, true
	case errors.Is(err, dataquery.ErrCheckOff):
		c.stopped, c.off = true, true
	case errors.Is(err, dataquery.ErrCheckTimeout):
		// One slow table says nothing of the next, but several in a row that the source has enough to do
		c.late++
		c.stopped = c.late == maxFailures
	case errors.Is(err, dataquery.ErrCheckRefused), errors.Is(err, dataquery.ErrCheckFailed), errors.Is(err, dataquery.ErrCheckBudget), errors.Is(err, dataquery.ErrCheckTooLarge), errors.Is(err, dataquery.ErrCheckCost), errors.Is(err, fault.Err):
	default:
		c.err, c.stopped, c.broken = err, true, true
	}
	if err != nil {
		log.Debug().Err(err).Str("source", c.run.source).Msg("A count for a join gave no result")
		return nil, "", err
	}
	if len(res.Rows) != 1 || len(res.Rows[0]) != n {
		return nil, "", errNoCounts
	}
	out := make([]int64, n)
	for i, cell := range res.Rows[0] {
		v, ok := number(cell)
		if !ok || v < 0 {
			return nil, "", errNoCounts
		}
		out[i] = v
	}
	return out, res.QueryID, nil
}

// Hold implements joinfinder.Counter.
func (c *joinCounter) Hold(ctx context.Context, t *joinfinder.Table, columns []string) (int64, []joinfinder.Held, error) {
	if err := c.may(ctx, joinfinder.Side{Table: t.ID, Columns: columns}); err != nil {
		return 0, nil, err
	}
	n, _, err := c.ask(ctx, c.sql().Hold(t, columns), 1+2*len(columns), c.list[t.ID])
	if err != nil {
		return 0, nil, err
	}
	held := make([]joinfinder.Held, len(columns))
	for i := range held {
		held[i] = joinfinder.Held{Filled: n[1+2*i], Distinct: n[2+2*i]}
	}
	return n[0], held, nil
}

func (c *joinCounter) wrong(j joinfinder.Join) bool {
	if c.list[j.From.ID].Database != c.list[j.To.ID].Database {
		// No statement reaches both
		return true
	}
	from, to := c.tables.read[j.From.ID], c.tables.read[j.To.ID]
	return from != nil && to != nil && from.turnedOff(j.FromColumns, to, j.ToColumns)
}

// Match implements joinfinder.Counter.
func (c *joinCounter) Match(ctx context.Context, j joinfinder.Join, how joinfinder.Compare) (joinfinder.Match, error) {
	if c.tables.read[j.From.ID].declares(j.FromColumns) {
		return joinfinder.Match{}, joinfinder.ErrMayNot
	}
	if err := c.may(ctx, joinfinder.Side{Table: j.From.ID, Columns: j.FromColumns}, joinfinder.Side{Table: j.To.ID, Columns: j.ToColumns}); err != nil {
		return joinfinder.Match{}, err
	}
	statement := c.sql().Match(j, how)
	n, id, err := c.ask(ctx, statement, 9, c.list[j.From.ID], c.list[j.To.ID])
	if err != nil {
		return joinfinder.Match{}, err
	}
	c.asked[askedKey(j)] = asked{statement, id}
	return joinfinder.Match{Rows: n[0], RowsFound: n[1], Values: n[2], ValuesFound: n[3], Run: n[4], Of: n[5], Past: n[6], Between: n[7], Holes: n[8]}, nil
}

func askedKey(j joinfinder.Join) string {
	return strings.Join(slices.Concat([]string{j.From.ID, j.To.ID}, j.FromColumns, j.ToColumns), "\x00")
}

// rows sorts verdicts by the columns they are about.
func (c *joinCounter) rows(verdicts []joinfinder.Verdict, at time.Time) []joinRow {
	var out []joinRow
	place := map[string]int{}
	for _, v := range verdicts {
		from, to := c.tables.read[v.From.ID], c.tables.read[v.To.ID]
		if from.declares(v.FromColumns) || from.turnedOff(v.FromColumns, to, v.ToColumns) {
			continue
		}
		pairs := make([][2]string, len(v.FromColumns))
		for i := range pairs {
			pairs[i] = [2]string{v.FromColumns[i], v.ToColumns[i]}
		}
		slices.SortFunc(pairs, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
		r := joinRow{assetID: v.From.ID, source: c.run.source, at: at}
		j := joinFact{To: v.To.ID, AsText: v.Compare == joinfinder.AsText, Counted: v.Standing, Standing: v.Standing, Doubts: v.Doubts, Match: v.Match, asked: c.asked[askedKey(v.Join)]}
		for _, p := range pairs {
			r.columns, j.ToColumns = append(r.columns, p[0]), append(j.ToColumns, p[1])
			j.Types = append(j.Types, [2]string{from.columns[p[0]], to.columns[p[1]]})
		}
		key := r.key()
		// Of columns it did not get through nothing is known yet
		if len(r.path()) > maxJoinPath || c.tried[key] == c.before[key] {
			continue
		}
		if _, ok := place[key]; !ok {
			place[key] = len(out)
			out = append(out, r)
		}
		out[place[key]].joins = append(out[place[key]].joins, j)
	}
	return out
}

// joins reads what is kept of some tables or of one source, as far as the source is checked now.
func (s store) joins(ctx context.Context, by string, values ...string) ([]joinRow, error) {
	rows, err := s.db.Query(ctx, `SELECT asset_id, field_path, fact, source, measured_at FROM asset_facts WHERE `+by+` = ANY($1) AND kind = '`+kindJoin+`' AND field_path <> '' AND source IN `+checkedSources("$2")+` ORDER BY asset_id, field_path, source`, values, dataquery.CheckedPlugins())
	if err != nil {
		return nil, fmt.Errorf("reading the joins of tables: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (joinRow, error) {
		var r joinRow
		var path, raw []byte
		if err := row.Scan(&r.assetID, &path, &raw, &r.source, &r.at); err != nil {
			return r, err
		}
		if err := json.Unmarshal(path, &r.columns); err != nil {
			return r, err
		}
		return r, json.Unmarshal(raw, &r.joins)
	})
}

// checked are those of some tables that are in a source that is checked now.
func (s store) checked(ctx context.Context, source string, ids []string) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT link.asset_id FROM asset_schedules link JOIN ingestion_schedules s ON s.id = link.schedule_id
		WHERE link.asset_id = ANY($1) AND s.name = $2 AND s.name IN `+checkedSources("$3"), ids, source, dataquery.CheckedPlugins())
	if err != nil {
		return nil, fmt.Errorf("asking whether the source of a join is checked: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s store) joinLook(ctx context.Context, source string) (joinLook, error) {
	var l joinLook
	var raw []byte
	err := s.db.QueryRow(ctx, `SELECT fact, measured_at FROM asset_facts WHERE source = $1 AND kind = '`+kindJoin+`' AND field_path = '' ORDER BY measured_at DESC LIMIT 1`, source).Scan(&raw, &l.settled)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, nil
	}
	if err != nil {
		return l, fmt.Errorf("reading when a source was looked through for joins: %w", err)
	}
	return l, json.Unmarshal(raw, &l)
}

// forgetJoins deletes all joins of a source.
func (s store) forgetJoins(ctx context.Context, source string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE source = $1 AND kind = '`+kindJoin+`'`, source); err != nil {
		return fmt.Errorf("deleting the joins of a source: %w", err)
	}
	return nil
}

// saveLook puts a look in the place of the one of a source and adds rows to its joins, which are left alone.
func (s store) saveLook(ctx context.Context, source, beside string, look joinLook, rows ...joinRow) error {
	batch := &pgx.Batch{}
	batch.Queue(`DELETE FROM asset_facts WHERE source = $1 AND kind = '`+kindJoin+`' AND field_path = ''`, source)
	if err := queueJoins(batch, source, beside, look, rows, " ON CONFLICT DO NOTHING"); err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return tx.SendBatch(ctx, batch).Close() }); err != nil {
		return fmt.Errorf("keeping when a source was looked through for joins: %w", err)
	}
	return nil
}

// saveJoins puts rows in the place of all joins of a source.
func (s store) saveJoins(ctx context.Context, source, beside string, look joinLook, rows []joinRow) error {
	batch := &pgx.Batch{}
	batch.Queue(`DELETE FROM asset_facts WHERE source = $1 AND kind = '`+kindJoin+`'`, source)
	if err := queueJoins(batch, source, beside, look, rows, ""); err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return tx.SendBatch(ctx, batch).Close() }); err != nil {
		return fmt.Errorf("keeping the joins of a source: %w", err)
	}
	return nil
}

// queueJoins has a look and rows written, and conflict is what becomes of a row that is there already.
func queueJoins(batch *pgx.Batch, source, beside string, look joinLook, rows []joinRow, conflict string) error {
	add := func(assetID, path string, fact any, at time.Time) error {
		raw, err := json.Marshal(fact)
		if err != nil {
			return err
		}
		// A table removed since is no longer there to say anything of
		batch.Queue(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) SELECT id, $2, '`+kindJoin+`', $3, $4, $5 FROM assets WHERE id = $1`+conflict, assetID, path, raw, source, at)
		return nil
	}
	err := add(beside, "", look, look.settled)
	for _, r := range rows {
		err = errors.Join(err, add(r.assetID, r.path(), r.joins, r.at))
	}
	return err
}

func (s store) forgetJoin(ctx context.Context, r joinRow) error {
	return s.forget(ctx, r.assetID, []fact{{column: r.path(), kind: kindJoin, source: r.source, at: r.at}})
}
