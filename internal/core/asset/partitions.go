package asset

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A partitioned table and its partitions have the same columns and much the same name, so a word that finds one finds hundreds. A search that finds the table leaves its partitions out, unless it asks for them by name or they have a tag, a provider or an owner that the table lacks.

// NamedTable is a partitioned table that a search may find.
type NamedTable struct{ ID, Name string }

// Fold is the partitions that a search leaves out, by the tables it found.
type Fold struct {
	// Asked is the name searched for in lower case, empty without a text.
	Asked string
	// Names are the whole names, in lower case, whose partitions stay: the one searched for and those that conditions name.
	Names []string
	// Tables are those whose name holds the one asked for. Of their partitions only those in Names stay.
	Tables []string
	// Unnamed are those found by something else, such as payment for payment_p2. Their partitions with the name asked for in theirs stay.
	Unnamed []string
}

// NewFold sorts the partitioned tables that a search finds, which asks for one name in its text and perhaps for others in its conditions.
func NewFold(asked string, conditions []string, found []NamedTable) Fold {
	f := Fold{Asked: strings.ToLower(asked)}
	for _, name := range append([]string{asked}, conditions...) {
		if name != "" {
			f.Names = append(f.Names, strings.ToLower(name))
		}
	}
	for _, t := range found {
		if strings.Contains(strings.ToLower(t.Name), f.Asked) {
			f.Tables = append(f.Tables, t.ID)
		} else {
			f.Unnamed = append(f.Unnamed, t.ID)
		}
	}
	return f
}

// Clause is the SQL for a row that the fold keeps, by the column of its id, empty when it keeps all, with its parameters added to those given.
func (f Fold) Clause(id string, params []any) (string, []any) {
	var kept []string
	add := func(tables []string, unless string, asked any) {
		if len(tables) == 0 {
			return
		}
		params = append(params, tables)
		clause := fmt.Sprintf("%s NOT IN (SELECT asset_id FROM asset_partitions WHERE NOT own AND tables && $%d::text[])", id, len(params))
		if len(f.Names) > 0 {
			params = append(params, asked)
			clause += " OR " + fmt.Sprintf(unless, len(params))
		}
		kept = append(kept, "("+clause+")")
	}
	add(f.Tables, "lower(name) = ANY($%d::text[])", f.Names)
	if f.Asked == "" {
		return strings.Join(kept, " AND "), params
	}
	add(f.Unnamed, "strpos(lower(name), $%d::text) > 0", f.Asked)
	return strings.Join(kept, " AND "), params
}

// partitionedAmong lists the partitioned tables among the assets that a query selects.
func (r *PostgresRepository) partitionedAmong(ctx context.Context, query string, params []any) ([]NamedTable, error) {
	rows, err := r.db.Query(ctx, `SELECT id::text, COALESCE(name, '') FROM (`+query+`) found WHERE type = 'Table' AND metadata ? 'partition_key'`, params...)
	if err != nil {
		return nil, fmt.Errorf("looking for partitioned tables: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[NamedTable])
}

// CountKey is a value that assets are counted by, such as the type Table.
type CountKey struct{ Dimension, Key string }

// foldedCounts counts the partitions that a listing of everything leaves out, by the dimensions of summary_counts.
func (r *PostgresRepository) foldedCounts(ctx context.Context) (map[CountKey]int, error) {
	rows, err := r.db.Query(ctx, `
		SELECT a.type, a.providers, a.tags, count(*) FROM asset_partitions p JOIN assets a ON a.id = p.asset_id
		WHERE NOT p.own AND p.tables <> '{}' GROUP BY 1, 2, 3`)
	if err != nil {
		return nil, fmt.Errorf("counting partitions: %w", err)
	}
	return CountRows(rows)
}

// CountRows adds up rows of a type, providers, tags and how many assets have them.
func CountRows(rows pgx.Rows) (map[CountKey]int, error) {
	counts := map[CountKey]int{}
	var kind string
	var providers, tags []string
	var n int
	_, err := pgx.ForEachRow(rows, []any{&kind, &providers, &tags, &n}, func() error {
		counts[CountKey{"entity_type", "asset"}] += n
		counts[CountKey{"type", kind}] += n
		for _, p := range providers {
			counts[CountKey{"provider", p}] += n
		}
		for _, t := range tags {
			counts[CountKey{"tag", t}] += n
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading counts of assets: %w", err)
	}
	return counts, nil
}
