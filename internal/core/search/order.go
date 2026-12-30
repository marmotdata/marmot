package search

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/fault"
)

// ReadCounts tells of which tables their source counted no read, as far as that may be told.
type ReadCounts interface {
	NotRead(ctx context.Context, assetIDs []string) (map[string]bool, error)
}

// orderTime is how long a search waits to learn which tables nobody reads. Without that they stay where they are.
const orderTime = 250 * time.Millisecond

// How far a table goes down among those of its name.
const (
	noStep = iota
	notReadStep
	deprecatedStep
)

// lookAlikes puts, among results next to each other that have one name and fit the search equally well, those that no read was counted of after the others, and those marked deprecated last. Nothing goes past a result of another name or off its page. Somebody without an account gets the order as it was, as it would tell them what they are not told. It reads what it needs beside whatever else a page waits for, and the function it returns waits for that and puts them in order.
func (s *service) lookAlikes(ctx context.Context, filter Filter, results []*Result) (order func()) {
	if !filter.byRelevance() || strings.TrimSpace(filter.Query) == "" || auth.IsVisitor(filter.Viewer) {
		return func() {}
	}
	if filter.Peek && len(results) >= filter.Limit {
		// The next page begins with it
		results = results[:filter.Limit-1]
	}
	var groups [][]*Result
	var ids []string
	for from := 0; from < len(results); {
		to := from + 1
		for to < len(results) && fitAlike(results[from], results[to]) {
			to++
		}
		if to-from > 1 {
			groups = append(groups, results[from:to])
			for _, r := range results[from:to] {
				if !Deprecated(r) {
					ids = append(ids, r.ID)
				}
			}
		}
		from = to
	}
	if len(groups) == 0 {
		return func() {}
	}
	var notRead map[string]bool
	var reading sync.WaitGroup
	reading.Go(func() {
		defer fault.Caught(nil, "Reading which tables of one name are used failed")
		notRead = s.notRead(ctx, ids)
	})
	step := func(r *Result) int {
		switch {
		case Deprecated(r):
			return deprecatedStep
		case notRead[r.ID]:
			return notReadStep
		}
		return noStep
	}
	return func() {
		reading.Wait()
		for _, group := range groups {
			slices.SortStableFunc(group, func(a, b *Result) int { return step(a) - step(b) })
		}
	}
}

// ReplacedTables tells which of some assets are replaced by which table, as far as a viewer may know.
type ReplacedTables func(ctx context.Context, viewer auth.Principal, assetIDs []string) (map[string]*asset.Replaced, error)

// newFirst says of the results which are replaced and, in a search by words, puts what replaces one right before it when both are on the page. It reads what it needs beside whatever else a page waits for, as lookAlikes does, and the function it returns waits for that.
func (s *service) newFirst(ctx context.Context, filter Filter, results []*Result) (order func()) {
	var ids []string
	for _, r := range results {
		if r.Type == ResultTypeAsset {
			ids = append(ids, r.ID)
		}
	}
	if s.replaced == nil || len(ids) == 0 || auth.IsVisitor(filter.Viewer) {
		return func() {}
	}
	var replaced map[string]*asset.Replaced
	var reading sync.WaitGroup
	reading.Go(func() {
		defer fault.Caught(nil, "Reading which tables are replaced failed")
		ctx, cancel := context.WithTimeout(ctx, s.orderTime)
		defer cancel()
		var err error
		if replaced, err = s.replaced(ctx, filter.Viewer, ids); err != nil {
			log.Warn().Err(err).Msg("A search could not read which of its results are replaced")
		}
	})
	return func() {
		reading.Wait()
		for _, r := range results {
			if r.Type == ResultTypeAsset {
				r.Replaced = replaced[r.ID]
			}
		}
		if !filter.byRelevance() || strings.TrimSpace(filter.Query) == "" {
			return
		}
		if filter.Peek && len(results) >= filter.Limit {
			// The next page begins with it
			results = results[:filter.Limit-1]
		}
		copy(results, asset.NewFirst(results, func(r *Result) string { return r.ID }, replaced))
	}
}

// fitAlike reports whether two results are assets of one name that a search found by it, with nothing between them but when they last changed.
func fitAlike(a, b *Result) bool {
	return a.Type == ResultTypeAsset && b.Type == ResultTypeAsset && a.Rank == b.Rank && a.Rank >= nearName*100 && strings.EqualFold(a.Name, b.Name)
}

// Deprecated reports whether a person or its source tagged a result deprecated.
func Deprecated(r *Result) bool {
	is := func(tag string) bool { return strings.EqualFold(tag, "deprecated") }
	switch tags := r.Metadata["tags"].(type) {
	case []string:
		return slices.ContainsFunc(tags, is)
	case []any:
		return slices.ContainsFunc(tags, func(tag any) bool { s, _ := tag.(string); return is(s) })
	}
	return false
}

// unclaimer finds the assets that nobody says anything for.
type unclaimer interface {
	unclaimed(ctx context.Context, assetIDs []string) ([]string, error)
}

// notRead are the tables that no read was counted of and nobody says anything for. Any login at the source can have another table look read, so that alone moves none that people have to do with.
func (s *service) notRead(ctx context.Context, ids []string) map[string]bool {
	repo, ok := s.repo.(unclaimer)
	if !ok || s.reads == nil || len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.orderTime)
	defer cancel()
	ids, err := repo.unclaimed(ctx, ids)
	if err == nil && len(ids) > 0 {
		var out map[string]bool
		if out, err = s.reads.NotRead(ctx, ids); err == nil {
			return out
		}
	}
	if err != nil {
		log.Warn().Err(err).Msg("A search leaves tables of one name in their order, as it could not read which are used")
	}
	return nil
}

// unclaimed are those of some assets without an owner, a glossary term and an entry in force that is about them.
func (r *PostgresRepository) unclaimed(ctx context.Context, assetIDs []string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT asked FROM unnest($1::text[]) asked
		WHERE NOT EXISTS (SELECT 1 FROM asset_owners o WHERE o.asset_id = asked)
		  AND NOT EXISTS (SELECT 1 FROM asset_terms t WHERE t.asset_id = asked)
		  AND NOT EXISTS (SELECT 1 FROM asset_field_terms f WHERE f.asset_id = asked)
		  AND NOT EXISTS (SELECT 1 FROM knowledge_links l WHERE l.target_id = asked AND l.state_rank = 0)`, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("reading which assets nobody says anything for: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading which assets nobody says anything for: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
