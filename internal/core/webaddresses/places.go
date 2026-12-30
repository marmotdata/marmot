package webaddresses

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// mostPlaces is how many places are told at once, those of most assets first.
const mostPlaces = 1000

// Place is somewhere on the web that assets point at: a host, or what of it lies under the first or the first two parts of a path. The parts are told by PathPart, as nobody can read them back.
type Place struct {
	Host string
	// Depth is how many parts of the path the place is told by, from 0 to 2. First and Second are 0 where it is by fewer, and where an address has none.
	Depth         int
	First, Second int64
	// Things is how many assets point there, and Addresses at how many different addresses.
	Things, Addresses int
}

// PathPart is how a part of a path stands in a place, such as document in docs.google.com/document.
func (r *Reader) PathPart(part string) int64 { return r.part(part) }

// Places counts what the assets point at, and returns the places at least so many assets point at with at least so many addresses. It returns none until the texts that were stored already are read.
//
// It counts over the whole catalog and tells hosts that stand in single assets. Whoever shows any of it to somebody has to ask sight.SeesEverything first and show nothing when that is false: a count tells of assets the viewer may not see.
func (r *Reader) Places(ctx context.Context, things, addresses int) ([]Place, error) {
	var places []Place
	err := pgx.BeginTxFunc(ctx, r.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// One pass in the order of the index takes about a second for 2 million addresses, and hashing or sorting them several
		if _, err := tx.Exec(ctx, `SET LOCAL enable_hashagg = off; SET LOCAL enable_sort = off; SET LOCAL enable_seqscan = off; SET LOCAL enable_bitmapscan = off; SET LOCAL jit = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT host, depth, first, second, things, addresses FROM (
				SELECT host, 2 - grouping(first) - grouping(second) AS depth, COALESCE(first, 0) AS first, COALESCE(second, 0) AS second,
					CASE grouping(first, second) WHEN 3 THEN sum(at_host) WHEN 1 THEN sum(at_first) ELSE sum(at_second) END AS things, count(*) AS addresses
				FROM (
					SELECT host, first, second, address, (count(*) FILTER (WHERE repeats = 0))::int AS at_host, (count(*) FILTER (WHERE repeats <= 1))::int AS at_first, (count(*) FILTER (WHERE repeats <= 2))::int AS at_second
					FROM asset_web_addresses GROUP BY host, first, second, address) a
				WHERE EXISTS (SELECT 1 FROM instance_settings WHERE key = $1 AND value->>'by' = $2 AND value->>'done' = 'true')
				GROUP BY host, ROLLUP (first, second)) p
			WHERE things >= $3 AND addresses >= $4
			ORDER BY things DESC, host, depth, first, second LIMIT $5`, filled, r.by(), things, addresses, mostPlaces)
		if err != nil {
			return err
		}
		places, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Place])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("counting what assets point at: %w", err)
	}
	return places, nil
}
