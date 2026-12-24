package tablefacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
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
	Match    joinfinder.Match    `json:"match"`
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
	// Broken means that the source stopped answering, so that the next run goes on at once.
	Broken bool `json:"broken,omitempty"`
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

// maxJoinPath is what fits the index of what is kept.
const maxJoinPath = 1000

// known is a table with what bears on its joins.
type known struct {
	*asset.Asset
	columns map[string]string
	keys    []asset.ForeignKey
	about   *table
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
		list, err := ts.catalog.GetByIDs(ctx, some)
		if err != nil {
			return fmt.Errorf("reading the tables of joins: %w", err)
		}
		for _, a := range list {
			t := &known{Asset: a, columns: map[string]string{}}
			for _, c := range asset.Columns(a.Schema) {
				t.columns[c.Name] = c.Type
			}
			t.keys, _ = asset.ForeignKeys(a.Metadata)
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
type JoinReader struct {
	reader  *Reader
	catalog Catalog
}

// NewJoinReader returns a JoinReader over what is kept in db.
func NewJoinReader(db *pgxpool.Pool, catalog Catalog, marks Marks) JoinReader {
	return JoinReader{NewReader(db, catalog, marks, nil), catalog}
}

// KnownJoin is a join nobody declared that can be told.
type KnownJoin struct {
	Columns   []string
	To        *asset.Asset
	ToColumns []string
	// AsText is set where the two are written differently, so that they match as text without blanks, capitals and zeros in front.
	AsText bool
	// Why says in a few words what it rests on.
	Why       string
	CheckedAt time.Time
	Source    string
}

// Of gives what the columns of a table refer to, as found by Marmot, to someone who may view both tables. sees reports whether they may view an asset, by its MRN. A place in people's SQL is named only to who may view that too. What no longer fits the tables is left out and deleted. A guess is not told, nor is a join of which either table is no longer in the source it was counted in or that source is not checked now.
func (r JoinReader) Of(ctx context.Context, a *asset.Asset, sees func(ctx context.Context, mrn string) (bool, error)) ([]KnownJoin, error) {
	if a == nil || a.MRN == nil {
		return nil, nil
	}
	if ok, err := sees(ctx, *a.MRN); err != nil || !ok {
		return nil, err
	}
	rows, err := r.reader.store.joins(ctx, "asset_id", a.ID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	// Of two sources that hold the table the last to be counted is right, as in Reader.Of
	newest := slices.MaxFunc(rows, func(a, b joinRow) int { return a.at.Compare(b.at) })
	ts := r.tables()
	var out []KnownJoin
	for _, row := range rows {
		i := slices.IndexFunc(row.joins, func(j joinFact) bool { return j.Standing == joinfinder.Fact })
		if i < 0 || row.source != newest.source {
			continue
		}
		j := row.joins[i]
		other, err := ts.get(ctx, j.To)
		if err != nil {
			return nil, err
		}
		// Asked before anything else of the other table is, so that not even an error tells of it
		if other != nil && other.MRN != nil {
			if ok, err := sees(ctx, *other.MRN); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
		}
		holds, err := ts.holds(ctx, row, j)
		if err != nil {
			return nil, err
		}
		if !holds || r.reader.now().Sub(row.at) > toldAge {
			if err := r.reader.store.forgetJoin(context.WithoutCancel(ctx), row); err != nil {
				log.Warn().Err(err).Str("asset_id", a.ID).Msg("Could not delete a join that no longer fits its tables")
			}
			continue
		}
		to := other.Asset
		if to.MRN == nil {
			continue
		}
		if ok, err := r.reader.store.checked(ctx, row.source, a.ID, j.To); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		why := "the name fits and the values are there"
		if j.Witness != nil {
			if why, err = ts.said(ctx, *j.Witness, sees); err != nil {
				return nil, err
			}
			if why == "" {
				continue
			}
		}
		out = append(out, KnownJoin{Columns: row.columns, To: to, ToColumns: j.ToColumns, AsText: j.AsText, Why: why, CheckedAt: row.at, Source: row.source})
	}
	return out, nil
}

// said is what a witness adds, or empty when its place is gone and the join a guess again.
func (ts tables) said(ctx context.Context, w joinWitness, sees func(ctx context.Context, mrn string) (bool, error)) (string, error) {
	place, err := ts.get(ctx, w.Asset)
	if err != nil || place == nil {
		return "", err
	}
	if place.MRN != nil {
		ok, err := sees(ctx, *place.MRN)
		if err != nil {
			return "", err
		}
		if ok {
			return "also joined this way in " + w.Where, nil
		}
	}
	return "also joined this way in a query", nil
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
	ts := JoinReader{c.reader, c.catalog}.tables()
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
	kept := rows[:0:0]
	for _, r := range rows {
		if holds, err := ts.allHold(ctx, r); err != nil {
			return err
		} else if holds {
			kept = append(kept, r)
		} else if err := c.store.forgetJoin(ctx, r); err != nil {
			return err
		}
	}
	now := c.now()
	if now.Sub(last.settled) < minAge && !last.Broken {
		return nil
	}
	for _, t := range list {
		ids = append(ids, t.AssetID)
	}
	if err := ts.know(ctx, ids); err != nil {
		return err
	}

	j := &joinCounter{checker: c, run: run, tables: ts, list: map[string]dataquery.CheckTable{}, asked: map[string]asked{}, before: last.Tried, tried: map[string]joinTry{}, now: now, again: unusedAge}
	var found []*joinfinder.Table
	var named []sqlwitness.Table
	for _, t := range list {
		a := ts.read[t.AssetID]
		if a == nil || a.Name == nil || a.MRN == nil {
			continue
		}
		if t.Queries > 0 {
			j.again = minAge
		}
		j.list[t.AssetID] = t
		table := joinTable(a)
		found, named = append(found, table), append(named, namedTable(a, table))
	}
	// What was counted with a table that is not of the source any more
	kept = slices.DeleteFunc(kept, func(r joinRow) bool {
		_, from := j.list[r.assetID]
		return !from || slices.ContainsFunc(r.joins, func(f joinFact) bool { _, to := j.list[f.To]; return !to })
	})
	// First, so that nothing is counted for a result that could not be kept
	seen, err := c.seen(ctx, named)
	if err != nil {
		return err
	}
	if print := ts.print(found); print != last.Tables {
		last.Tables, last.Changed = print, now
	}
	j.changed = last.Changed
	verdicts := joinfinder.Find(ctx, found, j, joinfinder.Limits{Line: j})
	if j.off {
		return nil
	}
	kept = merged(kept, j.rows(verdicts, now), j.stays)
	settle(kept, found, ts.declared(found), seen)
	last.settled, last.Tried, last.Broken = now, j.tried, j.broken
	// What was marked or changed since the run began is not kept
	fresh := JoinReader{c.reader, c.catalog}.tables()
	ids = nil
	for _, r := range kept {
		ids = append(ids, r.assetID)
		for _, j := range r.joins {
			ids = append(ids, j.To)
		}
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := fresh.know(save, ids); err != nil {
		return err
	}
	var still []joinRow
	for _, r := range kept {
		if holds, err := fresh.allHold(save, r); err != nil {
			return err
		} else if holds {
			still = append(still, r)
		}
	}
	return errors.Join(j.err, c.store.saveJoins(save, run.source, list[0].AssetID, last, still))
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
		all = append(all, asset.SchemaColumn{Name: t.ID, Type: fmt.Sprint(t.Key, k.keys)})
		for _, c := range t.Columns {
			if k.about.ColumnMarked(c.Name) {
				c.Type += " marked"
			}
			all = append(all, asset.SchemaColumn{Name: c.Name, Type: c.Type})
		}
	}
	return fingerprint(all)
}

// declared are the keys the source declares, as far as they name one of the tables. They are told as such already, and here they say which tables refer to the same one.
func (ts tables) declared(list []*joinfinder.Table) []joinfinder.Verdict {
	var out []joinfinder.Verdict
	for _, from := range list {
		for _, k := range ts.read[from.ID].keys {
			name := "." + strings.ToLower(k.ReferencedTable)
			var to []*joinfinder.Table
			for _, t := range list {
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
			r.joins[i].Standing, r.joins[i].Witness = v.Standing, nil
			if v.Witness != nil {
				r.joins[i].Witness = &joinWitness{Where: v.Witness.Where, Asset: v.Witness.Asset, At: v.Witness.At}
			}
		}
	}
}

// merged puts new counts in the place of those kept. One that was not made says nothing, so what is kept of the same columns stays when it knows of every table the new one does. Of what was not counted now, that stays which stays says.
func merged(kept, counted []joinRow, stays func(joinRow) bool) []joinRow {
	before := map[string]joinRow{}
	for _, r := range kept {
		before[r.key()] = r
	}
	var out []joinRow
	for _, r := range counted {
		old, was := before[r.key()]
		delete(before, r.key())
		open := slices.ContainsFunc(r.joins, func(j joinFact) bool { return j.Counted == joinfinder.NotChecked })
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
	now, changed  time.Time
	again         time.Duration
	// late is how many counts in a row took too long.
	late int
	// stopped means that the source is to be asked nothing more, broken that this is for want of an answer and off that it was switched off. err is what went wrong in Marmot.
	stopped, broken, off bool
	err                  error
}

func keyOf(t *joinfinder.Table, columns []string) string {
	return joinRow{assetID: t.ID, columns: slices.Sorted(slices.Values(columns))}.key()
}

// Turn implements joinfinder.Line.
func (c *joinCounter) Turn(from *joinfinder.Table, columns []string) (time.Time, bool) {
	key := keyOf(from, columns)
	last, was := c.before[key]
	if c.tried[key] = last; !was {
		return time.Time{}, true
	}
	return last.At, last.due(c.now, c.changed, c.again)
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
		c.stopped, c.broken = true, true
		return err
	}
	if refused(fresh) {
		return joinfinder.ErrMayNot
	}
	return nil
}

// ask runs one statement, which gives a row of n numbers.
func (c *joinCounter) ask(ctx context.Context, statement string, n int, tables ...dataquery.CheckTable) ([]int64, string, error) {
	res, err := c.run.checks.RunCheck(ctx, c.run.source, statement, 1, &c.run.budget, tables...)
	switch {
	case err == nil:
		c.late = 0
	case ctx.Err() != nil, errors.Is(err, dataquery.ErrCheckUnplanned):
		c.stopped, c.broken = true, true
	case errors.Is(err, dataquery.ErrCheckOff):
		c.stopped, c.off = true, true
	case errors.Is(err, dataquery.ErrCheckTimeout):
		// One slow table says nothing of the next, but several in a row that the source has enough to do
		c.late++
		c.stopped = c.late == maxFailures
	case errors.Is(err, dataquery.ErrCheckRefused), errors.Is(err, dataquery.ErrCheckFailed), errors.Is(err, dataquery.ErrCheckBudget), errors.Is(err, dataquery.ErrCheckTooLarge):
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
		if from.declares(v.FromColumns) {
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

// joins reads what is kept of one table or of one source, as far as the source is checked now.
func (s store) joins(ctx context.Context, by, value string) ([]joinRow, error) {
	rows, err := s.db.Query(ctx, `SELECT asset_id, field_path, fact, source, measured_at FROM asset_facts WHERE `+by+` = $1 AND kind = '`+kindJoin+`' AND field_path <> '' AND source IN `+checkedSources("$2")+` ORDER BY asset_id, field_path, source`, value, dataquery.CheckedPlugins())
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

// checked reports whether every one of some tables is in a source that is checked now.
func (s store) checked(ctx context.Context, source string, ids ...string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `
		SELECT NOT EXISTS (SELECT FROM unnest($1::text[]) t(asset_id) WHERE NOT EXISTS (
			SELECT FROM asset_schedules link JOIN ingestion_schedules s ON s.id = link.schedule_id
			WHERE link.asset_id = t.asset_id AND s.name = $2 AND s.name IN `+checkedSources("$3")+`))`, ids, source, dataquery.CheckedPlugins()).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("asking whether the source of a join is checked: %w", err)
	}
	return ok, nil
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

// saveJoins puts rows in the place of all joins of a source.
func (s store) saveJoins(ctx context.Context, source, beside string, look joinLook, rows []joinRow) error {
	batch := &pgx.Batch{}
	batch.Queue(`DELETE FROM asset_facts WHERE source = $1 AND kind = '`+kindJoin+`'`, source)
	add := func(assetID, path string, fact any, at time.Time) error {
		raw, err := json.Marshal(fact)
		if err != nil {
			return err
		}
		// A table removed since is no longer there to say anything of
		batch.Queue(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) SELECT id, $2, '`+kindJoin+`', $3, $4, $5 FROM assets WHERE id = $1`, assetID, path, raw, source, at)
		return nil
	}
	err := add(beside, "", look, look.settled)
	for _, r := range rows {
		err = errors.Join(err, add(r.assetID, r.path(), r.joins, r.at))
	}
	if err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return tx.SendBatch(ctx, batch).Close() }); err != nil {
		return fmt.Errorf("keeping the joins of a source: %w", err)
	}
	return nil
}

func (s store) forgetJoin(ctx context.Context, r joinRow) error {
	return s.forget(ctx, r.assetID, []fact{{column: r.path(), kind: kindJoin, source: r.source, at: r.at}})
}
