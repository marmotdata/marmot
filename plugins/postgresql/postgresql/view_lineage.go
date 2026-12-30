package postgresql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
	_ "github.com/marmotdata/plugin-sdk/lineage/sql/postgres"
	"github.com/rs/zerolog/log"
)

// databaseViews is what the views of one database read, asked of it before their SQL is read, which needs no database.
type databaseViews struct {
	database string
	reads    *viewReads
	// mrns are the MRNs of the views among the assets.
	mrns map[schemaTable]string
}

// readViews gives each view its SQL and asks the database what they read. It gives nil for a database without views.
func (s *Source) readViews(ctx context.Context, dbName string, dbAssets []pluginsdk.Asset) (*databaseViews, error) {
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

	views := &databaseViews{database: dbName, reads: reads, mrns: map[schemaTable]string{}}
	for _, v := range reads.views {
		if view, ok := sources[v.name]; ok {
			views.mrns[v.name] = view.MRN
		}
	}
	return views, nil
}

// lineage links every view to what it reads, and names the views whose SQL could not be read in time. A view whose SQL is not read is linked to the tables PostgreSQL records for it, without columns.
func (d *databaseViews) lineage(ctx context.Context) ([]pluginsdk.LineageEdge, []unreadView) {
	var edges []pluginsdk.LineageEdge
	var unread []unreadView
	for _, v := range d.reads.views {
		view, ok := d.mrns[v.name]
		if !ok {
			continue
		}
		result, err := inTime(ctx, viewLimit, func(ctx context.Context) (map[string][]pluginsdk.ColumnEdge, error) {
			return d.reads.lineage(ctx, d.database, v)
		})
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			unread = append(unread, unreadView{view, d.database + "." + v.name.String()})
			edges = append(edges, d.tableLinks(v, view)...)
			continue
		}
		if err != nil {
			log.Info().Err(err).Str("view", v.name.String()).Msg("The view's SQL could not be read, so its links name no columns")
			edges = append(edges, d.tableLinks(v, view)...)
			continue
		}
		for source, columns := range result {
			if source == view {
				continue
			}
			edges = append(edges, pluginsdk.LineageEdge{Source: source, Target: view, Type: "DEPENDS_ON", ColumnLineage: columns})
		}
	}
	if len(unread) > 0 {
		log.Warn().Str("database", d.database).Int("count", len(unread)).Msg("The SQL of some views took too long to read, so the columns of their links stay as they were")
	}
	return edges, unread
}

// tableLinks links a view to the assets PostgreSQL records that it reads.
func (d *databaseViews) tableLinks(v viewRead, view string) []pluginsdk.LineageEdge {
	var edges []pluginsdk.LineageEdge
	for _, source := range slices.Sorted(maps.Keys(d.reads.linkable(v))) {
		if source != view {
			edges = append(edges, pluginsdk.LineageEdge{Source: source, Target: view, Type: "DEPENDS_ON"})
		}
	}
	return edges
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
