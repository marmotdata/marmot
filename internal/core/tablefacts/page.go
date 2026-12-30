package tablefacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
)

// Known is what the page of a table says of it beside what was counted: what its source declares, which lines somebody turned off and why nothing was counted.
type Known struct {
	// Key is the columns of the primary key, and KeyEnforced whether the source keeps it from repeating and does not only write it down.
	Key         []string `json:"key,omitempty"`
	KeyEnforced bool     `json:"key_enforced,omitempty"`
	// References are the foreign keys the source declares and those a test showed.
	References []Reference `json:"references,omitempty"`
	// TurnedOff are the lines somebody said are not right, which nobody is told any more.
	TurnedOff []TurnedOff `json:"turned_off,omitempty"`
	Uncounted *Uncounted  `json:"uncounted,omitempty"`
	People    *People     `json:"people,omitempty"`
} // @name TableFacts

// People is what comes of Marmot taking the table to be about people by its name or its columns, or who said that it isn't.
type People struct {
	// Columns are those that aren't counted for no other reason, of the first that would be.
	Columns []string `json:"columns,omitempty"`
	// Signs are the columns that speak of people. Saying that the table isn't about any takes them, as what was seen.
	Signs []string `json:"signs,omitempty"`
	// RowsHeld is whether models and public pages are kept from some of its columns for this alone.
	RowsHeld bool `json:"rows_held,omitempty"`
	// Table is the partitioned table of which it was said, where this is a partition.
	Table string `json:"table,omitempty"`
	// NotBy said that the table isn't about people, on NotAt.
	NotBy string     `json:"not_by,omitempty"`
	NotAt *time.Time `json:"not_at,omitempty"`
} // @name TablePeople

// Reference is a foreign key a source declares or a test showed. ToColumns pair with Columns by position, and are none when the source does not name them.
type Reference struct {
	// ID names the line for turning it off, which one that a source declares has none of.
	ID        string   `json:"id,omitempty"`
	Columns   []string `json:"columns"`
	To        string   `json:"to"`
	ToColumns []string `json:"to_columns,omitempty"`
	// DeclaredIn is the source that declares it, where two list keys of the table.
	DeclaredIn string `json:"declared_in,omitempty"`
	// TestedBy is what tests it where no source declares it, such as dbt, and Tested the day the test last passed, which is absent when no result is known.
	TestedBy string `json:"tested_by,omitempty"`
	Tested   string `json:"tested,omitempty"`
} // @name TableReference

// TurnedOff is a line about some columns that somebody turned off. It does not say what the line was, since a join names a table that not everybody may view.
type TurnedOff struct {
	ID      string    `json:"id"`
	Columns []string  `json:"columns"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
} // @name TableFactTurnedOff

// Uncounted says why Marmot never counted what a table holds that it could count.
type Uncounted struct {
	Why string `json:"why" enums:"off,too_large,too_slow,sensitive,failed,waiting"`
	// Pipeline is the one that would have it counted.
	Pipeline   string `json:"pipeline"`
	PipelineID string `json:"pipeline_id"`
} // @name TableUncounted

// Why a table was never counted.
const (
	whyOff       = "off"
	whyTooLarge  = "too_large"
	whyTooSlow   = "too_slow"
	whySensitive = "sensitive"
	whyFailed    = "failed"
	whyWaiting   = "waiting"
)

// Reasons a look gives that the page has words of its own for.
const (
	whyLarge    = "too large"
	whyLeftOver = "too large for what was left of the day"
	whySlow     = "too slow"
	whyNotKept  = "could not be kept"
)

// ErrNoLine means that nothing with that ID is said of the table.
var ErrNoLine = errors.New("no such line")

// Reach reports whether Marmot could count an asset in a source, which it cannot in another database than the one the source answers from.
type Reach func(ctx context.Context, source, assetID string) (bool, error)

// WithReach has the reader tell a table that waits to be counted from one that never will be.
func (r *Reader) WithReach(reach Reach) *Reader {
	if r != nil {
		r.reach = reach
	}
	return r
}

// WithoutCounts has the reader tell nothing that was counted, only what tests showed and nobody turned off.
func (r *Reader) WithoutCounts() *Reader {
	if r != nil {
		r.countsOff = true
	}
	return r
}

// Page is what the page of a table says of it to someone who sees by sees. counted is whether Of had anything. A nil reader still gives what the source declares.
func (r *Reader) Page(ctx context.Context, a *asset.Asset, sees Sees, counted bool) (*Known, error) {
	told, untold := r.Told(ctx, a)
	t := Of(a.Providers, a.Schema, told[0].Metadata)
	k := &Known{Key: t.Key, KeyEnforced: t.Unique}
	columns := asset.Columns(a.Schema)
	for _, ref := range t.References {
		test, _ := foreignTest(columns, ref)
		k.References = append(k.References, Reference{ID: test.id, Columns: ref.Columns, To: ref.ReferencedTable, ToColumns: ref.ReferencedColumns, DeclaredIn: ref.DeclaredIn, TestedBy: ref.TestedBy, Tested: ref.Tested})
	}
	err := untold
	if r != nil {
		var off, why, who error
		k.TurnedOff, off = r.turnedOff(ctx, a, sees)
		if !counted && !r.countsOff {
			k.Uncounted, why = r.uncounted(ctx, a)
		}
		k.People, who = r.people(ctx, a, counted || k.Uncounted != nil && k.Uncounted.Why == whySensitive)
		err = errors.Join(untold, off, why, who)
	}
	if len(k.Key) == 0 && len(k.References) == 0 && len(k.TurnedOff) == 0 && k.Uncounted == nil && k.People == nil {
		return nil, err
	}
	return k, err
}

// lineID names a line for as long as it says the same, however often it is counted again.
func lineID(kind, path string, to ...string) string {
	h := sha256.Sum256([]byte(strings.Join(append([]string{kind, path}, to...), "\x00")))
	return hex.EncodeToString(h[:])[:24]
}

func countID(column string) string { return lineID(kindCounts, column) }

func (r joinRow) lineID(j joinFact) string {
	return lineID(kindJoin, r.path(), append([]string{j.To}, j.ToColumns...)...)
}

// refusal is a line somebody turned off. It holds while the columns have the types they had, in a row of its own since a count replaces the last.
type refusal struct {
	id, path string
	// Types are those of the columns, and of the ones they are joined to.
	Types [][2]string `json:"types"`
	// Join is set when the path is a list of columns, as that of a tested key is too.
	Join bool `json:"join,omitempty"`
	// Right is set when they said that a guess is right, which turns nothing off.
	Right bool `json:"right,omitempty"`
	// To is the other table of a join that was counted. Only who may view that too may change what is said of it.
	To string `json:"to,omitempty"`
	By string `json:"by"`
	at time.Time
}

func (f refusal) columns() []string {
	if !f.Join {
		return []string{f.path}
	}
	var names []string
	_ = json.Unmarshal([]byte(f.path), &names) //nolint:errcheck // written by joinRow.path
	return names
}

type refusals []refusal

// has reports whether a line about columns of these types is turned off.
func (list refusals) has(id string, types ...[2]string) bool {
	return slices.ContainsFunc(list, func(f refusal) bool { return !f.Right && f.id == id && slices.Equal(f.Types, types) })
}

// right is who said that a join between columns of these types is right, if somebody did.
func (list refusals) right(id string, types [][2]string) *Confirmed {
	i := slices.IndexFunc(list, func(f refusal) bool { return f.Right && f.id == rightID(id) && slices.Equal(f.Types, types) })
	if i < 0 {
		return nil
	}
	return &Confirmed{By: list[i].By, At: list[i].at}
}

func (s store) refused(ctx context.Context, assetID string) (refusals, error) {
	rows, err := s.db.Query(ctx, `SELECT source, field_path, fact, measured_at FROM asset_facts WHERE asset_id = $1 AND field_path <> '' AND kind = '`+kindRefused+`' ORDER BY measured_at, source`, assetID)
	if err != nil {
		return nil, fmt.Errorf("reading what was turned off of a table: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (refusal, error) {
		var f refusal
		var raw []byte
		if err := row.Scan(&f.id, &f.path, &raw, &f.at); err != nil {
			return f, err
		}
		return f, json.Unmarshal(raw, &f)
	})
}

func (s store) refuse(ctx context.Context, assetID string, f refusal) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `
		INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) VALUES ($1, $2, '`+kindRefused+`', $3, $4, $5)
		ON CONFLICT (asset_id, schema_name, field_path, kind, source) DO UPDATE SET fact = EXCLUDED.fact, measured_at = EXCLUDED.measured_at`, assetID, f.path, raw, f.id, f.at)
	if err != nil {
		return fmt.Errorf("turning off a line of a table: %w", err)
	}
	return nil
}

// line is one that Marmot counted or a test showed and tells whoever sees by sees, or ErrNoLine.
func (r *Reader) line(ctx context.Context, a *asset.Asset, sees Sees, id string) (refusal, error) {
	measured, err := r.Of(ctx, a)
	if err != nil {
		return refusal{}, err
	}
	if i := slices.IndexFunc(measured, func(m Measured) bool { return m.ID == id }); i >= 0 {
		return refusal{id: id, path: measured[i].Column, Types: [][2]string{{measured[i].columnType}}}, nil
	}
	if id == readsID {
		if reads, err := r.Reads(ctx, a); err != nil || reads.To.IsZero() {
			return refusal{}, errors.Join(err, ErrNoLine)
		}
		return refusal{id: id, path: readsPath}, nil
	}
	for _, m := range measured {
		if slices.ContainsFunc(m.Repeats, func(p Repeat) bool { return p.ID == id }) {
			return refusal{id: id, path: m.Column, Types: [][2]string{{m.columnType}}}, nil
		}
	}
	told, err := r.Told(ctx, a)
	if err != nil {
		return refusal{}, err
	}
	if tests := foreignTests(told[0]); slices.ContainsFunc(tests, func(f refusal) bool { return f.id == id }) {
		return tests[slices.IndexFunc(tests, func(f refusal) bool { return f.id == id })], nil
	}
	tested, err := r.Tested(ctx, a)
	if err != nil {
		return refusal{}, err
	}
	if i := slices.IndexFunc(tested, func(k Tested) bool { return k.ID == id }); i >= 0 {
		return refusal{id: id, path: joinRow{columns: tested[i].byName()}.path(), Types: tested[i].types, Join: true}, nil
	}
	joins, err := r.Joins(ctx, a, sees)
	if err != nil {
		return refusal{}, err
	}
	if i := slices.IndexFunc(joins, func(j KnownJoin) bool { return j.ID == id }); i >= 0 {
		return refusal{id: id, path: joinRow{columns: joins[i].Columns}.path(), Types: joins[i].types, Join: true, To: joins[i].To.ID}, nil
	}
	return refusal{}, ErrNoLine
}

// TurnOff has a line that Marmot counted or a test showed told to nobody any more, as long as its columns keep their types. sees is what the person may view, who can turn off no line they are not shown.
func (r *Reader) TurnOff(ctx context.Context, a *asset.Asset, sees Sees, id, by string) error {
	if r == nil {
		return ErrNoLine
	}
	f, err := r.line(ctx, a, sees, id)
	if err == nil {
		f.By, f.at = by, r.now()
		if err := r.store.unsay(ctx, a.ID, rightID(id)); err != nil {
			return err
		}
		return r.store.refuse(ctx, a.ID, f)
	}
	if !errors.Is(err, ErrNoLine) {
		return err
	}
	// Somebody else was quicker, whose name stays
	off, err := r.turnedOff(ctx, a, sees)
	if err == nil && !slices.ContainsFunc(off, func(t TurnedOff) bool { return t.ID == id }) {
		return ErrNoLine
	}
	return err
}

// TurnOn takes back that a line was turned off. Of a join only who may view both tables can. What somebody said was right before, or at the same moment, does not come back with it.
func (r *Reader) TurnOn(ctx context.Context, a *asset.Asset, sees Sees, id string) error {
	if r == nil {
		return ErrNoLine
	}
	list, err := r.store.refused(ctx, a.ID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(f refusal) bool { return f.id == id })
	if i < 0 {
		// Somebody else was quicker when it is told by now
		_, err = r.line(ctx, a, sees, id)
		return err
	}
	seen, err := r.sighted(ctx, sees, list[i:i+1])
	if err != nil {
		return err
	}
	if list[i].Right || len(seen) == 0 {
		return ErrNoLine
	}
	if _, err := r.store.db.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND field_path <> '' AND kind = '`+kindRefused+`' AND source IN ($2, $3)`, a.ID, id, rightID(id)); err != nil {
		return fmt.Errorf("turning a line of a table on again: %w", err)
	}
	return nil
}

// sighted leaves out what was said of a join to a table that somebody may not view, or that is gone, as nobody can say then whether they might.
func (r *Reader) sighted(ctx context.Context, sees Sees, list refusals) (refusals, error) {
	var ids, mrns []string
	for _, f := range list {
		if f.To != "" {
			ids = append(ids, f.To)
		}
	}
	if len(ids) == 0 {
		return list, nil
	}
	ts := JoinReader{r}.tables()
	if err := ts.load(ctx, ids); err != nil {
		return nil, err
	}
	for _, t := range ts.read {
		if t != nil && t.MRN != nil {
			mrns = append(mrns, *t.MRN)
		}
	}
	seen, err := sees(ctx, mrns)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(list), func(f refusal) bool {
		to := ts.read[f.To]
		return f.To != "" && (to == nil || to.MRN == nil || !seen[*to.MRN])
	}), nil
}

// turnedOff are the lines that are turned off of columns that are as they were. Of a join only who may view both tables is told, since even an Undo that fails would tell of the other.
func (r *Reader) turnedOff(ctx context.Context, a *asset.Asset, sees Sees) ([]TurnedOff, error) {
	list, err := r.store.refused(ctx, a.ID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	if list, err = r.sighted(ctx, sees, list); err != nil {
		return nil, err
	}
	types := map[string]string{}
	for _, c := range asset.Columns(a.Schema) {
		types[c.Name] = c.Type
	}
	var out []TurnedOff
	keys, foreign := testedOf(a.Schema, a.Metadata), foreignTests(a)
	for _, f := range list {
		if f.Right {
			continue
		}
		// Nobody is told what was counted, so what was turned off of it is no news either
		if r.countsOff && !slices.ContainsFunc(keys, func(k Tested) bool { return k.ID == f.id }) && !slices.ContainsFunc(foreign, func(o refusal) bool { return o.id == f.id }) {
			continue
		}
		columns := f.columns()
		same := len(columns) == len(f.Types)
		for i := 0; same && i < len(columns); i++ {
			kind, there := types[columns[i]]
			// Of a table without columns nobody knows more than that the line was about these
			same = (there || len(types) == 0) && kind == f.Types[i][0]
		}
		if same {
			out = append(out, TurnedOff{ID: f.id, Columns: columns, By: f.By, At: f.at})
		}
	}
	return out, nil
}

// people says what comes of a table being taken to be about people. Which columns that leaves out is worked out only where some would be counted.
func (r *Reader) people(ctx context.Context, a *asset.Asset, counts bool) (*People, error) {
	about, err := r.describe(ctx, a)
	if err != nil {
		return nil, err
	}
	if about.IsNotPeople() {
		if about.not.OfTable {
			return &People{Table: about.not.Name, NotBy: about.not.By, NotAt: &about.not.At}, nil
		}
		return &People{NotBy: about.not.By, NotAt: &about.not.At}, nil
	}
	if people, closed := aboutPeople(about); !counts || !people && !closed && !about.HeldByName() {
		return nil, nil
	}
	columns := asset.Columns(a.Schema)
	may := mayRead(a, about, columns)
	lifted := *about
	is := *about.Asset
	is.Heed(assetdetail.NotPeople{Name: is.Name, Signs: is.SignsOfPeople()})
	lifted.Asset = &is
	could := mayRead(a, &lifted, columns)
	var out []string
	for _, c := range columns[:min(len(columns), maxCounted)] {
		if !may(c) && could(c) {
			out = append(out, c.Name)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return &People{Columns: out, Signs: about.SignsOfPeople(), RowsHeld: about.RowsHeld()}, nil
}

// NotPeople is what to keep when by says that a table isn't about people, and whether Marmot takes it to be at all.
func (r *Reader) NotPeople(ctx context.Context, a *asset.Asset, by string) (assetdetail.NotPeople, bool, error) {
	if r == nil {
		return assetdetail.NotPeople{}, false, nil
	}
	about, err := r.describe(ctx, a)
	if err != nil {
		return assetdetail.NotPeople{}, false, err
	}
	people, closed := aboutPeople(about)
	return assetdetail.NotPeople{Name: about.Name, Signs: about.SignsOfPeople(), By: by, At: r.now()}, people || closed || about.HeldByName(), nil
}

// uncounted says why a table was never counted, or nothing when it was or is none that could be.
func (r *Reader) uncounted(ctx context.Context, a *asset.Asset) (*Uncounted, error) {
	if a.Type != "Table" {
		return nil, nil
	}
	type place struct {
		id, name string
		on       bool
		look     []byte
	}
	rows, err := r.store.db.Query(ctx, `
		SELECT s.id::text, s.name, `+runs.ChecksTablesSQL+`, f.fact
		FROM asset_schedules link JOIN ingestion_schedules s ON s.id = link.schedule_id
		LEFT JOIN asset_facts f ON f.asset_id = link.asset_id AND f.schema_name = '' AND f.field_path = '' AND f.kind = '`+kindLook+`' AND f.source = s.name
		WHERE link.asset_id = $1 AND s.plugin_id = ANY($2) AND s.served_by_id IS NULL
		ORDER BY 3 DESC, 2`, a.ID, dataquery.CheckedPlugins())
	if err != nil {
		return nil, fmt.Errorf("asking whether a table was counted: %w", err)
	}
	places, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p place, err error) {
		return p, row.Scan(&p.id, &p.name, &p.on, &p.look)
	})
	if err != nil || len(places) == 0 {
		return nil, err
	}
	at := places[0]
	var last counted
	for _, p := range places {
		if p.on && p.look != nil {
			at, last = p, counted{}
			if err := json.Unmarshal(p.look, &last); err != nil {
				return nil, err
			}
		}
	}
	looked := at.on && at.look != nil && last.Why == ""
	if r.reach != nil && at.on {
		if in, err := r.reach(ctx, at.name, a.ID); err != nil || !in {
			return nil, err
		}
	}
	about, err := r.describe(ctx, a)
	if err != nil {
		return nil, err
	}
	// A column that can be empty or holds kinds is one to count
	columns := asset.Columns(a.Schema)
	worth := slices.DeleteFunc(slices.Clone(columns), func(c asset.SchemaColumn) bool {
		_, kind := categoryRank(c)
		return c.Nullable != nil && !*c.Nullable && (!kind || len(c.Values) > 0)
	})
	if len(worth) == 0 {
		return nil, nil
	}
	// One that may be counted is enough to know, and as many are asked about as would be counted
	open := slices.ContainsFunc(worth[:min(len(worth), maxCounted)], mayRead(a, about, columns))
	why := whyWaiting
	rowCount, sized := assetdetail.RowCount(a.Metadata)
	switch {
	case !open:
		if engine, _ := a.Metadata["engine"].(string); severalVersions.MatchString(engine) {
			return nil, nil
		}
		why = whySensitive
	case looked && !(sized && rowCount > maxTableRows):
		// It was counted, and what was found says all there is to say
		return nil, nil
	case !at.on:
		why = whyOff
	case sized && rowCount > maxTableRows, last.Why == whyLarge:
		why = whyTooLarge
	case last.Why == whySlow:
		why = whyTooSlow
	case last.Why == whyLeftOver, last.Why == whyNotKept:
		// The next run goes on with it
	case last.Why != "":
		why = whyFailed
	}
	return &Uncounted{Why: why, Pipeline: at.name, PipelineID: at.id}, nil
}
