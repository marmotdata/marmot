package tablefacts

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const (
	// toldAge is how long a measurement is told: an older one is held back, since a warning beside it does little for a small model. It leaves a table that is due time for its turn.
	toldAge = 60 * 24 * time.Hour
	// maxAge is how long what could not be measured is left alone.
	maxAge = 30 * 24 * time.Hour
)

// Kinds of a stored fact.
const (
	kindCounts = "counts"
	kindValues = "values"
	// kindRepeats is which values of a column add up to the same, see Repeat.
	kindRepeats = "repeats"
	// kindJoin is what a table's columns may refer to, see joinRow. Everything here but the functions for joins leaves it out.
	kindJoin = "join"
	// kindLook is about the table, with an empty column: when it was last looked at.
	kindLook = "look"
	// kindRefused is a line somebody turned off, see refusal. Its source is the line and no pipeline, so that nothing a run writes or deletes touches it.
	kindRefused = "refused"
)

// fact is one measurement as it is stored.
type fact struct {
	column, kind, columnType string
	counted                  counted
	source, statement        string
	queryID                  *string
	at                       time.Time
}

// counted is the fact itself. Why is set in place of the rest when nothing was measured.
type counted struct {
	Rows        int64   `json:"rows,omitempty"`
	Empty       int64   `json:"empty,omitempty"`
	Values      []Value `json:"values,omitempty"`
	OtherValues int     `json:"other_values,omitempty"`
	// First and Last are the span of a column, see Measured.
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
	// Repeats has kindRepeats, and Types what the columns it is about were when it was counted.
	Repeats []Repeat          `json:"repeats,omitempty"`
	Types   map[string]string `json:"types,omitempty"`
	Why     string            `json:"why,omitempty"`
	// Settled is set when trying again before the table changes would only fail again, and Schema is the table's columns when it was looked at.
	Settled bool   `json:"settled,omitempty"`
	Schema  string `json:"schema,omitempty"`
	// Unfinished is set when the run ended before every category was listed.
	Unfinished bool `json:"unfinished,omitempty"`
	// Skip are the columns whose values are not asked for again before the table changes, since they are no category or could not be listed.
	Skip []string `json:"skip,omitempty"`
	// SkipSince is when the first of them was left out. After maxAge all are asked for again.
	SkipSince *time.Time `json:"skip_since,omitempty"`
}

// store keeps what was measured. A new measurement of a table replaces all of the last from the same source.
type store struct{ db *pgxpool.Pool }

// checkedSources are the sources whose tables Marmot checks now, among the plugins of the parameter given. What is kept of any other is told nobody, whatever became of deleting it.
func checkedSources(plugins string) string {
	return "(SELECT name FROM ingestion_schedules WHERE plugin_id = ANY(" + plugins + ") AND " + runs.ChecksTablesSQL + ")"
}

func (s store) of(ctx context.Context, assetID string) ([]fact, error) {
	rows, err := s.db.Query(ctx, `
		SELECT field_path, kind, column_type, fact, source, statement, query_id::text, measured_at
		FROM asset_facts WHERE asset_id = $1 AND kind NOT IN ('`+kindJoin+`', '`+kindRefused+`') AND source IN `+checkedSources("$2")+` ORDER BY field_path, kind, measured_at DESC`, assetID, dataquery.CheckedPlugins())
	if err != nil {
		return nil, fmt.Errorf("reading what was measured of a table: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (fact, error) {
		var f fact
		var raw []byte
		if err := row.Scan(&f.column, &f.kind, &f.columnType, &raw, &f.source, &f.statement, &f.queryID, &f.at); err != nil {
			return f, err
		}
		return f, json.Unmarshal(raw, &f.counted)
	})
}

// spans are the facts of some tables that have the span of a column, by table.
func (s store) spans(ctx context.Context, assetIDs []string) (map[string][]fact, error) {
	rows, err := s.db.Query(ctx, `
		SELECT asset_id, field_path, kind, column_type, fact, source, statement, measured_at
		FROM asset_facts WHERE asset_id = ANY($1) AND kind = '`+kindCounts+`' AND field_path <> '' AND fact ? 'last' AND source IN `+checkedSources("$2")+` ORDER BY asset_id, field_path, measured_at DESC`, assetIDs, dataquery.CheckedPlugins())
	if err != nil {
		return nil, fmt.Errorf("reading the spans of tables: %w", err)
	}
	defer rows.Close()
	out := map[string][]fact{}
	for rows.Next() {
		var id string
		var f fact
		var raw []byte
		if err := rows.Scan(&id, &f.column, &f.kind, &f.columnType, &raw, &f.source, &f.statement, &f.at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &f.counted); err != nil {
			return nil, err
		}
		out[id] = append(out[id], f)
	}
	return out, rows.Err()
}

// looks are when each of some tables was last looked at in a source, for those that were.
func (s store) looks(ctx context.Context, source string, assetIDs []string) (map[string]fact, error) {
	rows, err := s.db.Query(ctx, `SELECT asset_id, fact, measured_at FROM asset_facts WHERE asset_id = ANY($1) AND kind = '`+kindLook+`' AND source = $2`, assetIDs, source)
	if err != nil {
		return nil, fmt.Errorf("reading when tables were looked at: %w", err)
	}
	defer rows.Close()
	out := map[string]fact{}
	for rows.Next() {
		var id string
		var raw []byte
		var f fact
		if err := rows.Scan(&id, &raw, &f.at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &f.counted); err != nil {
			return nil, err
		}
		out[id] = f
	}
	return out, rows.Err()
}

// save writes facts of a table as a source has it. all takes away every other of that source but its joins.
func (s store) save(ctx context.Context, source, assetID string, all bool, facts ...fact) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if all {
			if _, err := tx.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND source = $2 AND kind NOT IN ('`+kindJoin+`', '`+kindRefused+`')`, assetID, source); err != nil {
				return err
			}
		}
		for _, f := range facts {
			raw, err := json.Marshal(f.counted)
			if err != nil {
				return err
			}
			// A table removed since is no longer there to say anything of
			if _, err := tx.Exec(ctx, `
				INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source, statement, query_id, measured_at)
				SELECT id, $2, $3, $4, $5, $6, $7, $8, $9 FROM assets WHERE id = $1
				ON CONFLICT (asset_id, schema_name, field_path, kind, source) DO UPDATE
				SET fact = EXCLUDED.fact, column_type = EXCLUDED.column_type, statement = EXCLUDED.statement, query_id = EXCLUDED.query_id, measured_at = EXCLUDED.measured_at`,
				assetID, f.column, f.kind, raw, f.columnType, source, f.statement, f.queryID, f.at); err != nil {
				return err
			}
		}
		return nil
	})
}

// expire deletes what is too old to be told, whichever table it is of.
func (s store) expire(ctx context.Context, before time.Time) error {
	_, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE field_path <> '' AND kind <> '`+kindRefused+`' AND measured_at < $1`, before)
	if err != nil {
		return fmt.Errorf("deleting old measurements: %w", err)
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM asset_use WHERE read_at < $1`, before); err != nil {
		return fmt.Errorf("deleting how much tables were used: %w", err)
	}
	return nil
}

// forgetSource deletes all that one source was measured to hold.
func (s store) forgetSource(ctx context.Context, source string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE source = $1 AND kind <> '`+kindRefused+`'`, source); err != nil {
		return fmt.Errorf("deleting what was measured of a source: %w", err)
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM asset_use u USING ingestion_schedules s WHERE s.id = u.schedule_id AND s.name = $1`, source); err != nil {
		return fmt.Errorf("deleting how much the tables of a source are used: %w", err)
	}
	return nil
}

// measured lists the tables that something is kept of from a source.
func (s store) measured(ctx context.Context, source string) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT asset_id FROM asset_facts WHERE source = $1 AND field_path <> '' AND kind <> '`+kindJoin+`'`, source)
	if err != nil {
		return nil, fmt.Errorf("listing measured tables: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s store) forget(ctx context.Context, assetID string, gone []fact) error {
	for _, f := range gone {
		if _, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND field_path = $2 AND kind = $3 AND source = $4 AND measured_at = $5`, assetID, f.column, f.kind, f.source, f.at); err != nil {
			return fmt.Errorf("deleting what was measured of a column: %w", err)
		}
	}
	return nil
}

// Assets reads several assets at once, and their glossary terms by asset.
type Assets interface {
	GetByIDs(ctx context.Context, ids []string) ([]*asset.Asset, error)
	GetTermsOf(ctx context.Context, assetIDs []string) (map[string][]asset.AssetTerm, error)
}

// Marks reads what is marked on the columns of assets, by asset.
type Marks interface {
	ListFieldAnnotationsOf(ctx context.Context, assetIDs []string) (map[string][]assetdetail.FieldAnnotation, error)
}

// Reader gives what was measured of a table as long as it can be told: everyone who may view the table may see it, so what no longer fits the table is left out and deleted.
type Reader struct {
	store  store
	assets Assets
	marks  Marks
	judge  sensitivity.Classifier
	reach  Reach
	// countsOff is set where data queries are off, when nothing that was found by one is told.
	countsOff bool
	// guesses is set by ForPerson.
	guesses bool
	now     func() time.Time
}

func NewReader(db *pgxpool.Pool, assets Assets, marks Marks, judge sensitivity.Classifier) *Reader {
	return &Reader{store: store{db}, assets: assets, marks: marks, judge: judge, now: time.Now}
}

// Of gives one measurement for each column that has any. A column that is gone, has another type, is marked or named as sensitive by now or was measured too long ago has none.
func (r *Reader) Of(ctx context.Context, a *asset.Asset) ([]Measured, error) {
	if r == nil || r.countsOff || a == nil || a.MRN == nil {
		return nil, nil
	}
	facts, err := r.store.of(ctx, a.ID)
	if err != nil || len(facts) == 0 {
		return nil, err
	}
	off, err := r.store.refused(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	about, err := r.describe(ctx, a)
	if err != nil {
		return nil, err
	}
	out, gone := r.tell(ctx, a, about, facts, off)
	if len(gone) > 0 {
		if err := r.store.forget(context.WithoutCancel(ctx), a.ID, gone); err != nil {
			log.Warn().Err(err).Str("asset_id", a.ID).Msg("Could not delete what was measured of columns that changed")
		}
	}
	return out, nil
}

// tell is what may be told of the facts kept of a table, and those that no longer hold.
func (r *Reader) tell(ctx context.Context, a *asset.Asset, about *table, facts []fact, off refusals) (out []Measured, gone []fact) {
	columns, all := map[string]asset.SchemaColumn{}, asset.Columns(a.Schema)
	may := mayRead(a, about, all)
	for _, c := range all {
		if slices.ContainsFunc(facts, func(f fact) bool { return f.column == c.Name }) && may(c) {
			columns[c.Name] = c
		}
	}
	floor := floorOf(about)
	// Of two sources that hold the table, or of one before and after a new name, the last to be measured is right about all of it
	newest := fact{}
	for _, f := range facts {
		if f.counted.Why == "" && f.at.After(newest.at) {
			newest = f
		}
	}
	repeating := map[string]Measured{}
	var units map[string]bool
	addsUp := func(column string) bool {
		if i := slices.IndexFunc(all, func(c asset.SchemaColumn) bool { return c.Name == column }); i >= 0 && about.addsUp(all[i]) {
			return true
		}
		if units == nil {
			units = about.byUnit(all, func(column string) []Value {
				for _, f := range facts {
					if _, ok := columns[column]; ok && f.column == column && f.kind == kindValues && f.source == newest.source && f.counted.OtherValues == 0 {
						return f.counted.Values
					}
				}
				return nil
			})
		}
		return units[column]
	}
	for _, f := range facts {
		if f.column == "" {
			continue
		}
		c, ok := columns[f.column]
		if f.kind == kindRepeats {
			found, holds := repeatsOf(f, about, all, may, floor)
			if !ok || !holds || c.Type != f.columnType || r.now().Sub(f.at) > toldAge {
				gone = append(gone, f)
				continue
			}
			if f.source != newest.source {
				continue
			}
			found = slices.DeleteFunc(found, func(p Repeat) bool {
				return off.has(p.ID, [2]string{c.Type}) || r.judge.Classify(ctx, p.origin(f.column, *a.MRN)).Class != sensitivity.Clean
			})
			for i, p := range found {
				if !slices.ContainsFunc(p.Same, func(s Agreement) bool { return addsUp(s.Column) }) {
					found[i].Confirmed = off.confirmed(p, f.column, all)
					found[i].Guess = found[i].Confirmed == nil
				}
			}
			if !r.guesses {
				found = slices.DeleteFunc(found, func(p Repeat) bool { return p.Guess })
			}
			if len(found) > 0 {
				repeating[f.column] = Measured{ID: countID(f.column), columnType: c.Type, Column: f.column, Repeats: found, CheckedAt: f.at, Source: f.source, Statement: f.statement}
			}
			continue
		}
		filled := c.Nullable != nil && !*c.Nullable && f.counted.Empty > 0
		// A table may be taken for one about customers only since it was measured
		few := floor == minSharedPeople && (f.counted.Rows < floor || slices.ContainsFunc(f.counted.Values, func(v Value) bool { return v.Rows < floor }) || len(commonValues(c, f.counted.Values)) < len(f.counted.Values))
		// What a column may hold is declared by now, and goes before what was found in it
		listed := f.kind == kindValues && len(c.Values) > 0
		if !ok || listed || c.Type != f.columnType || filled || few || r.now().Sub(f.at) > toldAge {
			gone = append(gone, f)
			continue
		}
		id := countID(f.column)
		if off.has(id, [2]string{c.Type}) {
			continue
		}
		if f.source != newest.source || f.counted.Why != "" || f.counted.Rows <= 0 && f.counted.Last == "" {
			continue
		}
		m := Measured{ID: id, columnType: c.Type, Column: f.column, Rows: f.counted.Rows, Empty: f.counted.Empty, Values: f.counted.Values, OtherValues: f.counted.OtherValues, First: f.counted.First, Last: f.counted.Last, CheckedAt: f.at, Source: f.source, Statement: f.statement}
		if len(m.Values) > 0 && r.judge.Classify(ctx, m.origin(*a.MRN)).Class != sensitivity.Clean {
			m.Values, m.OtherValues = nil, 0
		}
		if m.Last != "" && r.judge.Classify(ctx, m.origin(*a.MRN)).Class != sensitivity.Clean {
			m.First, m.Last = "", ""
		}
		if told := tellable(about, m.Column, m.Values); len(told) < len(m.Values) {
			m.Values, m.OtherValues = told, m.OtherValues+len(m.Values)-len(told)
		}
		// The values' own statement counts the empty rows as well, so it goes before the counts of all columns
		if i := slices.IndexFunc(out, func(o Measured) bool { return o.Column == m.Column }); i < 0 {
			out = append(out, m)
		} else if len(out[i].Values) == 0 && len(m.Values) > 0 {
			m.First, m.Last = cmp.Or(m.First, out[i].First), cmp.Or(m.Last, out[i].Last)
			out[i] = m
		} else {
			out[i].First, out[i].Last = cmp.Or(out[i].First, m.First), cmp.Or(out[i].Last, m.Last)
		}
	}
	for _, column := range slices.Sorted(maps.Keys(repeating)) {
		if i := slices.IndexFunc(out, func(o Measured) bool { return o.Column == column }); i >= 0 {
			out[i].Repeats = repeating[column].Repeats
		} else {
			out = append(out, repeating[column])
		}
	}
	return out, gone
}

// table is what the catalogue says of a table that bears on how sensitive it is.
type table struct {
	*sensitivity.Asset
	// parts are the names of its partitions.
	parts []string
	// not is who said that it isn't about people, when that holds.
	not assetdetail.NotPeople
}

// describe reads that of a table. What is said of a partition counts for the table it is of, whose rows it holds, and is taken once, since a table may have thousands that all say the same.
func (r *Reader) describe(ctx context.Context, a *asset.Asset) (*table, error) {
	about, err := r.describeAll(ctx, []*asset.Asset{a})
	return about[a.ID], err
}

// describeAll is describe for several tables, by asset, with as many reads as for one.
func (r *Reader) describeAll(ctx context.Context, list []*asset.Asset) (map[string]*table, error) {
	var ids, partitioned, marked []string
	for _, a := range list {
		ids = append(ids, a.ID)
		if a.Metadata["partition_key"] != nil {
			partitioned = append(partitioned, a.ID)
		}
	}
	terms, marks, err := r.said(ctx, ids)
	if err != nil {
		return nil, err
	}
	not, err := sensitivity.SaidNotPeople(ctx, r.marks, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]*table{}
	for _, a := range list {
		t := &table{Asset: sensitivity.Describe(a, terms[a.ID], marks[a.ID])}
		if t.Heed(not[a.ID]) {
			t.not = not[a.ID]
		}
		out[a.ID] = t
	}
	if len(partitioned) == 0 {
		return out, nil
	}
	parts, err := dataquery.PartitionsOf(ctx, r.store.db, partitioned, true)
	if err != nil {
		return nil, err
	}
	for _, list := range parts {
		for _, p := range list {
			if p.Marked {
				marked = append(marked, p.Asset.ID)
			}
		}
	}
	if terms, marks, err = r.said(ctx, marked); err != nil {
		return nil, err
	}
	for id, list := range parts {
		out[id].add(list, terms, marks)
	}
	return out, nil
}

// said reads the glossary terms of some assets and what is marked on their columns.
func (r *Reader) said(ctx context.Context, ids []string) (map[string][]asset.AssetTerm, map[string][]assetdetail.FieldAnnotation, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	terms, err := r.assets.GetTermsOf(ctx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the glossary terms of tables: %w", err)
	}
	marks, err := r.marks.ListFieldAnnotationsOf(ctx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("reading what is marked on the columns of tables: %w", err)
	}
	return terms, marks, nil
}

// add takes over what is said of the partitions of a table.
func (about *table) add(parts []dataquery.Partition, terms map[string][]asset.AssetTerm, marks map[string][]assetdetail.FieldAnnotation) {
	about.Tags = slices.Clone(about.Tags)
	seen := map[string]bool{}
	// first reports whether something is said for the first time
	first := func(said ...string) bool {
		key := strings.Join(said, "\x00")
		was := seen[key]
		seen[key] = true
		return !was
	}
	news := func(list []string, kind string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(s string) bool { return !first(kind, s) })
	}
	saysMore := func(c sensitivity.Column) bool {
		return first(append([]string{"column", c.Name, c.Description}, c.Labels...)...)
	}
	for _, c := range about.Columns {
		first("column", c.Name, "")
		saysMore(c)
	}
	for _, p := range parts {
		part := sensitivity.Describe(&p.Asset, terms[p.Asset.ID], marks[p.Asset.ID])
		about.parts = append(about.parts, part.Name)
		if first("description", part.Description) {
			about.AddPartition(part)
		}
		about.Tags, about.Terms = append(about.Tags, news(part.Tags, "tag")...), append(about.Terms, news(part.Terms, "term")...)
		for _, col := range slices.Concat(part.Marked, part.Columns) {
			if saysMore(col) {
				about.Marked = append(about.Marked, col)
			}
		}
	}
}
