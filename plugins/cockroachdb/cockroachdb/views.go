package cockroachdb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
	_ "github.com/marmotdata/plugin-sdk/lineage/sql/postgres"
	"github.com/rs/zerolog/log"
)

// listViewReads returns the relations CockroachDB recorded that each view reads, by the view's key. A definition alone doesn't say it, as the name of a CTE looks like that of a table.
func listViewReads(ctx context.Context, conn *pgx.Conn) (map[string][]string, error) {
	rows, err := conn.Query(ctx, `
		SELECT DISTINCT vn.nspname, v.relname, rn.nspname, r.relname
		FROM pg_catalog.pg_rewrite w
		JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_rewrite'::regclass AND d.objid = w.oid AND d.refclassid = 'pg_catalog.pg_class'::regclass
		JOIN pg_catalog.pg_class v ON v.oid = w.ev_class
		JOIN pg_catalog.pg_namespace vn ON vn.oid = v.relnamespace
		JOIN pg_catalog.pg_class r ON r.oid = d.refobjid
		JOIN pg_catalog.pg_namespace rn ON rn.oid = r.relnamespace
		WHERE r.oid <> v.oid
		ORDER BY vn.nspname, v.relname, rn.nspname, r.relname`)
	if err != nil {
		return nil, fmt.Errorf("querying the views' dependencies: %w", err)
	}
	reads := make(map[string][]string)
	var view, read relation
	if _, err := pgx.ForEachRow(rows, []any{&view.Schema, &view.Name, &read.Schema, &read.Name}, func() error {
		reads[view.key()] = append(reads[view.key()], read.key())
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading the views' dependencies: %w", err)
	}
	return reads, nil
}

// viewColumnLineage derives a view's column edges from its definition,
// keyed by source-relation MRN. It returns nil when the definition cannot
// be parsed, which leaves the view with table-level lineage only. The error is only that it took too long.
func viewColumnLineage(ctx context.Context, dbName string, view relation, definition string, sources []sqllineage.ExtractSource) (map[string][]pluginsdk.ColumnEdge, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	var extractor sqllineage.Extractor
	edges, err := inTime(ctx, viewLimit, func(ctx context.Context) (map[string][]pluginsdk.ColumnEdge, error) {
		return extractor.Extract(ctx, sqllineage.ExtractRequest{
			SQL:             definition,
			Dialect:         "cockroachdb",
			DefaultDatabase: dbName,
			DefaultSchema:   view.Schema,
			Sources:         sources,
		})
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return nil, err
	}
	if err != nil {
		log.Debug().Err(err).Str("view", view.key()).Msg("View column lineage extract failed; falling back to table-only")
		return nil, nil
	}
	for _, source := range sources {
		if found := edges[source.MRN]; found != nil {
			edges[source.MRN] = withKnownColumns(found, source.Columns)
		}
	}
	return edges, nil
}

// viewExtractSource describes a discovered relation to the extractor, with the columns column discovery found for it.
func viewExtractSource(cfg *Config, dbName string, r relation, columns []column) sqllineage.ExtractSource {
	cols := make(map[string]string, len(columns))
	for _, c := range columns {
		cols[c.Name] = readableType(c.DataType)
	}
	return sqllineage.ExtractSource{
		MRN:      assetMRN(cfg, r.assetType(), dbName, r.Schema, r.Name),
		Database: dbName,
		Schema:   r.Schema,
		Table:    r.Name,
		Columns:  cols,
	}
}

// readableType writes a column type as one the extractor knows, as a table with an unknown one loses the types of all its columns. An enum, which carries its schema, is read as text.
func readableType(columnType string) string {
	name, isArray := strings.CutSuffix(columnType, "[]")
	bare, _, _ := strings.Cut(name, "(")
	bare, _, _ = strings.Cut(bare, " ")
	switch strings.ToUpper(bare) {
	case "STRING", "CITEXT", "GEOGRAPHY", "GEOMETRY", "BOX2D", "VECTOR", "LTREE":
		name = "text"
	case "BYTES":
		name = "bytea"
	default:
		if strings.Contains(name, ".") {
			name = "text"
		}
	}
	if isArray {
		name += "[]"
	}
	return name
}

// withKnownColumns leaves out the source columns that the table doesn't have, which the extractor makes up when it can't follow an expression.
func withKnownColumns(edges []pluginsdk.ColumnEdge, known map[string]string) []pluginsdk.ColumnEdge {
	if len(known) == 0 {
		return edges
	}
	var kept []pluginsdk.ColumnEdge
	for _, e := range edges {
		e.FromColumns = slices.DeleteFunc(slices.Clone(e.FromColumns), func(name string) bool { _, ok := known[name]; return !ok })
		if len(e.FromColumns) > 0 {
			kept = append(kept, e)
		}
	}
	return kept
}

// viewLineage links every view to the relations it reads.
// Edges run in the direction the data flows, base relation to view, the
// same way the MongoDB plugin draws its VIEW_OF edges. Each edge carries the
// column lineage the SQL extractor derives from the definition; a view whose
// definition the extractor cannot parse keeps its table-level edges.
func viewLineage(ctx context.Context, cfg *Config, dbName string, relations []relation, definitions map[string]string, reads map[string][]string, known map[string]relation, columns map[string][]column) ([]pluginsdk.LineageEdge, []unreadView) {
	var edges []pluginsdk.LineageEdge
	var unread []unreadView
	for _, view := range relations {
		if !view.isView() {
			continue
		}
		var sources []sqllineage.ExtractSource
		for _, key := range reads[view.key()] {
			if r, ok := known[key]; ok {
				sources = append(sources, viewExtractSource(cfg, dbName, r, columns[key]))
			}
		}
		viewMRN := assetMRN(cfg, view.assetType(), dbName, view.Schema, view.Name)
		columnEdges, err := viewColumnLineage(ctx, dbName, view, definitions[view.key()], sources)
		if err != nil {
			unread = append(unread, unreadView{viewMRN, dbName + "." + view.key()})
		}
		for _, source := range sources {
			edges = append(edges, pluginsdk.LineageEdge{
				Source:        source.MRN,
				Target:        viewMRN,
				Type:          "VIEW_OF",
				ColumnLineage: columnEdges[source.MRN],
			})
		}
	}
	return edges, unread
}
