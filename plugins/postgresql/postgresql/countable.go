package postgresql

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// parts are what PostgreSQL evaluates expressions of when it plans a statement on the table rel: its partition key, indexes, checks, statistics and policies, or the query of a view. Each stands as pg_depend has it.
const parts = `(
	SELECT 'pg_catalog.pg_class'::regclass AS kind, rel.oid AS part
	UNION ALL SELECT 'pg_catalog.pg_class'::regclass, indexrelid FROM pg_catalog.pg_index WHERE indrelid = rel.oid
	UNION ALL SELECT 'pg_catalog.pg_constraint'::regclass, k.oid FROM pg_catalog.pg_constraint k WHERE k.conrelid = rel.oid AND k.contype = 'c'
	UNION ALL SELECT 'pg_catalog.pg_statistic_ext'::regclass, s.oid FROM pg_catalog.pg_statistic_ext s WHERE s.stxrelid = rel.oid
	UNION ALL SELECT 'pg_catalog.pg_policy'::regclass, p.oid FROM pg_catalog.pg_policy p JOIN pg_catalog.pg_class c ON c.oid = p.polrelid
		WHERE p.polrelid = rel.oid AND c.relrowsecurity
			AND (pg_catalog.row_security_active(c.oid) OR EXISTS (SELECT FROM named JOIN pg_catalog.pg_class v ON v.oid = named.oid WHERE v.relkind = 'v'))
	UNION ALL SELECT 'pg_catalog.pg_rewrite'::regclass, r.oid FROM pg_catalog.pg_rewrite r JOIN pg_catalog.pg_class c ON c.oid = r.ev_class
		WHERE r.ev_class = rel.oid AND c.relkind = 'v'
) AS parts`

// countable reports whether everything that runs when a statement of Marmot's own is planned came with PostgreSQL or an extension. A function somebody made would run with the rights of Marmot's login for a count that nobody asked for. A person's own statement isn't asked about. The statement is only parsed for this, which locks the tables it names until the transaction ends and evaluates nothing. It is for a transaction that has ownNames.
func countable(ctx context.Context, outer pgx.Tx, statement string) (bool, error) {
	if _, err := outer.Conn().PgConn().Prepare(ctx, "", statement, nil); err != nil {
		return false, err
	}
	// The locks on the catalog's tables and the settings go with this one, since readNamed takes every lock for the statement's
	tx, err := outer.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("reading what a count would run: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// The planner takes these for costly statements, though they find a few rows by index, and would compile them or read whole tables. PostgreSQL 10 has no jit.
	if _, err := tx.Exec(ctx, `SELECT pg_catalog.set_config(name, 'off', true) FROM pg_catalog.unnest(ARRAY['enable_seqscan', 'jit']) AS name WHERE pg_catalog.current_setting(name, true) IS NOT NULL`); err != nil {
		return false, fmt.Errorf("reading what a count would run: %w", err)
	}
	// Most databases have no such function in any table, which is quicker to tell than what one table uses
	var somewhere bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM pg_catalog.pg_depend d
			WHERE d.refclassid IN ('pg_catalog.pg_proc'::regclass, 'pg_catalog.pg_operator'::regclass) AND d.refobjid >= 16384::oid
			AND d.classid IN ('pg_catalog.pg_class'::regclass, 'pg_catalog.pg_constraint'::regclass, 'pg_catalog.pg_statistic_ext'::regclass, 'pg_catalog.pg_policy'::regclass, 'pg_catalog.pg_rewrite'::regclass)
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend e WHERE e.classid = d.refclassid AND e.objid = d.refobjid AND e.deptype = 'e'))`).Scan(&somewhere)
	if err != nil {
		return false, fmt.Errorf("reading what a count would run: %w", err)
	}
	if !somewhere {
		return true, nil
	}
	rows, err := tx.Query(ctx, `
		WITH RECURSIVE named AS (
			SELECT DISTINCT relation::oid AS oid FROM pg_catalog.pg_locks WHERE locktype = 'relation' AND pid = pg_catalog.pg_backend_pid() AND relation >= 16384::oid
		), rel AS (
			SELECT oid FROM named
			UNION
			SELECT further.oid FROM rel CROSS JOIN LATERAL (
				SELECT inhrelid AS oid FROM pg_catalog.pg_inherits WHERE inhparent = rel.oid
				UNION ALL
				SELECT d.refobjid FROM `+parts+` JOIN pg_catalog.pg_depend d ON d.classid = parts.kind AND d.objid = parts.part
				WHERE parts.kind IN ('pg_catalog.pg_policy'::regclass, 'pg_catalog.pg_rewrite'::regclass) AND d.refclassid = 'pg_catalog.pg_class'::regclass
			) AS further
		), used AS (
			SELECT DISTINCT d.refclassid, d.refobjid FROM rel CROSS JOIN LATERAL `+parts+` JOIN pg_catalog.pg_depend d ON d.classid = parts.kind AND d.objid = parts.part
			WHERE d.refclassid IN ('pg_catalog.pg_proc'::regclass, 'pg_catalog.pg_operator'::regclass) AND d.refobjid >= 16384::oid
		)
		SELECT COALESCE(p.proname, o.oprname)::text FROM used
		LEFT JOIN pg_catalog.pg_proc p ON used.refclassid = 'pg_catalog.pg_proc'::regclass AND p.oid = used.refobjid
		LEFT JOIN pg_catalog.pg_operator o ON used.refclassid = 'pg_catalog.pg_operator'::regclass AND o.oid = used.refobjid
		WHERE NOT EXISTS (SELECT FROM pg_catalog.pg_depend e WHERE e.classid = used.refclassid AND e.objid = used.refobjid AND e.deptype = 'e')`)
	if err != nil {
		return false, fmt.Errorf("reading what a count would run: %w", err)
	}
	made, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("reading what a count would run: %w", err)
	}
	if len(made) > 0 {
		log.Info().Strs("functions", made).Msg("Marmot does not count a table whose policies, indexes or checks use functions somebody made")
	}
	return len(made) == 0, nil
}
