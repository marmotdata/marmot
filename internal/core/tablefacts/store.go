package tablefacts

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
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
	// kindJoin is what a table's columns may refer to, see joinRow. Everything here but the functions for joins leaves it out.
	kindJoin = "join"
	// kindLook is about the table, with an empty column: when it was last looked at.
	kindLook = "look"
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
	Why         string  `json:"why,omitempty"`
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
		FROM asset_facts WHERE asset_id = $1 AND kind <> '`+kindJoin+`' AND source IN `+checkedSources("$2")+` ORDER BY field_path, kind, measured_at DESC`, assetID, dataquery.CheckedPlugins())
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
			if _, err := tx.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND source = $2 AND kind <> '`+kindJoin+`'`, assetID, source); err != nil {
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
	_, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE field_path <> '' AND measured_at < $1`, before)
	if err != nil {
		return fmt.Errorf("deleting old measurements: %w", err)
	}
	return nil
}

// forgetSource deletes all that one source was measured to hold.
func (s store) forgetSource(ctx context.Context, source string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE source = $1`, source); err != nil {
		return fmt.Errorf("deleting what was measured of a source: %w", err)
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

// Terms reads the glossary terms of an asset.
type Terms interface {
	GetTerms(ctx context.Context, assetID string) ([]asset.AssetTerm, error)
}

// Reader gives what was measured of a table as long as it can be told: everyone who may view the table may see it, so what no longer fits the table is left out and deleted.
type Reader struct {
	store store
	terms Terms
	marks sensitivity.FieldMarks
	judge sensitivity.Classifier
	now   func() time.Time
}

func NewReader(db *pgxpool.Pool, terms Terms, marks sensitivity.FieldMarks, judge sensitivity.Classifier) *Reader {
	return &Reader{store: store{db}, terms: terms, marks: marks, judge: judge, now: time.Now}
}

// Of gives one measurement for each column that has any. A column that is gone, has another type, is marked or named as sensitive by now or was measured too long ago has none.
func (r *Reader) Of(ctx context.Context, a *asset.Asset) ([]Measured, error) {
	if r == nil || a == nil || a.MRN == nil {
		return nil, nil
	}
	facts, err := r.store.of(ctx, a.ID)
	if err != nil || len(facts) == 0 {
		return nil, err
	}
	about, err := r.describe(ctx, a)
	if err != nil {
		return nil, err
	}
	columns := map[string]asset.SchemaColumn{}
	for _, c := range measurable(a, about) {
		columns[c.Name] = c
	}
	floor := floorOf(about)
	// Of two sources that hold the table, or of one before and after a new name, the last to be measured is right about all of it
	newest := fact{}
	for _, f := range facts {
		if f.counted.Why == "" && f.at.After(newest.at) {
			newest = f
		}
	}
	var out []Measured
	var gone []fact
	for _, f := range facts {
		if f.column == "" {
			continue
		}
		c, ok := columns[f.column]
		filled := c.Nullable != nil && !*c.Nullable && f.counted.Empty > 0
		// A table may be taken for one about customers only since it was measured
		few := floor == minSharedPeople && (f.counted.Rows < floor || slices.ContainsFunc(f.counted.Values, func(v Value) bool { return v.Rows < floor }) || len(commonValues(c, f.counted.Values)) < len(f.counted.Values))
		// What a column may hold is declared by now, and goes before what was found in it
		listed := f.kind == kindValues && len(c.Values) > 0
		if !ok || listed || c.Type != f.columnType || filled || few || r.now().Sub(f.at) > toldAge {
			gone = append(gone, f)
			continue
		}
		if f.source != newest.source || f.counted.Why != "" || f.counted.Rows <= 0 {
			continue
		}
		m := Measured{Column: f.column, Rows: f.counted.Rows, Empty: f.counted.Empty, Values: f.counted.Values, OtherValues: f.counted.OtherValues, CheckedAt: f.at, Source: f.source, Statement: f.statement}
		if len(m.Values) > 0 && r.judge.Classify(ctx, m.origin(*a.MRN)).Class != sensitivity.Clean {
			m.Values, m.OtherValues = nil, 0
		}
		if told := tellable(about, m.Column, m.Values); len(told) < len(m.Values) {
			m.Values, m.OtherValues = told, m.OtherValues+len(m.Values)-len(told)
		}
		// The values' own statement counts the empty rows as well, so it goes before the counts of all columns
		if i := slices.IndexFunc(out, func(o Measured) bool { return o.Column == m.Column }); i < 0 {
			out = append(out, m)
		} else if len(out[i].Values) == 0 && len(m.Values) > 0 {
			out[i] = m
		}
	}
	if len(gone) > 0 {
		if err := r.store.forget(context.WithoutCancel(ctx), a.ID, gone); err != nil {
			log.Warn().Err(err).Str("asset_id", a.ID).Msg("Could not delete what was measured of columns that changed")
		}
	}
	return out, nil
}

// table is what the catalogue says of a table that bears on how sensitive it is.
type table struct {
	*sensitivity.Asset
	// parts are the names of its partitions.
	parts []string
}

// describe reads that of a table. What is said of a partition counts for the table it is of, whose rows it holds, and is taken once, since a table may have thousands that all say the same.
func (r *Reader) describe(ctx context.Context, a *asset.Asset) (*table, error) {
	terms, err := r.terms.GetTerms(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("reading the asset's glossary terms: %w", err)
	}
	marks, err := r.marks.ListFieldAnnotations(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("reading what is marked on the asset's columns: %w", err)
	}
	about := &table{Asset: sensitivity.Describe(a, terms, marks)}
	if a.Metadata["partition_key"] == nil {
		return about, nil
	}
	parts, err := dataquery.PartitionsOf(ctx, r.store.db, []string{a.ID}, true)
	if err != nil {
		return nil, err
	}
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
	for _, p := range parts[a.ID] {
		terms, marks = nil, nil
		if p.Marked {
			if terms, err = r.terms.GetTerms(ctx, p.Asset.ID); err != nil {
				return nil, fmt.Errorf("reading a partition's glossary terms: %w", err)
			}
			if marks, err = r.marks.ListFieldAnnotations(ctx, p.Asset.ID); err != nil {
				return nil, fmt.Errorf("reading what is marked on a partition's columns: %w", err)
			}
		}
		part := sensitivity.Describe(&p.Asset, terms, marks)
		about.parts = append(about.parts, part.Name)
		if first("description", part.Description) {
			about.Description += part.Description
		}
		about.Tags, about.Terms = append(about.Tags, news(part.Tags, "tag")...), append(about.Terms, news(part.Terms, "term")...)
		for _, col := range slices.Concat(part.Marked, part.Columns) {
			if saysMore(col) {
				about.Marked = append(about.Marked, col)
			}
		}
	}
	return about, nil
}
