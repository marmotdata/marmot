package postgresql

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
	_ "github.com/marmotdata/plugin-sdk/lineage/sql/postgres"
	"github.com/rs/zerolog/log"
)

func (s *Source) discoverViewLineage(ctx context.Context, dbName string, dbAssets []pluginsdk.Asset) ([]pluginsdk.LineageEdge, error) {
	if len(dbAssets) == 0 {
		return nil, nil
	}

	viewDefs, err := readAgain(func() (map[schemaTable]string, error) { return s.fetchViewDefinitions(ctx) })
	if err != nil {
		return nil, fmt.Errorf("fetching view definitions: %w", err)
	}
	if len(viewDefs) == 0 {
		return nil, nil
	}

	assetIdx := map[schemaTable]*pluginsdk.Asset{}
	for i := range dbAssets {
		a := &dbAssets[i]
		if a.Type != "Table" && a.Type != "View" {
			continue
		}
		st, ok := schemaTableOf(a)
		if !ok {
			continue
		}
		assetIdx[st] = a
	}
	addViewSQL(assetIdx, viewDefs)

	reads, err := readAgain(func() (*viewReads, error) { return fetchViewReads(ctx, s.pool, s.config.ExcludeSystemSchemas) })
	if err != nil {
		return nil, fmt.Errorf("fetching what the views read: %w", err)
	}
	sources := make(map[schemaTable]sqllineage.ExtractSource, len(assetIdx))
	for st, a := range assetIdx {
		if a.MRN != nil {
			sources[st] = sqllineage.ExtractSource{MRN: *a.MRN, Columns: decodeColumns(a.Schema["columns"])}
		}
	}
	if err := reads.describe(ctx, s.pool, dbName, sources); err != nil {
		return nil, err
	}

	var edges []pluginsdk.LineageEdge
	for _, v := range reads.views {
		view, ok := sources[v.name]
		if !ok {
			continue
		}
		result, err := reads.lineage(ctx, dbName, v)
		if err != nil {
			log.Info().Err(err).Str("view", v.name.String()).Msg("The view's SQL could not be read, so it has no lineage")
			continue
		}
		for source, columns := range result {
			if source == view.MRN {
				continue
			}
			edges = append(edges, pluginsdk.LineageEdge{Source: source, Target: view.MRN, Type: "DEPENDS_ON", ColumnLineage: columns})
		}
	}

	return edges, nil
}

// addViewSQL gives each view the SQL it is defined by, unless that shows a secret.
func addViewSQL(assets map[schemaTable]*pluginsdk.Asset, definitions map[schemaTable]string) {
	for st, definition := range definitions {
		a, definition := assets[st], strings.TrimSpace(definition)
		if a == nil || definition == "" {
			continue
		}
		if showsSecret(definition) {
			log.Info().Str("view", st.String()).Msg("The view's SQL is left out, as it shows a password or a key")
			continue
		}
		language := "sql"
		a.Query, a.QueryLanguage = &definition, &language
	}
}

func schemaTableOf(a *pluginsdk.Asset) (schemaTable, bool) {
	schema, ok := a.Metadata["schema"].(string)
	if !ok {
		return schemaTable{}, false
	}
	table, ok := a.Metadata["table_name"].(string)
	if !ok {
		return schemaTable{}, false
	}
	return schemaTable{schema: schema, table: table}, true
}

// decodeColumns pulls (name → type) out of the JSON blob the postgres
// plugin stashes into Asset.Schema["columns"] (see getBulkColumnInfo).
func decodeColumns(raw string) map[string]string {
	out := map[string]string{}
	if raw == "" {
		return out
	}
	var arr []map[string]any
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return out
	}
	for _, c := range arr {
		name, _ := c["column_name"].(string)
		typ, _ := c["data_type"].(string)
		if name != "" {
			out[name] = typ
		}
	}
	return out
}

func (s *Source) fetchViewDefinitions(ctx context.Context) (map[schemaTable]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
        SELECT schemaname, viewname, ` + shown(`definition`) + ` FROM pg_catalog.pg_views
        WHERE (schemaname !~ '^pg_' OR NOT $1) AND schemaname != 'information_schema'
        UNION ALL
        SELECT schemaname, matviewname, ` + shown(`definition`) + ` FROM pg_catalog.pg_matviews
        WHERE (schemaname !~ '^pg_' OR NOT $1) AND schemaname != 'information_schema'`

	rows, err := readCatalog(ctx, s.pool, query, s.config.ExcludeSystemSchemas)
	if err != nil {
		return nil, fmt.Errorf("querying view definitions: %w", err)
	}
	defer rows.Close()

	out := map[schemaTable]string{}
	for rows.Next() {
		var schema, name string
		var def *string
		if err := rows.Scan(&schema, &name, &def); err != nil {
			log.Warn().Err(err).Msg("scanning view definition")
			continue
		}
		// A view dropped after the query began has no definition.
		if def != nil {
			out[schemaTable{schema: schema, table: name}] = *def
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating view definitions: %w", err)
	}
	return out, nil
}
