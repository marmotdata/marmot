package postgresql

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	// errNotCounted means that planning a count would run functions somebody made, or that Marmot's login sees only some of the rows.
	errNotCounted = errors.New("the table is not counted: it has row security, or planning it runs functions somebody made")
	// errChanging has the code with which the server leaves the table for the next run.
	errChanging = status.Error(codes.Aborted, "somebody is changing the table")
)

// counted are the tables the statement names, which it holds locks on, and those below them.
const counted = `WITH RECURSIVE named AS (
		SELECT DISTINCT relation::oid AS oid FROM pg_catalog.pg_locks WHERE locktype = 'relation' AND pid = pg_catalog.pg_backend_pid() AND relation >= 16384::oid
	), rel AS (
		SELECT oid FROM named UNION SELECT i.inhrelid FROM rel JOIN pg_catalog.pg_inherits i ON i.inhparent = rel.oid
	)`

// attached says which tables there are and what they have by way of indexes, constraints and statistics. It is another once one of them gets any.
const attached = `(SELECT pg_catalog.concat_ws(' ', pg_catalog.count(*), pg_catalog.sum(rel.oid::bigint),
		(SELECT pg_catalog.sum(indexrelid::bigint) FROM pg_catalog.pg_index JOIN rel ON rel.oid = indrelid),
		(SELECT pg_catalog.sum(k.oid::bigint) FROM pg_catalog.pg_constraint k JOIN rel ON rel.oid = k.conrelid),
		(SELECT pg_catalog.sum(s.oid::bigint) FROM pg_catalog.pg_statistic_ext s JOIN rel ON rel.oid = s.stxrelid)) FROM rel)`

// notCounted is where in beforeCounting something speaks against the count. Any other that fails means a change.
const notCounted = 3

// beforeCounting are the statements that stop a count. A check turns what it finds into a number, which fails with the finding in the error, so that PostgreSQL itself goes no further. The long one comes first, and the last two see whether anybody changed the tables since: one who isn't done yet holds a lock, and what the others made shows.
//
// PostgreSQL evaluates expressions of a table when it plans a statement on it: those of its partition key, indexes, checks and statistics. In a policy even PostgreSQL's own functions can call one somebody made, and a view may have anything in it.
var beforeCounting = []string{
	`SAVEPOINT before_counting`,
	// The planner takes the next statements for costly ones, though they find a few rows by index, and would compile them or read whole tables. PostgreSQL 10 has no jit.
	`SELECT pg_catalog.set_config(name, 'off', true) FROM pg_catalog.unnest(ARRAY['enable_seqscan', 'enable_hashjoin', 'enable_mergejoin', 'jit']) AS name WHERE pg_catalog.current_setting(name, true) IS NOT NULL`,
	counted + ` SELECT pg_catalog.set_config('marmot.attached', ` + attached + `, true)`,
	counted + `, used AS (
		SELECT DISTINCT d.refclassid, d.refobjid FROM rel CROSS JOIN LATERAL (
			SELECT 'pg_catalog.pg_class'::regclass AS kind, rel.oid AS part
			UNION ALL SELECT 'pg_catalog.pg_class'::regclass, indexrelid FROM pg_catalog.pg_index WHERE indrelid = rel.oid
			UNION ALL SELECT 'pg_catalog.pg_constraint'::regclass, k.oid FROM pg_catalog.pg_constraint k WHERE k.conrelid = rel.oid AND k.contype = 'c'
			UNION ALL SELECT 'pg_catalog.pg_statistic_ext'::regclass, s.oid FROM pg_catalog.pg_statistic_ext s WHERE s.stxrelid = rel.oid
		) parts JOIN pg_catalog.pg_depend d ON d.classid = parts.kind AND d.objid = parts.part
		WHERE d.refclassid IN ('pg_catalog.pg_proc'::regclass, 'pg_catalog.pg_operator'::regclass) AND d.refobjid >= 16384::oid
	)
	SELECT ('not counted: ' || pg_catalog.string_agg(what, ', '))::int FROM (
		SELECT 'the view or row security of ' || c.relname FROM named JOIN pg_catalog.pg_class c ON c.oid = named.oid WHERE c.relkind = 'v' OR pg_catalog.row_security_active(c.oid)
		UNION ALL SELECT 'the function ' || p.proname FROM used JOIN pg_catalog.pg_proc p ON p.oid = used.refobjid
			WHERE used.refclassid = 'pg_catalog.pg_proc'::regclass AND NOT (` + ofAnExtension("pg_catalog.pg_proc", "p.oid", "p.proowner") + `)
		UNION ALL SELECT 'the operator ' || o.oprname FROM used JOIN pg_catalog.pg_operator o ON o.oid = used.refobjid
			WHERE used.refclassid = 'pg_catalog.pg_operator'::regclass AND NOT (` + ofAnExtension("pg_catalog.pg_operator", "o.oid", "o.oprowner") + `)
	) AS found(what)`,
	counted + `
	SELECT ('changing: ' || pg_catalog.string_agg(DISTINCT l.relation::regclass::text, ', '))::int
	FROM pg_catalog.pg_locks l JOIN rel ON rel.oid = l.relation
	WHERE l.locktype = 'relation' AND l.pid <> pg_catalog.pg_backend_pid() AND l.mode NOT IN ('AccessShareLock', 'RowShareLock', 'RowExclusiveLock')
		AND l.database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database())`,
	counted + ` SELECT CASE WHEN pg_catalog.current_setting('marmot.attached') <> ` + attached + ` THEN ('changed: ' || pg_catalog.current_setting('marmot.attached'))::int END`,
	// The locks on the catalog's tables go with the savepoint, since readNamed takes every lock for the statement's
	`ROLLBACK TO SAVEPOINT before_counting`,
}

// ofAnExtension is a condition for what an extension brought. A login that makes an extension owns it and can add functions of its own to it, while those in the extension's script belong to a superuser whoever makes it.
func ofAnExtension(catalog, oid, owner string) string {
	return `EXISTS (SELECT FROM pg_catalog.pg_depend x WHERE x.classid = '` + catalog + `'::regclass AND x.objid = ` + oid + ` AND x.deptype = 'e') AND ` + ofASuperuser(owner)
}

func ofASuperuser(owner string) string {
	return owner + ` IN (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolsuper)`
}

// countRows runs a statement of Marmot's own, or its EXPLAIN, unless that would run a function somebody made: it would have the rights of Marmot's login, for a count that nobody asked for. A person's own statement doesn't come here. The checks and run go to PostgreSQL together, so that next to no time is left to change the table between them. The statement is parsed before them, which locks the tables it names until the transaction ends and evaluates nothing. It is for a transaction that has ownNames.
func countRows(ctx context.Context, tx pgx.Tx, statement, run string) (pgx.Rows, error) {
	conn := tx.Conn().PgConn()
	if _, err := conn.Prepare(ctx, "", statement, nil); err != nil {
		return nil, err
	}
	batch := &pgconn.Batch{}
	for _, sql := range append(beforeCounting[:len(beforeCounting):len(beforeCounting)], run) {
		batch.ExecParams(sql, nil, nil, nil, nil)
	}
	results := conn.ExecBatch(ctx, batch)
	for i := range beforeCounting {
		if results.NextResult() {
			if _, err := results.ResultReader().Close(); err == nil {
				continue
			}
		}
		err := results.Close()
		var found *pgconn.PgError
		if errors.As(err, &found) && found.Code == "22P02" {
			log.Info().Str("found", found.Message).Msg("Marmot does not count a table")
			if i == notCounted {
				return nil, errNotCounted
			}
			return nil, errChanging
		}
		return nil, err
	}
	if !results.NextResult() {
		return nil, results.Close()
	}
	return &lastRows{Rows: pgx.RowsFromResultReader(tx.Conn().TypeMap(), results.ResultReader()), results: results}, nil
}

// lastRows are the rows of the last statement of a batch, with which the batch ends too.
type lastRows struct {
	pgx.Rows
	results *pgconn.MultiResultReader
}

func (r *lastRows) Close() {
	r.Rows.Close()
	_ = r.results.Close()
}
