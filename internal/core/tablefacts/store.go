package tablefacts

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// maxAge is how long a measurement is told: an older one is held back, since a warning beside it does little for a small model.
const maxAge = 30 * 24 * time.Hour

// Kinds of a stored fact.
const (
	kindCounts = "counts"
	kindValues = "values"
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
	// Skip are the columns whose values are not asked for again before the table changes, since they are no category or could not be listed.
	Skip []string `json:"skip,omitempty"`
	// SkipSince is when the first of them was left out. After maxAge all are asked for again.
	SkipSince *time.Time `json:"skip_since,omitempty"`
}

// store keeps what was measured. A new measurement of a table replaces all of the last from the same source.
type store struct{ db *pgxpool.Pool }

func (s store) of(ctx context.Context, assetID string) ([]fact, error) {
	rows, err := s.db.Query(ctx, `
		SELECT field_path, kind, column_type, fact, source, statement, query_id::text, measured_at
		FROM asset_facts WHERE asset_id = $1 ORDER BY field_path, kind, measured_at DESC`, assetID)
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

// save writes facts of a table as a source has it. all takes away every other of that source.
func (s store) save(ctx context.Context, source, assetID string, all bool, facts ...fact) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if all {
			if _, err := tx.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND source = $2`, assetID, source); err != nil {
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
	rows, err := s.db.Query(ctx, `SELECT DISTINCT asset_id FROM asset_facts WHERE source = $1 AND field_path <> ''`, source)
	if err != nil {
		return nil, fmt.Errorf("listing measured tables: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// partitions are those of some tables that are a partition of another, whose values are not those of the table people mean.
func (s store) partitions(ctx context.Context, assetIDs []string) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.id FROM assets a WHERE a.id = ANY($1) AND EXISTS (
			SELECT 1 FROM lineage_edges e JOIN assets p ON p.mrn = e.source_mrn
			WHERE e.target_mrn = a.mrn AND e.type = 'CONTAINS' AND p.metadata ? 'partition_key')`, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("reading which tables are partitions: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, err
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
	about, err := describe(ctx, a, r.terms, r.marks)
	if err != nil {
		return nil, err
	}
	columns := map[string]asset.SchemaColumn{}
	for _, c := range measurable(a, about) {
		columns[c.Name] = c
	}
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
		if !ok || c.Type != f.columnType || filled || r.now().Sub(f.at) > maxAge {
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

func describe(ctx context.Context, a *asset.Asset, terms Terms, marks sensitivity.FieldMarks) (*sensitivity.Asset, error) {
	t, err := terms.GetTerms(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("reading the asset's glossary terms: %w", err)
	}
	var m []assetdetail.FieldAnnotation
	if m, err = marks.ListFieldAnnotations(ctx, a.ID); err != nil {
		return nil, fmt.Errorf("reading what is marked on the asset's columns: %w", err)
	}
	return sensitivity.Describe(a, t, m), nil
}
