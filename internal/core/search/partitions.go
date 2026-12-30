package search

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/query"
	"github.com/rs/zerolog/log"
)

// AskedName is a search's text as the name of one asset, which is the last level of a name written in full.
func AskedName(text string) string {
	name := strings.Trim(strings.ToLower(text), " \t\"'`<>().,;:?!")
	if full := FullName(name); full != "" {
		name = full
	} else if !strings.Contains(name, "://") {
		return name
	}
	if end := strings.IndexAny(name, "?#"); end >= 0 {
		name = name[:end]
	}
	return name[strings.LastIndexAny(name, "./")+1:]
}

// foldClause is the SQL for a row of search_index that a fold keeps, empty when it keeps all.
func foldClause(f asset.Fold, params []any) (string, []any) {
	clause, params := f.Clause("entity_id", params)
	if clause != "" {
		clause = "(type <> 'asset' OR " + clause + ")"
	}
	return clause, params
}

// partitionedTables is the SQL for the assets that are partitioned tables, worded as the index on them is.
const partitionedTables = `SELECT id FROM assets WHERE type = 'Table' AND metadata ? 'partition_key'`

// foldFor finds which partitioned tables a search matches.
func (r *PostgresRepository) foldFor(ctx context.Context, searchQuery string, filter Filter, parsedQuery *query.Query) (asset.Fold, error) {
	arms, params := []textArm{{from: "search_index", where: "TRUE"}}, []any(nil)
	if strings.TrimSpace(searchQuery) != "" {
		arms, params = textArms(searchQuery, nil, foundTexts{}, false)
	}
	whereClauses, params, _ := r.buildFilterClauses(filter, parsedQuery, params, len(params))
	filters := strings.Join(whereClauses, " AND ")
	var all []string
	for _, arm := range arms {
		// The tables are looked at one by one, as they are few
		from := strings.Replace(arm.from, "search_index", `(SELECT * FROM search_index WHERE type = 'asset' AND entity_id IN (`+partitionedTables+`) OFFSET 0) search_index`, 1)
		all = append(all, fmt.Sprintf("SELECT entity_id, name FROM %s WHERE %s AND %s", from, arm.where, filters))
	}
	rows, err := r.db.Query(ctx, strings.Join(all, " UNION "), params...)
	if err != nil {
		return asset.Fold{}, fmt.Errorf("looking for partitioned tables: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[asset.NamedTable])
	if err != nil {
		return asset.Fold{}, fmt.Errorf("reading partitioned tables: %w", err)
	}
	return asset.NewFold(AskedName(searchQuery), parsedQuery.ExactNames(), found), nil
}

// enrichPartitions says of a partitioned table how many partitions hold its rows.
func (r *PostgresRepository) enrichPartitions(ctx context.Context, results []*Result, assetIDs []string) {
	rows, err := r.db.Query(ctx, `
		WITH inside AS (SELECT asset_id, tables FROM asset_partitions WHERE tables && $1::text[])
		SELECT t, count(*) FROM inside, unnest(tables) t
		WHERE t = ANY($1) AND asset_id NOT IN (SELECT unnest(tables) FROM inside)
		GROUP BY t`, assetIDs)
	counts := map[string]int{}
	var table string
	var count int
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&table, &count}, func() error {
			counts[table] = count
			return nil
		})
	}
	if err != nil {
		log.Warn().Err(err).Msg("Failed to count the partitions of search results")
	}
	for _, res := range results {
		if res.Type == ResultTypeAsset {
			res.Partitions = counts[res.ID]
		}
	}
}
