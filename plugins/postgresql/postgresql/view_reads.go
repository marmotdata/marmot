package postgresql

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
)

// viewReads is what PostgreSQL itself records about the views: which tables each one reads and which types it names. The SQL alone doesn't say it, as an equal name can stand for a table of another schema or for a CTE.
type viewReads struct {
	views     []viewRead
	relations map[uint32]*readRelation
	types     map[uint32]readType
}

type viewRead struct {
	name schemaTable
	// sql names the schema of everything but PostgreSQL's own.
	sql              string
	relations, types []uint32
}

// readRelation is a table or view, or a composite type, which PostgreSQL keeps as a relation too.
type readRelation struct {
	name   schemaTable
	source sqllineage.ExtractSource
	// rows are the relations whose rows its columns hold.
	rows []uint32
}

// readType is a type that isn't PostgreSQL's own. The reader doesn't know it, and a table it can't build loses the types of all its columns.
type readType struct {
	// written is how SQL names it, without the brackets of an array, and means is a type the reader knows.
	written, means string
	// row is the relation whose rows it holds, or 0.
	row uint32
}

type schemaTable struct{ schema, table string }

func (s schemaTable) String() string { return s.schema + "." + s.table }

const (
	viewReadsQuery = `
		SELECT n.nspname, c.relname, ` + "%s" + `,
			ARRAY(SELECT DISTINCT d.refobjid FROM pg_catalog.pg_rewrite w JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_rewrite'::regclass AND d.objid = w.oid
				-- The view's other rules read tables that its rows don't come from
				WHERE w.ev_class = c.oid AND w.ev_type = '1' AND d.refclassid = 'pg_catalog.pg_class'::regclass AND d.refobjid <> c.oid),
			ARRAY(SELECT DISTINCT d.refobjid FROM pg_catalog.pg_rewrite w JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_rewrite'::regclass AND d.objid = w.oid
				WHERE w.ev_class = c.oid AND w.ev_type = '1' AND d.refclassid = 'pg_catalog.pg_type'::regclass)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('v', 'm') AND n.nspname <> 'information_schema' AND (n.nspname !~ '^pg_' OR NOT $1)
		ORDER BY n.nspname, c.relname`

	readRelationsQuery = `
		SELECT c.oid, n.nspname, c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f', 'c') AND n.nspname <> 'information_schema' AND (n.nspname !~ '^pg_' OR NOT $1)`

	// A domain stands for the type it is made of and an array for its element. What is left is a type of PostgreSQL's own, a row, or something like an enum, which is read as text.
	readTypesQuery = `
		WITH RECURSIVE own AS (SELECT oid FROM pg_catalog.pg_namespace WHERE nspname = 'pg_catalog'), step AS (
			SELECT t.oid AS type, t.oid AS means, ''::text AS brackets FROM pg_catalog.pg_type t
			WHERE t.typnamespace NOT IN (SELECT oid FROM own)
				AND (EXISTS (SELECT 1 FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid WHERE a.atttypid = t.oid AND a.attnum > 0 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'c'))
					OR EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.refclassid = 'pg_catalog.pg_type'::regclass AND d.refobjid = t.oid AND d.classid = 'pg_catalog.pg_rewrite'::regclass))
			UNION ALL
			SELECT step.type, CASE WHEN t.typtype = 'd' THEN t.typbasetype ELSE t.typelem END, CASE WHEN t.typtype = 'd' THEN step.brackets ELSE '[]' END
			FROM step JOIN pg_catalog.pg_type t ON t.oid = step.means WHERE t.typtype = 'd' OR t.typcategory = 'A' AND t.typelem <> 0)
		SELECT step.type, ` + "%s" + `,
			CASE WHEN t.typnamespace IN (SELECT oid FROM own) OR t.typtype = 'c' THEN ` + "%s" + ` ELSE 'text' END || step.brackets,
			CASE WHEN t.typtype = 'c' THEN t.typrelid ELSE 0 END
		FROM step JOIN pg_catalog.pg_type t ON t.oid = step.means WHERE t.typtype <> 'd' AND NOT (t.typcategory = 'A' AND t.typelem <> 0)`

	typedColumnsQuery = `
		SELECT a.attrelid, a.attname, a.atttypid FROM pg_catalog.pg_attribute a
		JOIN pg_catalog.pg_class c ON c.oid = a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_type t ON t.oid = a.atttypid JOIN pg_catalog.pg_namespace tn ON tn.oid = t.typnamespace
		WHERE a.attnum > 0 AND NOT a.attisdropped AND tn.nspname <> 'pg_catalog'
			AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'c') AND n.nspname <> 'information_schema' AND (n.nspname !~ '^pg_' OR NOT $1)`
)

func fetchViewReads(ctx context.Context, pool *pgxpool.Pool, leaveOutSystem bool) (*viewReads, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	r := &viewReads{relations: map[uint32]*readRelation{}, types: map[uint32]readType{}}

	var v viewRead
	var definition *string
	err := eachRow(ctx, pool, fmt.Sprintf(viewReadsQuery, inFull(`pg_catalog.pg_get_viewdef(c.oid)`)), []any{leaveOutSystem},
		[]any{&v.name.schema, &v.name.table, &definition, &v.relations, &v.types}, func() {
			// A view dropped after the query began has no definition.
			if definition != nil {
				v.sql = *definition
				r.views = append(r.views, v)
			}
			v = viewRead{}
		})
	if err != nil {
		return nil, fmt.Errorf("querying the views' dependencies: %w", err)
	}

	var relation, columnType, row uint32
	var name schemaTable
	err = eachRow(ctx, pool, readRelationsQuery, []any{leaveOutSystem}, []any{&relation, &name.schema, &name.table}, func() {
		r.relations[relation] = &readRelation{name: name}
	})
	if err != nil {
		return nil, fmt.Errorf("querying the relations: %w", err)
	}

	var written, means *string
	err = eachRow(ctx, pool, fmt.Sprintf(readTypesQuery, inFull(`pg_catalog.format_type(step.type, NULL)`), inFull(`pg_catalog.format_type(step.means, NULL)`)), nil,
		[]any{&columnType, &written, &means, &row}, func() {
			if written != nil && means != nil {
				r.types[columnType] = readType{written: strings.TrimSuffix(*written, "[]"), means: *means, row: row}
			}
		})
	if err != nil {
		return nil, fmt.Errorf("querying the types: %w", err)
	}

	var column string
	err = eachRow(ctx, pool, typedColumnsQuery, []any{leaveOutSystem}, []any{&relation, &column, &columnType}, func() {
		on, of := r.relations[relation], r.types[columnType]
		if on == nil || of.means == "" {
			return
		}
		if on.source.Columns == nil {
			on.source.Columns = map[string]string{}
		}
		on.source.Columns[column] = of.means
		if of.row != 0 {
			on.rows = append(on.rows, of.row)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("querying the columns with types of the database's own: %w", err)
	}
	return r, nil
}

func eachRow(ctx context.Context, pool *pgxpool.Pool, query string, args, into []any, each func()) error {
	rows, err := readCatalog(ctx, pool, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(into...); err != nil {
			return err
		}
		each()
	}
	return rows.Err()
}

// describe gives every relation the views read its MRN and its columns, from the assets by schema and name or else from the database. A foreign table or a composite type is no asset, but the reader must know it, or it takes one of the same name instead.
func (r *viewReads) describe(ctx context.Context, pool *pgxpool.Pool, dbName string, assets map[schemaTable]sqllineage.ExtractSource) error {
	others := map[uint32]map[string]string{}
	described := map[uint32]bool{}
	for _, v := range r.views {
		for _, id := range r.around(v) {
			if described[id] {
				continue
			}
			described[id] = true
			relation := r.relations[id]
			relation.source.Database, relation.source.Schema, relation.source.Table = dbName, relation.name.schema, relation.name.table
			asset := assets[relation.name]
			relation.source.MRN = asset.MRN
			relation.add(asset.Columns)
			// An asset has no columns when they could not be read before or are not wanted. Without them the reader would lose the links to it.
			if len(asset.Columns) == 0 {
				others[id] = map[string]string{}
			}
		}
	}
	if len(others) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var relation uint32
	var column string
	var columnType *string
	err := eachRow(ctx, pool, `SELECT a.attrelid, a.attname, `+inFull(`pg_catalog.format_type(a.atttypid, NULL)`)+` FROM pg_catalog.pg_attribute a
		WHERE a.attrelid = ANY ($1::oid[]) AND a.attnum > 0 AND NOT a.attisdropped`, []any{slices.Collect(maps.Keys(others))}, []any{&relation, &column, &columnType}, func() {
		if columnType != nil {
			others[relation][column] = *columnType
		}
	})
	if err != nil {
		return fmt.Errorf("querying the columns of what the views read and is no asset: %w", err)
	}
	for id, columns := range others {
		r.relations[id].add(columns)
	}
	return nil
}

// add keeps the types that were given before, which are those the reader wouldn't know.
func (r *readRelation) add(columns map[string]string) {
	if r.source.Columns == nil {
		r.source.Columns = map[string]string{}
	}
	for name, columnType := range columns {
		if _, ok := r.source.Columns[name]; !ok {
			r.source.Columns[name] = columnType
		}
	}
}

// around gives the relations a view reads, those whose rows it names as a type, and those whose rows their columns hold in turn.
func (r *viewReads) around(v viewRead) []uint32 {
	next := slices.Clone(v.relations)
	for _, id := range v.types {
		next = append(next, r.types[id].row)
	}
	var found []uint32
	taken := map[uint32]bool{}
	for ; len(next) > 0; next = next[1:] {
		id := next[0]
		if taken[id] || r.relations[id] == nil {
			continue
		}
		taken[id] = true
		found = append(found, id)
		next = append(next, r.relations[id].rows...)
	}
	return found
}

// lineage gives the columns the view takes from each asset it reads, by MRN. With an error it has none.
func (r *viewReads) lineage(ctx context.Context, dbName string, v viewRead) (map[string][]pluginsdk.ColumnEdge, error) {
	var extractor sqllineage.Extractor
	result, err := extractor.Extract(ctx, sqllineage.ExtractRequest{
		SQL:             r.readable(v),
		Dialect:         "postgres",
		DefaultDatabase: dbName,
		DefaultSchema:   v.name.schema,
		Sources:         r.sources(v),
	})
	if err != nil {
		return nil, err
	}
	columns := r.linkable(v)
	for mrn, edges := range result {
		if known, ok := columns[mrn]; ok {
			result[mrn] = withKnownColumns(edges, known)
		} else {
			delete(result, mrn)
		}
	}
	return result, nil
}

func (r *viewReads) sources(v viewRead) []sqllineage.ExtractSource {
	ids := r.around(v)
	sources := make([]sqllineage.ExtractSource, 0, len(ids))
	for _, id := range ids {
		sources = append(sources, r.relations[id].source)
	}
	return sources
}

// linkable gives the columns of each asset the view reads, by MRN. Two tables whose names differ only in case share one.
func (r *viewReads) linkable(v viewRead) map[string]map[string]bool {
	found := map[string]map[string]bool{}
	for _, id := range v.relations {
		relation := r.relations[id]
		if relation == nil || relation.source.MRN == "" {
			continue
		}
		if found[relation.source.MRN] == nil {
			found[relation.source.MRN] = map[string]bool{}
		}
		for name := range relation.source.Columns {
			found[relation.source.MRN][name] = true
		}
	}
	return found
}

// readable is the view's SQL with the types the reader doesn't know written as ones it does.
func (r *viewReads) readable(v viewRead) string {
	sql := v.sql
	for _, id := range v.types {
		t := r.types[id]
		if t.written == "" || t.row != 0 {
			continue
		}
		means := t.means
		// The brackets of an array stand after the name in the SQL already.
		if element, ok := strings.CutSuffix(means, "[]"); ok && strings.Contains(sql, "::"+t.written+"[]") {
			means = element
		}
		sql = castTo(sql, t.written, means)
	}
	return sql
}

// castTo writes every cast to one type as a cast to another. PostgreSQL writes a cast as ::type, with what limits the type in brackets.
func castTo(sql, from, to string) string {
	var out strings.Builder
	for {
		before, after, found := strings.Cut(sql, "::"+from)
		out.WriteString(before)
		if !found {
			return out.String()
		}
		if after != "" && isNamePart(after[0]) {
			out.WriteString("::" + from)
		} else {
			if limit := strings.IndexByte(after, ')'); strings.HasPrefix(after, "(") && limit > 0 {
				after = after[limit+1:]
			}
			out.WriteString("::" + to)
		}
		sql = after
	}
}

func isNamePart(c byte) bool {
	return c == '_' || c == '$' || c == '"' || c == '.' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// withKnownColumns leaves out the source columns that the table doesn't have, which the reader makes up when it can't follow an expression.
func withKnownColumns(edges []pluginsdk.ColumnEdge, known map[string]bool) []pluginsdk.ColumnEdge {
	if len(known) == 0 {
		return edges
	}
	var kept []pluginsdk.ColumnEdge
	for _, e := range edges {
		e.FromColumns = slices.DeleteFunc(slices.Clone(e.FromColumns), func(name string) bool { return !known[name] })
		if len(e.FromColumns) > 0 {
			kept = append(kept, e)
		}
	}
	return kept
}
