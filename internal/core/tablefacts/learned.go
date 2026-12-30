package tablefacts

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
)

// Doing is what a Checker counts at this moment.
type Doing struct {
	Source string
	// Joining is set while it compares the values of two tables.
	Joining bool
	// Tables are the ids of those the statement under way reads, the one that refers to the other first. There are none between two tables.
	Tables []string
}

// Doing is what this server counts at this moment, or nil.
func (c *Checker) Doing() *Doing {
	if c == nil {
		return nil
	}
	return c.doing.Load()
}

func (c *Checker) at(source string, joining bool, tables ...dataquery.CheckTable) {
	d := &Doing{Source: source, Joining: joining && len(tables) == 2}
	for _, t := range tables {
		d.Tables = append(d.Tables, t.AssetID)
	}
	c.doing.Store(d)
}

// CountingLock is held for as long as any server counts in a source, so that all of them can tell. Unlike the lock on the whole check it is let go before the wait for the source's counters.
func CountingLock(source string) int64 { return background.GenerateLockID("counting:" + source) }

// countingNow says that a source is being counted until what it returns is called.
func (c *Checker) countingNow(ctx context.Context, conn *pgxpool.Conn, source string) func() {
	c.doing.Store(&Doing{Source: source})
	// Only what people are shown hangs on it
	if _, err := conn.Exec(ctx, "SELECT pg_try_advisory_lock($1)", CountingLock(source)); err != nil {
		log.Debug().Err(err).Str("source", source).Msg("Could not say that a source is being counted")
	}
	return func() {
		c.doing.Store(nil)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", CountingLock(source)); err != nil {
			log.Warn().Err(err).Str("source", source).Msg("Could not say that a source is no longer being counted")
		}
	}
}

// LearnedJoin is a join between two tables that Marmot found.
type LearnedJoin struct {
	From *asset.Asset
	KnownJoin
	// Personal is set where a column is about one person, so that not even how many values it holds is told beside it.
	Personal bool
}

// AllJoins are the joins Marmot found and nobody declared, over all tables, as Joins gives those of one.
func (r *Reader) AllJoins(ctx context.Context, sees Sees) ([]LearnedJoin, error) {
	if r == nil || r.countsOff {
		return nil, nil
	}
	ids, err := r.store.tablesWith(ctx, kindJoin, 0)
	if err != nil {
		return nil, err
	}
	var out []LearnedJoin
	for some := range slices.Chunk(ids, asset.MaxBatchIDs) {
		found, err := (JoinReader{r}).found(ctx, some, "", sees)
		if err != nil {
			return nil, err
		}
		for _, j := range found {
			if j.Guess {
				continue
			}
			out = append(out, LearnedJoin{From: j.from, KnownJoin: j.KnownJoin, Personal: j.personal})
		}
	}
	return out, nil
}

// tablesWith lists the tables of which something of a kind is kept that can still be told, the last measured first, and all of them where most is 0.
func (s store) tablesWith(ctx context.Context, kind string, most int) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT asset_id FROM asset_facts WHERE kind = $1 AND field_path <> '' AND source IN `+checkedSources("$2")+`
		GROUP BY asset_id ORDER BY max(measured_at) DESC, asset_id LIMIT NULLIF($3, 0)`, kind, dataquery.CheckedPlugins(), most)
	if err != nil {
		return nil, fmt.Errorf("listing the tables something is known of: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CountedTable is a table Marmot counted what it holds of.
type CountedTable struct {
	ID string
	At time.Time
}

// CountedTables are those whose last count gave a result that is still told, the last one first.
func (r *Reader) CountedTables(ctx context.Context) ([]CountedTable, error) {
	if r == nil || r.countsOff {
		return nil, nil
	}
	rows, err := r.store.db.Query(ctx, `
		SELECT f.asset_id, max(f.measured_at) FROM asset_facts f WHERE f.kind = '`+kindLook+`' AND NOT f.fact ? 'why' AND f.measured_at > $1 AND f.source IN `+checkedSources("$2")+`
		GROUP BY f.asset_id ORDER BY 2 DESC, 1`, r.now().Add(-toldAge), dataquery.CheckedPlugins())
	if err != nil {
		return nil, fmt.Errorf("listing the tables that were counted: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (t CountedTable, err error) {
		return t, row.Scan(&t.ID, &t.At)
	})
}

// guessesOf is how many tables are looked through for guesses, which takes a few reads for each.
const guessesOf = 20

// LearnedGuess is a guess that a person can say is right, with Confirm.
type LearnedGuess struct {
	Table *asset.Asset
	// Line is what Confirm takes, and Column whose values the guess is about where they may repeat.
	Line, Column string
	At           time.Time
	// Join is what it is about otherwise.
	Join *KnownJoin
}

// Guesses are up to most of those: joins and rows that may be there twice by turns, so that neither keeps the other out. Nothing it gives may reach a model.
func (r *Reader) Guesses(ctx context.Context, sees Sees, most int) ([]LearnedGuess, error) {
	if r == nil || r.countsOff {
		return nil, nil
	}
	joins, err := r.guessedJoins(ctx, sees, most)
	if err != nil {
		return nil, err
	}
	twice, err := r.guessedRepeats(ctx, sees, most)
	if err != nil {
		return nil, err
	}
	var out []LearnedGuess
	for i := range max(len(joins), len(twice)) {
		out = append(append(out, joins[min(i, len(joins)):min(i+1, len(joins))]...), twice[min(i, len(twice)):min(i+1, len(twice))]...)
	}
	return out[:min(len(out), most)], nil
}

// guessedJoins are those worth asking about, of the tables queried most in the last 30 days first and then of those with the most rows, as a join helps most where people query.
func (r *Reader) guessedJoins(ctx context.Context, sees Sees, most int) ([]LearnedGuess, error) {
	may, err := json.Marshal([]any{map[string]any{"counted": joinfinder.Guess, "standing": joinfinder.Guess, "doubts": []joinfinder.Doubt{joinfinder.ByChance}}})
	if err != nil {
		return nil, err
	}
	rows, err := r.store.db.Query(ctx, `
		SELECT f.asset_id FROM asset_facts f JOIN assets a ON a.id = f.asset_id
		LEFT JOIN (SELECT mrn, sum(queries) AS queries FROM data_query_table_stats_hourly WHERE bucket >= $2 GROUP BY mrn) u ON u.mrn = a.mrn
		WHERE f.kind = '`+kindJoin+`' AND f.field_path <> '' AND f.fact @> $1::jsonb AND f.source IN `+checkedSources("$3")+`
		GROUP BY f.asset_id, u.queries
		ORDER BY COALESCE(u.queries, 0) DESC, max((SELECT max((j->'match'->>'rows')::bigint) FROM jsonb_array_elements(f.fact) j)) DESC, f.asset_id`, may, r.now().Add(-usedFor), dataquery.CheckedPlugins())
	if err != nil {
		return nil, fmt.Errorf("listing the tables with joins to ask about: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing the tables with joins to ask about: %w", err)
	}
	var out []LearnedGuess
	for some := range slices.Chunk(ids, asset.MaxBatchIDs) {
		found, err := (JoinReader{r.ForPerson()}).found(ctx, some, "", sees)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(found, func(a, b heldJoin) int {
			return cmp.Compare(slices.Index(some, a.from.ID), slices.Index(some, b.from.ID))
		})
		for _, j := range found {
			if j.Guess {
				out = append(out, LearnedGuess{Table: j.from, Line: j.ID, At: j.CheckedAt, Join: &j.KnownJoin})
			}
		}
		if len(out) >= most {
			break
		}
	}
	return out[:min(len(out), most)], nil
}

// guessedRepeats are those about the tables counted last.
func (r *Reader) guessedRepeats(ctx context.Context, sees Sees, most int) ([]LearnedGuess, error) {
	ids, err := r.store.tablesWith(ctx, kindRepeats, guessesOf)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	list, err := r.assets.GetByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("reading the tables there are guesses about: %w", err)
	}
	var mrns []string
	for _, a := range list {
		if a.MRN != nil {
			mrns = append(mrns, *a.MRN)
		}
	}
	seen, err := sees(ctx, mrns)
	if err != nil {
		return nil, fmt.Errorf("asking which tables somebody may view: %w", err)
	}
	var out []LearnedGuess
	for _, a := range list {
		if a.MRN == nil || !seen[*a.MRN] {
			continue
		}
		measured, err := r.ForPerson().Of(ctx, a)
		if err != nil {
			return nil, err
		}
		for _, m := range measured {
			for _, p := range m.Repeats {
				if p.Guess {
					out = append(out, LearnedGuess{Table: a, Line: p.ID, Column: m.Column, At: m.CheckedAt})
				}
			}
		}
		if len(out) >= most {
			return out[:most], nil
		}
	}
	return out, nil
}

// ReplacedTable is a table of which somebody said that another replaces it.
type ReplacedTable struct {
	ID string
	*asset.Replaced
}

// AllReplaced are those, as Replaced tells them. Whether the replaced one may be viewed is for the caller to ask.
func (r *Reader) AllReplaced(ctx context.Context, sees Sees) ([]ReplacedTable, error) {
	if r == nil {
		return nil, nil
	}
	rows, err := r.store.db.Query(ctx, `SELECT f.asset_id FROM asset_facts f JOIN assets a ON a.id = f.asset_id WHERE `+saidReplaced+` ORDER BY f.measured_at DESC, f.asset_id`)
	if err != nil {
		return nil, fmt.Errorf("listing the tables that are replaced: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing the tables that are replaced: %w", err)
	}
	is, err := r.Replaced(ctx, sees, ids...)
	if err != nil {
		return nil, err
	}
	var out []ReplacedTable
	for _, id := range ids {
		if by := is[id]; by != nil {
			out = append(out, ReplacedTable{id, by})
		}
	}
	return out, nil
}
