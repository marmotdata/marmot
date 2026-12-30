package assetlinks

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// Pair is two linked assets, by id, and when the first link between them was made.
type Pair struct {
	Pointing, Answering string
	Since               time.Time
}

// atOnce is how many pairs are asked about in one go.
const atOnce = 5000

// All counts the linked pairs of the catalog of which viewer may see both ends, and returns those linked last, newest first and at most as many as newest. A link that waits to be looked at again counts until it was.
func (s *Service) All(ctx context.Context, viewer auth.Principal, newest int) (int, []Pair, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.asset_id, i.asset_id, min(l.made_at) FROM asset_links l
		JOIN asset_identifiers p ON p.id = l.pointer_id JOIN asset_identifiers i ON i.id = l.answer_id
		WHERE `+bestPointer+` AND p.asset_id <> i.asset_id
		GROUP BY p.asset_id, i.asset_id ORDER BY 3 DESC, 1, 2`)
	if err != nil {
		return 0, nil, fmt.Errorf("reading all links: %w", err)
	}
	defer rows.Close()
	n := 0
	var out, some []Pair
	take := func() error {
		ids := make([]string, 0, 2*len(some))
		for _, p := range some {
			ids = append(ids, p.Pointing, p.Answering)
		}
		seen, err := s.sees.Sees(ctx, viewer, ids)
		if err != nil {
			return fmt.Errorf("reading who may view linked assets: %w", err)
		}
		for _, p := range some {
			if seen[p.Pointing] && seen[p.Answering] {
				if n++; len(out) < newest {
					out = append(out, p)
				}
			}
		}
		some = some[:0]
		return nil
	}
	var p Pair
	if _, err := pgx.ForEachRow(rows, []any{&p.Pointing, &p.Answering, &p.Since}, func() error {
		if some = append(some, p); len(some) < atOnce {
			return nil
		}
		return take()
	}); err != nil {
		return 0, nil, fmt.Errorf("reading all links: %w", err)
	}
	return n, out, take()
}

// Linking is, in SQL, whether links are being made at this moment, by any server of the instance: one holds the lock and there is something to link.
var Linking = fmt.Sprintf(`EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1 AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND (classid::bigint << 32) | objid::bigint = %d)
	AND EXISTS (SELECT 1 FROM asset_identifier_changes WHERE not_before <= NOW())`, joinLock)
