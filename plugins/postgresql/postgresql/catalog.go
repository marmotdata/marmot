package postgresql

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ownNames makes PostgreSQL look for every function, operator and type without a schema among its own, until the transaction ends. What a schema of the database holds, Marmot's statements name in full.
const ownNames = `SET LOCAL search_path = pg_catalog, pg_temp`

// useOwnNames does what ownNames does and keeps the search path the login has, for visible, and that path with PostgreSQL's own schema first, for shown.
func useOwnNames(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT CASE WHEN pg_catalog.set_config('marmot.search_path', pg_catalog.current_setting('search_path'), true) IS NOT NULL
		AND pg_catalog.set_config('marmot.shown_path', pg_catalog.regexp_replace(pg_catalog.current_setting('search_path'), '^(?=.)', 'pg_catalog, '), true) IS NOT NULL
		THEN pg_catalog.set_config('search_path', 'pg_catalog, pg_temp', true) END`)
	if err != nil {
		return fmt.Errorf("setting the search path: %w", err)
	}
	return nil
}

// shown wraps a definition that PostgreSQL writes out, such as a view's or a type's, so that it leaves out the schemas on the login's own search path. PostgreSQL's own schema is looked in first, since it reads its catalog with statements of its own to write some of them. By then the names in the statement itself are settled, and CASE keeps the order. A statement that follows in the same transaction needs ownNames again.
func shown(definition string) string { return onPath("marmot.shown_path", definition) }

// visible wraps a question about what a name means to the login, on exactly the search path it has. It goes the way shown does.
func visible(question string) string { return onPath("marmot.search_path", question) }

// inFull wraps a definition the way shown does, for a reader that must know which table is meant: every name but PostgreSQL's own carries its schema.
func inFull(definition string) string {
	return `CASE WHEN pg_catalog.set_config('search_path', 'pg_catalog, pg_temp', true) IS NOT NULL THEN ` + definition + ` END`
}

func onPath(setting, expression string) string {
	return `CASE WHEN pg_catalog.set_config('search_path', pg_catalog.current_setting('` + setting + `'), true) IS NOT NULL THEN ` + expression + ` END`
}

// readCatalog runs a statement Marmot wrote about the catalog. The setting lasts for a transaction and not for the session, since a connection pooler may give the session to someone else. Closing the rows, or reading the last one, ends the transaction.
func readCatalog(ctx context.Context, db interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}, query string, args ...any) (pgx.Rows, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("starting read-only transaction: %w", err)
	}
	r := &catalogRows{end: func() {
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(endCtx)
	}}
	if err = useOwnNames(ctx, tx); err == nil {
		r.Rows, err = tx.Query(ctx, query, args...)
	}
	if err != nil {
		r.end()
		return nil, err
	}
	return r, nil
}

// readOne is readCatalog for a statement that gives one value, or pgx.ErrNoRows.
func readOne[T any](ctx context.Context, pool *pgxpool.Pool, query string, args ...any) (T, error) {
	rows, err := readCatalog(ctx, pool, query, args...)
	if err != nil {
		var none T
		return none, err
	}
	return pgx.CollectOneRow(rows, pgx.RowTo[T])
}

type catalogRows struct {
	pgx.Rows
	end func()
}

func (r *catalogRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *catalogRows) Close() {
	r.Rows.Close()
	r.end()
}
