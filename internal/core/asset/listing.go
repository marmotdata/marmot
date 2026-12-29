package asset

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// countListed counts what a listing without a text holds: in all, and with counts by type, provider and tag too. The counts that Marmot keeps answer where nothing but the type narrows it, and otherwise every match is read, by its narrowest columns.
func (r *PostgresRepository) countListed(ctx context.Context, filter SearchFilter, counts bool, fold Fold) (int, AvailableFilters, error) {
	found := AvailableFilters{Types: map[string]int{}, Providers: map[string]int{}, Tags: map[string]int{}}
	var where string
	var params []any
	narrow := func(clause string, value any) {
		params = append(params, value)
		where += " AND " + fmt.Sprintf(clause, len(params))
	}
	if len(filter.Types) > 0 {
		narrow("type = ANY($%d)", filter.Types)
	}
	// Whether the counts by type are enough to tell the total
	byType := !counts
	if len(filter.Providers) > 0 {
		narrow("providers && $%d", filter.Providers)
		byType = false
	}
	if len(filter.Tags) > 0 {
		narrow("tags @> $%d", filter.Tags)
		byType = false
	}
	if filter.OwnerType != nil && filter.OwnerID != nil && (*filter.OwnerType == "user" || *filter.OwnerType == "team") {
		narrow("id IN (SELECT asset_id FROM asset_owners WHERE "+*filter.OwnerType+"_id = $%d)", *filter.OwnerID)
		byType = false
	}

	if byType || len(params) == 0 {
		return r.countKept(ctx, filter, counts, fold, found)
	}

	folded, params := fold.Clause("id", params)
	if folded != "" {
		where += " AND " + folded
	}
	if filter.NotHeld {
		where += " AND " + notHeld
	}
	// Stubs are read apart, so that the others can come from the indexes that leave them out
	kinds := []string{"is_stub = FALSE"}
	if filter.IncludeStubs {
		kinds = append(kinds, "is_stub AND "+confirmedOnly)
	}
	each := func(columns string) string {
		var parts []string
		for _, kind := range kinds {
			parts = append(parts, "SELECT "+columns+" FROM assets WHERE "+kind+where)
		}
		return strings.Join(parts, " UNION ALL ")
	}
	if !counts {
		var total int
		err := r.db.QueryRow(ctx, "SELECT COUNT(*) FROM ("+each("id")+") listed", params...).Scan(&total)
		return total, found, err
	}

	rows, err := r.db.Query(ctx, "SELECT type, providers, '{}'::text[], COUNT(*) FROM ("+each("type, providers")+") listed GROUP BY 1, 2", params...)
	if err != nil {
		return 0, found, err
	}
	sums, err := CountRows(rows)
	if err != nil {
		return 0, found, err
	}
	total := found.fill(sums)
	if !filter.SkipTagCounts {
		rows, err := r.db.Query(ctx, "SELECT tag, COUNT(*) FROM ("+each("tags")+") listed, LATERAL (SELECT DISTINCT t AS tag FROM unnest(tags) t WHERE t <> '') once GROUP BY tag", params...)
		if err != nil {
			return 0, found, err
		}
		var tag string
		var n int
		if _, err := pgx.ForEachRow(rows, []any{&tag, &n}, func() error { found.Tags[tag] = n; return nil }); err != nil {
			return 0, found, fmt.Errorf("reading counts of tags: %w", err)
		}
	}
	return total, found, nil
}

// countKept is countListed from the counts in summary_counts, which triggers keep of every asset that is no stub. The stubs asked for are added, and the entries held back and the partitions left out are taken off.
func (r *PostgresRepository) countKept(ctx context.Context, filter SearchFilter, counts bool, fold Fold, found AvailableFilters) (int, AvailableFilters, error) {
	var types []string
	if len(filter.Types) > 0 {
		types = filter.Types
	}
	dimensions := []string{"type"}
	if counts {
		dimensions = append(dimensions, "provider", "tag")
	}
	rows, err := r.db.Query(ctx, `SELECT dimension, key, count FROM summary_counts WHERE dimension = ANY($1) AND ($2::text[] IS NULL OR key = ANY($2))`, dimensions, types)
	if err != nil {
		return 0, found, err
	}
	sums := map[CountKey]int{}
	var key CountKey
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&key.Dimension, &key.Key, &n}, func() error { sums[key] = n; return nil }); err != nil {
		return 0, found, fmt.Errorf("reading the counts kept: %w", err)
	}
	for k, n := range sums {
		if k.Dimension == "type" {
			sums[everyAsset] += n
		}
	}

	params := []any{types}
	const listed = " AND ($1::text[] IS NULL OR type = ANY($1))"
	var changes, leftOut []string
	kept, params := fold.Clause("id", params)
	if kept != "" {
		kept = " AND " + kept
		leftOut = append(leftOut, fmt.Sprintf("SELECT asset_id FROM asset_partitions WHERE NOT own AND tables && $%d::text[]", len(params)))
	}
	if filter.NotHeld {
		kept += " AND " + notHeld
		leftOut = append(leftOut, "SELECT asset_id FROM knowledge_entries held WHERE "+isHeld)
	}
	if len(leftOut) > 0 {
		changes = append(changes, "SELECT type, providers, tags, -1 AS n FROM assets WHERE is_stub = FALSE AND id IN ("+strings.Join(leftOut, " UNION ")+")"+listed)
	}
	if filter.IncludeStubs {
		changes = append(changes, "SELECT type, providers, tags, 1 AS n FROM assets WHERE is_stub AND "+confirmedOnly+kept+listed)
	}
	if len(changes) > 0 {
		rows, err := r.db.Query(ctx, "SELECT type, providers, tags, SUM(n) FROM ("+strings.Join(changes, " UNION ALL ")+") changed GROUP BY 1, 2, 3", params...)
		if err != nil {
			return 0, found, err
		}
		changed, err := CountRows(rows)
		if err != nil {
			return 0, found, err
		}
		for k, n := range changed {
			sums[k] += n
		}
	}
	if !counts {
		return sums[everyAsset], found, nil
	}
	return found.fill(sums), found, nil
}

// everyAsset is the key that all assets are counted under.
var everyAsset = CountKey{"entity_type", "asset"}

// fill takes the counts by type, provider and tag from sums, and returns the total.
func (f AvailableFilters) fill(sums map[CountKey]int) int {
	of := map[string]map[string]int{"type": f.Types, "provider": f.Providers, "tag": f.Tags}
	for k, n := range sums {
		if values := of[k.Dimension]; values != nil && n > 0 && (k.Key != "" || k.Dimension != "tag") {
			values[k.Key] = n
		}
	}
	return sums[everyAsset]
}
