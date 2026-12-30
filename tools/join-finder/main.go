// Command join-finder runs the join finder over a folder of worlds and answers in the format the join scorer reads: once by the counts alone, in OUT/without, and once settled by the SQL people wrote, in OUT/with. It asks each question of a database once for both.
//
//	JOIN_FINDER_DSN=postgres://... join-finder -prefix joinset_ WORLDS OUT
//
// Each folder in WORLDS is a world: its database is called the prefix and the folder's name, and its SQL is in the folder given. Nothing else in it is opened.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	prefix := flag.String("prefix", "joinset_", "what a world's database is called before the world's name")
	flag.Parse()
	if flag.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: join-finder [-prefix joinset_] WORLDS OUT")
		os.Exit(2)
	}
	if err := run(context.Background(), os.Getenv("JOIN_FINDER_DSN"), *prefix, flag.Arg(0), flag.Arg(1)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type world struct {
	name   string
	db     *pgxpool.Pool
	tables []*joinfinder.Table
	texts  []text
}

// run opens every world before it counts in the first, so that one that is not as expected stops the run while nothing is answered yet.
func run(ctx context.Context, dsn, prefix, folder, out string) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s is there already", out)
	}
	var worlds []world
	for _, e := range entries {
		dir := filepath.Join(folder, e.Name())
		if info, err := os.Stat(dir); err != nil || !info.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		w := world{name: e.Name()}
		if w.texts, err = given(filepath.Join(dir, "given")); err != nil {
			return fmt.Errorf("%s: %w", w.name, err)
		}
		config, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			return errors.New("JOIN_FINDER_DSN is not a connection string")
		}
		config.ConnConfig.Database = prefix + w.name
		if w.db, err = pgxpool.NewWithConfig(ctx, config); err != nil {
			return err
		}
		defer w.db.Close()
		if w.tables, err = read(ctx, w.db); err != nil {
			return fmt.Errorf("%s: %w", w.name, err)
		}
		if len(w.tables) == 0 {
			return fmt.Errorf("%s: the database has no tables", w.name)
		}
		worlds = append(worlds, w)
	}
	if len(worlds) == 0 {
		return fmt.Errorf("%s holds no worlds", folder)
	}
	for _, w := range worlds {
		c := &counter{db: w.db, timeout: 10 * time.Second, sql: joinfinder.Postgres{
			Quote: func(n string) string { return pgx.Identifier{n}.Sanitize() },
			From:  func(t *joinfinder.Table) string { return pgx.Identifier{t.Schema, t.Name}.Sanitize() },
		}}
		began := time.Now()
		without := joinfinder.Find(ctx, w.tables, c, joinfinder.Limits{})
		fmt.Printf("%s: %d tables, %d statements, %d failed, %s\n", w.name, len(w.tables), c.statements, c.failed, time.Since(began).Round(time.Millisecond))
		if err := answer(filepath.Join(out, "without"), w.name, without); err != nil {
			return err
		}
		seen, unread := joinsSeen(w)
		fmt.Printf("  %d texts, %d joins seen in them, %d statements not read\n", len(w.texts), len(seen), unread)
		if err := answer(filepath.Join(out, "with"), w.name, joinfinder.Settle(without, seen)); err != nil {
			return err
		}
	}
	return nil
}

// answer writes the joins of one world, and prints how many rest on what.
func answer(dir, name string, verdicts []joinfinder.Verdict) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	var lines bytes.Buffer
	out := json.NewEncoder(&lines)
	standings := map[joinfinder.Standing]string{joinfinder.Fact: "promoted", joinfinder.Guess: "guess"}
	count := map[string]int{}
	for _, v := range verdicts {
		standing := standings[v.Standing]
		if standing == "" {
			continue
		}
		count[standing+", "+v.Code()]++
		if err := out.Encode(map[string]any{
			"from_table": v.From.Schema + "." + v.From.Name, "from_columns": v.FromColumns, "to_table": v.To.Schema + "." + v.To.Name, "to_columns": v.ToColumns, "standing": standing, "reason_code": v.Code(),
		}); err != nil {
			return err
		}
	}
	fmt.Printf("  %s:\n", filepath.Base(dir))
	for _, what := range slices.Sorted(maps.Keys(count)) {
		fmt.Printf("    %3d %s\n", count[what], what)
	}
	return os.WriteFile(filepath.Join(dir, name+".jsonl"), lines.Bytes(), 0o600)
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
		t.ID = t.Schema + "." + t.Name
		for i := range names {
			t.Columns = append(t.Columns, joinfinder.Column{Name: names[i], Type: types[i]})
		}
		return t, nil
	})
}
