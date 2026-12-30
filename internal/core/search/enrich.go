package search

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/rs/zerolog/log"
)

// entityOwnersSQL lists every owner of the assets, glossary terms and data products whose ids an SQL array holds as (entity_type, entity_id, owner_id, owner_kind, owner_name, closed), with entity_type matching search_index.type. The array may hold ids of other kinds too, and an empty text stands for all.
func entityOwnersSQL(ids string) string {
	var kinds []string
	for _, kind := range [][3]string{{"asset", "asset_owners", "asset_id"}, {"glossary", "glossary_term_owners", "glossary_term_id::text"}, {"data_product", "data_product_owners", "data_product_id::text"}} {
		where := ""
		if ids != "" {
			where = fmt.Sprintf("WHERE o.%s = ANY(%s)", kind[2], ids)
		}
		kinds = append(kinds, fmt.Sprintf(`
			SELECT '%s' AS entity_type, o.%s AS entity_id,
			       COALESCE(o.user_id, o.team_id)::text AS owner_id,
			       CASE WHEN o.user_id IS NOT NULL THEN 'user' ELSE 'team' END AS owner_kind,
			       COALESCE(NULLIF(u.name, ''), u.username, t.name, '') AS owner_name,
			       %s AS closed
			FROM %s o
			LEFT JOIN users u ON u.id = o.user_id
			LEFT JOIN teams t ON t.id = o.team_id
			%s`, kind[0], kind[2], ownership.ClosedSQL, kind[1], where))
	}
	return strings.Join(kinds, " UNION ALL ")
}

// ownerFilterCondition matches rows owned by any of the users and teams whose ids are in the given parameter, see ownerIDs. It starts from what they own, which the owners tables have indexes for.
func ownerFilterCondition(param int) string {
	return "(type, entity_id) IN (" + ownedBy(param) + ")"
}

// ownedBy selects what the owners in a parameter own.
func ownedBy(param int) string {
	var owned []string
	for _, kind := range ownedKinds {
		for _, column := range []string{"user_id", "team_id"} {
			owned = append(owned, fmt.Sprintf("SELECT '%s', %s FROM %s WHERE %s = ANY($%d::uuid[])", kind.of, kind.id, kind.table, column, param))
		}
	}
	return strings.Join(owned, " UNION ALL ")
}

// ownerIDs leaves out what is no id of a user or a team, which nothing is owned by.
func ownerIDs(owners []string) []string {
	ids := []string{}
	for _, owner := range owners {
		if id, err := uuid.Parse(owner); err == nil && id.String() == owner {
			ids = append(ids, owner)
		}
	}
	return ids
}

// ownedKinds are the kinds of search_index.type that have owners, the table of those and what in it names the row owned.
var ownedKinds = []struct {
	of        ResultType
	table, id string
}{{ResultTypeAsset, "asset_owners", "asset_id::text"}, {ResultTypeGlossary, "glossary_term_owners", "glossary_term_id::text"}, {ResultTypeDataProduct, "data_product_owners", "data_product_id::text"}}

// namedOwners is the SQL for owners as an id, a kind, a name and a count, from a query for counts by user_id and team_id. The names come after the counting, as there are far fewer owners than things owned.
func namedOwners(counts []string) string {
	return `SELECT COALESCE(c.user_id, c.team_id)::text, CASE WHEN c.user_id IS NOT NULL THEN 'user' ELSE 'team' END, COALESCE(NULLIF(u.name, ''), u.username, t.name, ''), c.n
		FROM (SELECT user_id, team_id, SUM(n)::bigint AS n FROM (` + strings.Join(counts, " UNION ALL ") + `) counted GROUP BY 1, 2 HAVING SUM(n) > 0) c
		LEFT JOIN users u ON u.id = c.user_id
		LEFT JOIN teams t ON t.id = c.team_id`
}

// ownersOfMatches is namedOwners for the rows of matches, a query of type and entity_id beside it.
var ownersOfMatches = func() string {
	var counts []string
	for _, kind := range ownedKinds {
		counts = append(counts, fmt.Sprintf("SELECT o.user_id, o.team_id, COUNT(*) AS n FROM matches JOIN %s o ON o.%s = matches.entity_id WHERE matches.type = '%s' GROUP BY 1, 2", kind.table, kind.id, kind.of))
	}
	return namedOwners(counts)
}()

// ownersOfAll is namedOwners for everything of the filter's kinds, and its parameters. Everything owned is counted from the owners tables alone, and the few assets that a listing leaves out are taken off.
func ownersOfAll(filter Filter) (string, []any) {
	var counts []string
	for _, kind := range ownedKinds {
		if !slices.Contains(filter.Types, kind.of) {
			continue
		}
		if kind.of != ResultTypeAsset {
			counts = append(counts, fmt.Sprintf("SELECT o.user_id, o.team_id, COUNT(*) AS n FROM %s o JOIN search_index si ON si.type = '%s' AND si.entity_id = o.%s GROUP BY 1, 2", kind.table, kind.of, kind.id))
			continue
		}
		counts = append(counts, `SELECT user_id, team_id, COUNT(*) AS n FROM asset_owners GROUP BY 1, 2`,
			`SELECT user_id, team_id, -COUNT(*) FROM asset_owners WHERE asset_id IN (
				SELECT id FROM assets WHERE is_stub
				UNION SELECT unnest($1::text[])
				UNION SELECT asset_id FROM asset_partitions WHERE NOT own AND tables && $2::text[]) GROUP BY 1, 2`)
	}
	if len(counts) == 0 {
		return "SELECT '', '', '', 0::bigint WHERE FALSE", nil
	}
	if !slices.Contains(filter.Types, ResultTypeAsset) {
		return namedOwners(counts), nil
	}
	return namedOwners(counts), []any{filter.HiddenAssets, filter.fold.Tables}
}

// EnrichResults adds owners, counts and asset signals to a page of results. Each detail is best effort: a failure is logged and leaves that detail out rather than failing the search.
func (r *PostgresRepository) EnrichResults(ctx context.Context, results []*Result) {
	if len(results) == 0 || r.db == nil {
		return
	}
	ids := map[ResultType][]string{}
	for _, res := range results {
		ids[res.Type] = append(ids[res.Type], res.ID)
	}

	// Beside the rest, so that a page takes no longer for it
	var partitions sync.WaitGroup
	if assetIDs := ids[ResultTypeAsset]; len(assetIDs) > 0 {
		partitions.Go(func() {
			defer fault.Caught(nil, "Counting the partitions of search results failed")
			r.enrichPartitions(ctx, results, assetIDs)
		})
	}
	defer partitions.Wait()
	if err := r.enrichOwners(ctx, results, ids); err != nil {
		log.Warn().Err(err).Msg("Failed to add owners to search results")
	}
	if assetIDs := ids[ResultTypeAsset]; len(assetIDs) > 0 {
		r.enrichAssets(ctx, results, assetIDs)
	}
	if err := r.enrichCounts(ctx, results, ids); err != nil {
		log.Warn().Err(err).Msg("Failed to add counts to search results")
	}
}

func (r *PostgresRepository) enrichOwners(ctx context.Context, results []*Result, ids map[ResultType][]string) error {
	var types, entityIDs []string
	for _, t := range []ResultType{ResultTypeAsset, ResultTypeGlossary, ResultTypeDataProduct} {
		for _, id := range ids[t] {
			types = append(types, string(t))
			entityIDs = append(entityIDs, id)
		}
	}
	if len(entityIDs) == 0 {
		return nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT o.entity_type, o.entity_id, o.owner_id, o.owner_kind, o.owner_name, o.closed
		FROM (`+entityOwnersSQL("$2::text[]")+`) o
		JOIN unnest($1::text[], $2::text[]) AS want(entity_type, entity_id)
		  ON want.entity_type = o.entity_type AND want.entity_id = o.entity_id
		ORDER BY o.owner_kind DESC, o.owner_name`, types, entityIDs)
	if err != nil {
		return fmt.Errorf("querying owners: %w", err)
	}
	defer rows.Close()
	owners := map[string][]ResultOwner{}
	for rows.Next() {
		var entityType, entityID string
		var o ResultOwner
		if err := rows.Scan(&entityType, &entityID, &o.ID, &o.Kind, &o.Name, &o.Closed); err != nil {
			return fmt.Errorf("scanning owner: %w", err)
		}
		key := entityType + "/" + entityID
		owners[key] = append(owners[key], o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, res := range results {
		if o := owners[string(res.Type)+"/"+res.ID]; len(o) > 0 {
			res.Owners = o
		}
	}
	return nil
}

func (r *PostgresRepository) enrichAssets(ctx context.Context, results []*Result, assetIDs []string) {
	popularity, err := r.signals.Popularity(ctx, assetIDs)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to add popularity to search results")
	}
	stale, err := r.signals.Stale(ctx, assetIDs)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to add staleness to search results")
	}
	sizes, err := r.signals.Sizes(ctx, assetIDs)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to add sizes to search results")
	}
	for _, res := range results {
		if res.Type != ResultTypeAsset {
			continue
		}
		if level, ok := popularity[res.ID]; ok {
			res.Popularity = &level
		}
		if s, ok := stale[res.ID]; ok {
			res.Stale = &s
		}
		if size, ok := sizes[res.ID]; ok {
			res.RowCount = size.Rows
			res.ColumnCount = size.Columns
		}
	}
}

// enrichCounts adds linked asset counts to glossary terms (counting assets whose schema fields carry the term), asset counts to data products and member and asset counts to teams, in one round trip.
func (r *PostgresRepository) enrichCounts(ctx context.Context, results []*Result, ids map[ResultType][]string) error {
	terms, products, teams := ids[ResultTypeGlossary], ids[ResultTypeDataProduct], ids[ResultTypeTeam]
	if len(terms)+len(products)+len(teams) == 0 {
		return nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT 'glossary', linked.term_id::text, COUNT(*), 0
		FROM (
			SELECT at.glossary_term_id AS term_id, at.asset_id FROM asset_terms at WHERE at.glossary_term_id::text = ANY($1)
			UNION SELECT ft.glossary_term_id, ft.asset_id FROM asset_field_terms ft WHERE ft.glossary_term_id::text = ANY($1)
		) linked
		GROUP BY linked.term_id
		UNION ALL
		SELECT 'data_product', m.data_product_id::text, COUNT(*), 0
		FROM data_product_memberships m
		WHERE m.data_product_id::text = ANY($2)
		GROUP BY m.data_product_id
		UNION ALL
		SELECT 'team', t.id::text,
		       (SELECT COUNT(*) FROM asset_owners ao WHERE ao.team_id = t.id),
		       (SELECT COUNT(*) FROM team_members tm WHERE tm.team_id = t.id)
		FROM teams t
		WHERE t.id::text = ANY($3)`, terms, products, teams)
	if err != nil {
		return fmt.Errorf("querying counts: %w", err)
	}
	defer rows.Close()
	type counts struct{ assets, members int }
	found := map[string]counts{}
	for rows.Next() {
		var kind, id string
		var c counts
		if err := rows.Scan(&kind, &id, &c.assets, &c.members); err != nil {
			return fmt.Errorf("scanning counts: %w", err)
		}
		found[kind+"/"+id] = c
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, res := range results {
		c := found[string(res.Type)+"/"+res.ID]
		assets, members := c.assets, c.members
		switch res.Type {
		case ResultTypeGlossary:
			res.LinkedAssetCount = &assets
		case ResultTypeDataProduct:
			res.AssetCount = &assets
		case ResultTypeTeam:
			res.AssetCount = &assets
			res.MemberCount = &members
		}
	}
	return nil
}
