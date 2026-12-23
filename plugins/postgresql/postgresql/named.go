package postgresql

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// namedTable is something a statement can read rows from, with whether discovery catalogues it as a view.
type namedTable struct {
	relation
	view bool
}

// named is what a statement could read, whatever its plan says. PostgreSQL leaves out of a plan the tables it can tell will give no rows, and what it can tell may be different by the time the statement runs.
type named struct {
	tables []namedTable
	// opaque are the functions the statement or a view in it calls that may read more.
	opaque []string
}

// readNamed lists what the statement just planned in this transaction could read. PostgreSQL locks every relation a statement or a view in it names before it works out which of them it needs, and keeps the locks until the transaction ends, so nothing else may be asked of a table before this.
func readNamed(ctx context.Context, tx pgx.Tx, statement string) (*named, error) {
	var locked []uint32
	rows, err := tx.Query(ctx, `SELECT relation::oid FROM pg_catalog.pg_locks WHERE locktype = 'relation' AND pid = pg_catalog.pg_backend_pid()`)
	if err == nil {
		locked, err = pgx.CollectRows(rows, pgx.RowTo[uint32])
	}
	if err != nil {
		return nil, fmt.Errorf("reading what the statement names: %w", err)
	}

	// A partition or a child table is locked only when the plan needs it, so all of them are looked up. A partitioned table has no rows of its own, and TimescaleDB's chunks are the rows of a table that is named already.
	rows, err = tx.Query(ctx, `
		WITH RECURSIVE tree AS (
			SELECT unnest($1::oid[]) AS oid
			UNION
			SELECT i.inhrelid FROM tree JOIN pg_catalog.pg_inherits i ON i.inhparent = tree.oid
		)
		SELECT n.nspname, c.relname, c.relkind::text, CASE WHEN c.relkind = 'v' THEN pg_catalog.pg_get_viewdef(c.oid) ELSE '' END
		FROM tree
		JOIN pg_catalog.pg_class c ON c.oid = tree.oid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE (c.relkind IN ('r', 'm', 'f', 'S', 'v') OR c.relkind = 'p' AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits i WHERE i.inhparent = c.oid))
			AND (n.nspname <> '_timescaledb_internal' OR c.oid = ANY ($1::oid[]))
			AND c.oid <> 'pg_catalog.pg_locks'::regclass
		ORDER BY 1, 2`, locked)
	if err != nil {
		return nil, fmt.Errorf("reading what the statement names: %w", err)
	}
	defer rows.Close()
	out := &named{}
	texts := []string{statement}
	for rows.Next() {
		var t namedTable
		var kind, definition string
		if err := rows.Scan(&t.schema, &t.name, &kind, &definition); err != nil {
			return nil, fmt.Errorf("reading what the statement names: %w", err)
		}
		if kind == "v" {
			texts = append(texts, definition)
			continue
		}
		t.view = kind == "m"
		out.tables = append(out.tables, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading what the statement names: %w", err)
	}

	var unknown, safe, every []string
	for _, text := range texts {
		for _, name := range anyName.FindAllString(text, -1) {
			every = append(every, plainName(name))
		}
		u, s, ok := calledNames(text)
		if !ok {
			out.opaque = append(out.opaque, "<unreadable name>")
		}
		unknown, safe = append(unknown, u...), append(safe, s...)
	}
	// Many of these are keywords and aliases, which only the catalog can tell from functions. A function someone made can share the name of a safe one, and one that takes a whole row can be written like a column of it.
	rows, err = tx.Query(ctx, `
		SELECT DISTINCT p.proname::text
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE p.proname = ANY ($1::text[]) AND NOT (n.nspname = 'pg_catalog' AND p.provolatile = 'i')
			OR p.proname = ANY ($2::text[]) AND n.nspname <> 'pg_catalog' AND pg_catalog.pg_function_is_visible(p.oid)
				AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
			OR p.proname = ANY ($3::text[]) AND n.nspname <> 'pg_catalog' AND p.pronargs - p.pronargdefaults <= 1
				AND EXISTS (SELECT FROM pg_catalog.pg_type a WHERE a.oid = p.proargtypes[0] AND a.typtype IN ('c', 'p'))`, unknown, safe, every)
	if err != nil {
		return nil, fmt.Errorf("reading which functions the statement calls: %w", err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading which functions the statement calls: %w", err)
	}
	out.opaque = append(out.opaque, functions...)
	return out, nil
}

const writtenName = `(?:"(?:[^"]|"")+"|[\pL_][\pL\pN_$]*)`

var (
	// writtenCall is a call as a person writes one, with the whole of its name.
	writtenCall = regexp.MustCompile(`(` + writtenName + `(?:\s*\.\s*` + writtenName + `)*)\s*\(`)
	anyName     = regexp.MustCompile(writtenName)
	// hardToSplit is what makes it uncertain where a string or a comment ends.
	hardToSplit = regexp.MustCompile(`\$[\pL\pN_]*\$|\\|--|/\*`)
)

// calledNames returns the last part of each name in a statement that may be a call, with those of functions known to be safe apart. Where strings and comments cannot be told from the rest, every name in it is unknown. It reports false for a name written in code points.
func calledNames(statement string) (unknown, safe []string, ok bool) {
	if strings.Contains(strings.ToLower(statement), `u&"`) {
		return nil, nil, false
	}
	stripped, closed := stripLiterals(statement)
	split := closed && !hardToSplit.MatchString(statement)
	var found []string
	if split {
		for _, m := range writtenCall.FindAllStringSubmatch(stripped, -1) {
			found = append(found, m[1])
		}
	} else {
		found = anyName.FindAllString(statement, -1)
	}
	for _, name := range found {
		parts := anyName.FindAllString(name, -1)
		last := plainName(parts[len(parts)-1])
		if split && isSafeFunction(strings.Join(parts, ".")) || !split && safeFunctions[last] {
			safe = append(safe, last)
		} else {
			unknown = append(unknown, last)
		}
	}
	return unknown, safe, true
}

// plainName is a name as the catalog has it.
func plainName(name string) string {
	if quoted, is := strings.CutPrefix(name, `"`); is {
		return strings.ReplaceAll(strings.TrimSuffix(quoted, `"`), `""`, `"`)
	}
	return strings.ToLower(name)
}
