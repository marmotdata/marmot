package postgresql

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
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

// readNamed lists what the statement just planned in this transaction could read. PostgreSQL locks every relation a statement or a view in it names before it works out which of them it needs, and keeps the locks until the transaction ends, so nothing else may be asked of a table before this. The statements that show a definition come with ownNames after them where they gave one.
func readNamed(ctx context.Context, tx pgx.Tx, statement string) (*named, error) {
	if err := useOwnNames(ctx, tx); err != nil {
		return nil, err
	}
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
			(SELECT pg_catalog.unnest($1::oid[]) AS oid UNION SELECT oid FROM pg_catalog.pg_class WHERE reltoastrelid = ANY ($1::oid[]))
			UNION
			SELECT i.inhrelid FROM tree JOIN pg_catalog.pg_inherits i ON i.inhparent = tree.oid
		)
		SELECT n.nspname, c.relname, c.relkind::text, CASE WHEN c.relkind = 'v' THEN `+shown(`pg_catalog.pg_get_viewdef(c.oid)`)+` ELSE '' END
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

	if len(texts) > 1 {
		if _, err := tx.Exec(ctx, ownNames); err != nil {
			return nil, fmt.Errorf("reading what the statement names: %w", err)
		}
	}

	// A policy decides by its own expressions which rows of its table show. In a view it holds for the view's owner, whoever asks.
	rows, err = tx.Query(ctx, `
		SELECT `+shown(`pg_catalog.concat_ws(' ', pg_catalog.pg_get_expr(polqual, polrelid), pg_catalog.pg_get_expr(polwithcheck, polrelid))`)+`
		FROM pg_catalog.pg_policy JOIN pg_catalog.pg_class c ON c.oid = polrelid
		WHERE polrelid = ANY ($1::oid[]) AND c.relrowsecurity
			AND (pg_catalog.row_security_active(polrelid) OR EXISTS (SELECT FROM pg_catalog.pg_class v WHERE v.oid = ANY ($1::oid[]) AND v.relkind = 'v'))`, locked)
	if err != nil {
		return nil, fmt.Errorf("reading the policies of the tables: %w", err)
	}
	policies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading the policies of the tables: %w", err)
	}
	if len(policies) > 0 {
		if _, err := tx.Exec(ctx, ownNames); err != nil {
			return nil, fmt.Errorf("reading the policies of the tables: %w", err)
		}
	}
	texts = append(texts, policies...)

	var conforming bool
	if err := tx.QueryRow(ctx, `SELECT pg_catalog.current_setting('standard_conforming_strings') = 'on'`).Scan(&conforming); err != nil {
		return nil, fmt.Errorf("reading how strings are written: %w", err)
	}
	var unknown, safe, every, dotted, codes []string
	add := func(texts []string) {
		for _, text := range texts {
			code, ok := withoutStrings(text, conforming)
			e, u, s, named := namesIn(code)
			if !ok || !named {
				out.opaque = append(out.opaque, "<unreadable text>")
			}
			codes = append(codes, code)
			every, unknown, safe = append(every, e...), append(unknown, u...), append(safe, s...)
		}
	}
	add(texts)
	// Only what a person writes can call a function as if it were a column. PostgreSQL stores a view, a policy or a check with the call written out.
	for _, m := range afterDot.FindAllStringSubmatch(codes[0], -1) {
		if stored, ok := storedAs(m[1]); ok {
			dotted = append(dotted, stored...)
		}
	}

	// A domain runs its checks on every value of it, and those are read like the statement. One that uses something else someone made is not followed further.
	rows, err = tx.Query(ctx, `WITH RECURSIVE `+usedTypes+`
		SELECT `+shown(`pg_catalog.pg_get_constraintdef(k.oid)`)+`, EXISTS (
			SELECT FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_constraint'::regclass AND d.objid = k.oid AND d.refobjid >= 16384 AND d.refobjid <> k.contypid)
		FROM pg_catalog.pg_constraint k WHERE k.contypid IN (SELECT oid FROM used)`, every, locked)
	if err != nil {
		return nil, fmt.Errorf("reading the checks of the domains: %w", err)
	}
	var checks []string
	var check string
	var further bool
	_, err = pgx.ForEachRow(rows, []any{&check, &further}, func() error {
		checks = append(checks, check)
		if further {
			out.opaque = append(out.opaque, check)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading the checks of the domains: %w", err)
	}
	if len(checks) > 0 {
		if _, err := tx.Exec(ctx, ownNames); err != nil {
			return nil, fmt.Errorf("reading the checks of the domains: %w", err)
		}
	}
	add(checks)

	// Operators, casts, sorting and ranges run functions that no name in a statement gives away. LIKE, IN, BETWEEN, DISTINCT and a join on columns of one name run operators that it does not show either. So whatever someone made for a type the statement can meet counts as run. Any other operator counts when its sign is written, whatever its types. Types below 16384 came with PostgreSQL, and it makes the constructors of a range itself, in its internal language, 12. An extension is trusted when it says a function works on its arguments alone; those of pg_trgm only read a setting as well. Sorting and grouping use the classes of btree and hash, 403 and 405, and an extension's other classes serve its own indexes.
	rows, err = tx.Query(ctx, `
		WITH RECURSIVE `+usedTypes+`, made AS (
			SELECT p.oid, p.proname::text AS name FROM pg_catalog.pg_proc p
			WHERE p.pronamespace <> 'pg_catalog'::regnamespace AND NOT (p.prolang = 12 AND p.prosrc ~ '^(multi)?range_constructor') AND NOT EXISTS (
				SELECT FROM pg_catalog.pg_depend d JOIN pg_catalog.pg_extension e ON e.oid = d.refobjid
				WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e' AND (p.provolatile = 'i' OR e.extname = 'pg_trgm'))
		), hidden AS (
			SELECT oprcode::oid AS oid, oprleft AS one, oprright AS other, false AS written FROM pg_catalog.pg_operator
			WHERE oprname IN ('=', '<>', '<', '>', '<=', '>=', '~', '!~', '~~', '!~~', '~~*', '!~~*')
			UNION ALL SELECT oprcode::oid, oprleft, oprright, true FROM pg_catalog.pg_operator
			WHERE pg_catalog.strpos($3, oprname) > 0 AND oprname NOT IN ('=', '<>', '<', '>', '<=', '>=', '~', '!~', '~~', '!~~', '~~*', '!~~*')
			UNION ALL SELECT castfunc, castsource, casttarget, false FROM pg_catalog.pg_cast
			UNION ALL SELECT o.oprcode::oid, a.amoplefttype, a.amoprighttype, false FROM pg_catalog.pg_amop a JOIN pg_catalog.pg_operator o ON o.oid = a.amopopr WHERE a.amopmethod IN (403, 405)
			UNION ALL SELECT amproc::oid, amproclefttype, amprocrighttype, false FROM pg_catalog.pg_amproc JOIN pg_catalog.pg_opfamily f ON f.oid = amprocfamily
				WHERE f.opfmethod IN (403, 405) OR NOT EXISTS (SELECT FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = amproc AND d.deptype = 'e')
			UNION ALL SELECT pg_catalog.unnest(ARRAY[rngcanonical::oid, rngsubdiff::oid]), rngtypid, rngtypid, false FROM pg_catalog.pg_range
		)
		SELECT DISTINCT made.name FROM made JOIN hidden USING (oid)
		WHERE greatest(one, other) < 16384 OR written OR EXISTS (SELECT FROM used WHERE used.oid >= 16384 AND used.oid IN (one, other))`, every, locked, strings.Join(codes, " "))
	if err != nil {
		return nil, fmt.Errorf("reading which functions run without a call: %w", err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading which functions run without a call: %w", err)
	}
	out.opaque = append(out.opaque, unseen...)

	// Many of these are keywords and aliases, which only the catalog can tell from functions. A function someone made can share the name of a safe one, and any that takes one argument can be written like a column.
	rows, err = tx.Query(ctx, `
		SELECT DISTINCT p.proname::text
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE p.proname = ANY ($1::text[]) AND NOT (n.nspname = 'pg_catalog' AND p.provolatile = 'i')
			OR p.proname = ANY ($2::text[]) AND n.nspname <> 'pg_catalog' AND `+visible(`pg_catalog.pg_function_is_visible(p.oid)`)+`
				AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
			OR p.proname = ANY ($3::text[]) AND p.pronargs > 0 AND p.pronargs - p.pronargdefaults <= 1 AND p.proargtypes[0] <> 'internal'::regtype
				AND NOT (n.nspname = 'pg_catalog' AND (p.provolatile = 'i' OR p.proname = ANY ($4::text[])))
				AND NOT (p.provolatile = 'i' AND EXISTS (SELECT FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'))`, unknown, safe, dotted, slices.Collect(maps.Keys(safeFunctions)))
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

// usedTypes lists the types a statement can meet: those it names, those of its tables' columns, those its functions return, those a value can turn into unasked and all that these are made of. A dropped column has 0 for its type, which would find every constraint that is of no domain.
const usedTypes = `used AS (
			(SELECT oid FROM pg_catalog.pg_type WHERE typname = ANY ($1::text[])
			UNION SELECT atttypid FROM pg_catalog.pg_attribute WHERE attrelid = ANY ($2::oid[]) AND NOT attisdropped
			UNION SELECT prorettype FROM pg_catalog.pg_proc WHERE proname = ANY ($1::text[])
			UNION SELECT casttarget FROM pg_catalog.pg_cast WHERE castcontext = 'i' AND castsource < 16384)
			UNION
			SELECT x.oid FROM used JOIN pg_catalog.pg_type t ON t.oid = used.oid
			CROSS JOIN LATERAL (
				SELECT pg_catalog.unnest(ARRAY[t.typarray, t.typelem, t.typbasetype]) AS oid
				UNION ALL SELECT a.atttypid FROM pg_catalog.pg_attribute a WHERE a.attrelid = t.typrelid AND t.typrelid <> 0
				UNION ALL SELECT r.rngsubtype FROM pg_catalog.pg_range r WHERE r.rngtypid = t.oid
				UNION ALL SELECT c.castsource FROM pg_catalog.pg_cast c JOIN pg_catalog.pg_range r ON r.rngtypid = c.castsource WHERE c.casttarget = t.oid
				UNION ALL SELECT c.casttarget FROM pg_catalog.pg_cast c WHERE c.castsource = t.oid AND c.castcontext = 'i'
			) x WHERE x.oid <> 0
		)`

// To PostgreSQL every character beyond ASCII is a letter.
const (
	bareName    = `[A-Za-z_\x{80}-\x{10FFFF}][A-Za-z0-9_$\x{80}-\x{10FFFF}]*`
	quotedName  = `"(?:[^"]|"")+"`
	writtenName = `(?:` + quotedName + `|` + bareName + `)`
)

var (
	// writtenCall is a call as a person writes one, with the whole of its name.
	writtenCall = regexp.MustCompile(`(` + writtenName + `(?:\s*\.\s*` + writtenName + `)*)\s*\(`)
	anyName     = regexp.MustCompile(writtenName)
	afterDot    = regexp.MustCompile(`\.\s*(` + writtenName + `)`)
	startsName  = regexp.MustCompile(`^` + bareName)
	startsQuote = regexp.MustCompile(`^` + quotedName)
	startsText  = regexp.MustCompile(`^'(?:[^']|'')*'`)
	// startsEscaped is a string in which a backslash escapes.
	startsEscaped = regexp.MustCompile(`^'(?:[^'\\]|''|\\[\s\S])*'`)
	startsDollar  = regexp.MustCompile(`^\$(?:[A-Za-z_\x{80}-\x{10FFFF}][A-Za-z0-9_\x{80}-\x{10FFFF}]*)?\$`)
	commentMark   = regexp.MustCompile(`/\*|\*/`)
)

// withoutStrings is a statement with its strings emptied and its comments gone. conforming says that a backslash means nothing in an ordinary string. It reports false when it cannot tell for certain where one ends, or when a name is written in code points.
func withoutStrings(statement string, conforming bool) (string, bool) {
	var out strings.Builder
	for rest := statement; rest != ""; {
		if name := startsName.FindString(rest); name != "" {
			rest = rest[len(name):]
			lower := strings.ToLower(name)
			if lower == "u" && strings.HasPrefix(rest, `&"`) {
				return "", false
			}
			if lower != "e" || !strings.HasPrefix(rest, "'") {
				out.WriteString(name)
				continue
			}
			text := startsEscaped.FindString(rest)
			rest = rest[len(text):]
			// A string on the next line goes on with this one, escapes and all
			after := strings.TrimSpace(rest)
			for strings.HasPrefix(after, "--") {
				after = strings.TrimSpace((after + "\n")[strings.IndexAny(after+"\n", "\r\n"):])
			}
			if text == "" || strings.HasPrefix(after, "'") {
				return "", false
			}
			out.WriteString(" '' ")
			continue
		}
		switch {
		case rest[0] == '\'':
			text := startsText.FindString(rest)
			if text == "" || !conforming && strings.Contains(text, `\`) {
				return "", false
			}
			out.WriteString(" '' ")
			rest = rest[len(text):]
		case rest[0] == '"':
			name := startsQuote.FindString(rest)
			if name == "" {
				return "", false
			}
			out.WriteString(name)
			rest = rest[len(name):]
		// Newer servers take a vertical tab as white space, which \s does not
		case rest[0] == '\v':
			out.WriteByte(' ')
			rest = rest[1:]
		case strings.HasPrefix(rest, "--"):
			end := strings.IndexAny(rest, "\r\n")
			if end < 0 {
				end = len(rest)
			}
			out.WriteByte(' ')
			rest = rest[end:]
		case strings.HasPrefix(rest, "/*"):
			depth, end := 0, 0
			for _, at := range commentMark.FindAllStringIndex(rest, -1) {
				if end = at[1]; rest[at[0]] == '/' {
					depth++
				} else {
					depth--
				}
				if depth == 0 {
					break
				}
			}
			if depth != 0 {
				return "", false
			}
			out.WriteByte(' ')
			rest = rest[end:]
		default:
			if tag := startsDollar.FindString(rest); tag != "" {
				end := strings.Index(rest[len(tag):], tag)
				if end < 0 {
					return "", false
				}
				out.WriteString(" '' ")
				rest = rest[2*len(tag)+end:]
				continue
			}
			out.WriteByte(rest[0])
			rest = rest[1:]
		}
	}
	return out.String(), true
}

// namesIn returns every name in a statement without its strings, and the last part of each that may be a call, with those of functions known to be safe apart. It reports false when one of them is uncertain.
func namesIn(code string) (every, unknown, safe []string, ok bool) {
	for _, name := range anyName.FindAllString(code, -1) {
		stored, ok := storedAs(name)
		if !ok {
			return nil, nil, nil, false
		}
		every = append(every, stored...)
	}
	for _, m := range writtenCall.FindAllStringSubmatch(code, -1) {
		parts := anyName.FindAllString(m[1], -1)
		last, _ := storedAs(parts[len(parts)-1])
		if isSafeFunction(strings.Join(parts, ".")) {
			safe = append(safe, last...)
		} else {
			unknown = append(unknown, last...)
		}
	}
	return every, unknown, safe, true
}

// storedAs is a written name as the catalog has it, in both ways where a server's encoding decides which capitals become small. PostgreSQL keeps 63 bytes of a name, and it reports false when it is uncertain which.
func storedAs(name string) ([]string, bool) {
	if rest, is := strings.CutPrefix(name, `"`); is {
		name = strings.ReplaceAll(strings.TrimSuffix(rest, `"`), `""`, `"`)
		kept, ok := cutShort(name)
		return []string{kept}, ok
	}
	ascii := strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, name)
	kept, ok := cutShort(ascii)
	return []string{kept, strings.ToLower(kept)}, ok
}

func cutShort(name string) (string, bool) {
	if len(name) <= 63 {
		return name, true
	}
	return name[:63], strings.IndexFunc(name, func(r rune) bool { return r > 127 }) < 0
}
