// Command join-finder runs the join finder against a Postgres database and writes what it finds as one JSON object a line, in the format the join scorer reads.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/joinfinder"
)

type counter struct {
	db         *pgxpool.Pool
	sql        joinfinder.Postgres
	timeout    time.Duration
	statements int
	failed     int
}

func (c *counter) ask(ctx context.Context, statement string, n int) ([]int64, error) {
	c.statements++
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	out := make([]int64, n)
	to := make([]any, n)
	for i := range out {
		to[i] = &out[i]
	}
	err := pgx.BeginTxFunc(ctx, c.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error { return tx.QueryRow(ctx, statement).Scan(to...) })
	if err != nil {
		c.failed++
		fmt.Fprintln(os.Stderr, "a count failed:", err)
	}
	return out, err
}

func (c *counter) Hold(ctx context.Context, t *joinfinder.Table, columns []string) (int64, []joinfinder.Held, error) {
	n, err := c.ask(ctx, c.sql.Hold(t, columns), 1+2*len(columns))
	if err != nil {
		return 0, nil, err
	}
	held := make([]joinfinder.Held, len(columns))
	for i := range held {
		held[i] = joinfinder.Held{Filled: n[1+2*i], Distinct: n[2+2*i]}
	}
	return n[0], held, nil
}

func (c *counter) Match(ctx context.Context, j joinfinder.Join, how joinfinder.Compare) (joinfinder.Match, error) {
	n, err := c.ask(ctx, c.sql.Match(j, how), 9)
	return joinfinder.Match{Rows: n[0], RowsFound: n[1], Values: n[2], ValuesFound: n[3], Run: n[4], Of: n[5], Past: n[6], Between: n[7], Holes: n[8]}, err
}

func main() {
	all := flag.Bool("all", false, "also write the joins that were dropped or not checked")
	flag.Parse()
	if err := run(context.Background(), os.Getenv("JOIN_FINDER_DSN"), *all); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dsn string, all bool) error {
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	tables, err := read(ctx, db)
	if err != nil {
		return err
	}
	c := &counter{db: db, timeout: 10 * time.Second, sql: joinfinder.Postgres{
		Quote: func(n string) string { return pgx.Identifier{n}.Sanitize() },
		From:  func(t *joinfinder.Table) string { return pgx.Identifier{t.Schema, t.Name}.Sanitize() },
	}}
	began := time.Now()
	standings := map[joinfinder.Standing]string{joinfinder.Fact: "promoted", joinfinder.Guess: "guess"}
	out := json.NewEncoder(os.Stdout)
	for _, v := range joinfinder.Find(ctx, tables, c, joinfinder.Limits{}) {
		standing := standings[v.Standing]
		if standing == "" {
			if !all {
				continue
			}
			standing = string(v.Standing)
		}
		if err := out.Encode(map[string]any{
			"from_table": v.From.Schema + "." + v.From.Name, "from_columns": v.FromColumns, "to_table": v.To.Schema + "." + v.To.Name, "to_columns": v.ToColumns, "standing": standing,
			"reason": v.Reason, "awaits_witness": v.AwaitsWitness(), "share": v.Match.Share(), "rows": v.Match.Rows, "values": v.Match.Values, "run": v.Match.Run, "of": v.Match.Of, "past": v.Match.Past, "between": v.Match.Between, "holes": v.Match.Holes, "at": v.At.UTC().Format(time.RFC3339),
		}); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "%d tables, %d statements, %d failed, %s\n", len(tables), c.statements, c.failed, time.Since(began).Round(time.Millisecond))
	return nil
}

func read(ctx context.Context, db *pgxpool.Pool) ([]*joinfinder.Table, error) {
	rows, err := db.Query(ctx, `
		SELECT n.nspname, c.relname, array_agg(a.attname::text ORDER BY a.attnum), array_agg(format_type(a.atttypid, a.atttypmod) ORDER BY a.attnum),
		       coalesce((SELECT array_agg(k.attname::text ORDER BY array_position(i.indkey::int2[], k.attnum)) FROM pg_index i JOIN pg_attribute k ON k.attrelid = i.indrelid AND k.attnum = ANY(i.indkey) WHERE i.indrelid = c.oid AND i.indisprimary), '{}')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		GROUP BY n.nspname, c.relname, c.oid ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*joinfinder.Table, error) {
		t := &joinfinder.Table{}
		var names, types []string
		if err := row.Scan(&t.Schema, &t.Name, &names, &types, &t.Key); err != nil {
			return nil, err
		}
		for i := range names {
			t.Columns = append(t.Columns, joinfinder.Column{Name: names[i], Type: types[i]})
		}
		return t, nil
	})
}
