package answers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// errLate is a read that ran out of the time an answer has. What was read before it still stands.
var errLate = errors.New("out of time")

// node is an asset as a walk needs it.
type node struct {
	id, mrn, name, kind string
	providers           []string
	// partitioned is set on a table that contains its partitions
	partitioned bool
}

const nodeColumns = `a.id, a.mrn, COALESCE(a.name, ''), a.type, COALESCE(a.providers, '{}'), a.type = 'Table' AND COALESCE(a.metadata ? 'partition_key', false)`

func (n *node) columns() []any {
	return []any{&n.id, &n.mrn, &n.name, &n.kind, &n.providers, &n.partitioned}
}

// reader reads what one viewer may see, in one snapshot and until its time is up.
type reader struct {
	tx     pgx.Tx
	viewer auth.Principal
	sees   func(ctx context.Context, ids []string) (map[string]bool, error)
	// all is set for a viewer no asset is closed to, who need not be asked about. Anybody else is never told that time ran out: it may have gone on what is hidden, and the line on each of their answers says that it counts what could be read in time.
	all bool
	// agents is set for a viewer who may see agents
	agents bool
	// visitor is set when nobody has signed in
	visitor bool
	until   time.Time
	limits  limits
	// by is when the last of the links that an answer counts was made, for each that declared any
	by map[string]time.Time
	// between reads the links between sources, linked are the things that have some, for those that were asked about, and linksOf what was read of them. leftLinks is set where some weren't.
	between   *assetlinks.Service
	linked    map[string]bool
	linksOf   map[string][]assetlinks.Link
	leftLinks bool
}

// open is the SQL for what may be told of at all, by the alias of the asset: no fact that nobody has confirmed, and no asset that stands for an agent to those who may not see agents, which its task may not name yet. It is a part of every read, so that a limit counts only what is told.
func (r *reader) open(alias string) string {
	sql := fmt.Sprintf(`NOT (%[1]s.is_stub AND EXISTS (SELECT 1 FROM knowledge_entries unconfirmed WHERE unconfirmed.asset_id = %[1]s.id AND unconfirmed.confirm_by IS NOT NULL))`, alias)
	if !r.agents {
		sql += fmt.Sprintf(` AND NOT (%[1]s.type = 'Agent' AND 'Marmot' = ANY(COALESCE(%[1]s.providers, '{}'))) AND NOT EXISTS (SELECT 1 FROM tasks standing WHERE standing.asset_id = %[1]s.id)`, alias)
	}
	return sql
}

// query runs one read for no longer than the time that is left. It has a savepoint of its own, so that one that takes too long ends itself and not the answer. Every read starts from a few known things and stops at a limit, so it joins by index: the other joins would read whole tables first.
func (r *reader) query(ctx context.Context, sql string, args []any, scan []any, each func()) error {
	left := time.Until(r.until)
	if left < time.Millisecond {
		return errLate
	}
	err := pgx.BeginFunc(ctx, r.tx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('enable_hashjoin', 'off', true), set_config('enable_mergejoin', 'off', true)`, strconv.FormatInt(max(left.Milliseconds(), 1), 10)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		_, err = pgx.ForEachRow(rows, scan, func() error {
			each()
			return nil
		})
		return err
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "57014" && ctx.Err() == nil {
		return errLate
	}
	return err
}

// visible keeps the nodes the viewer sees, in the order they have.
func (r *reader) visible(ctx context.Context, nodes []node) (map[string]bool, error) {
	seen := make(map[string]bool, len(nodes))
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		seen[n.id] = r.all
		ids = append(ids, n.id)
	}
	if r.all || len(ids) == 0 {
		return seen, nil
	}
	return r.sees(ctx, ids)
}

// link is a link as it was met: from a thing the walk stands on to the one at its other end.
type link struct {
	near, far node
	relation  string
	// by is the pipeline or person that declared it last, and made when it was first
	by   string
	made time.Time
}

// rest notes that an answer rests on a link.
func (r *reader) rest(l link) {
	if r.by == nil {
		r.by = map[string]time.Time{}
	}
	if l.made.After(r.by[l.by]) {
		r.by[l.by] = l.made
	}
}

// side is which end of a link a walk stands on.
type side bool

const (
	fromSource side = true
	fromTarget side = false
)

const relationOf = `upper(btrim(COALESCE(e.type, 'DIRECT')))`

// linkedAt is how many things of one answer have their links to other sources read.
const linkedAt = 50

// links reads the links of some relations from some things to the ones the viewer sees, those of the catalog first and then those between sources, until each says to stop.
func (r *reader) links(ctx context.Context, at []node, from side, relations []string, unlisted bool, each func(link) bool) error {
	stopped := false
	if err := r.stored(ctx, at, from, relations, unlisted, func(l link) bool {
		stopped = !each(l)
		return !stopped
	}); err != nil || stopped || unlisted {
		return err
	}
	if !slices.ContainsFunc(relations, func(name string) bool { return slices.Contains(between, name) }) {
		return nil
	}
	return r.across(ctx, at, func(l link, isSource bool) bool {
		return bool(from) != isSource || !slices.Contains(relations, l.relation) || each(l)
	})
}

// across reads the links between sources of some things, as whatever else tells of them reads them. Each thing is read once in an answer.
func (r *reader) across(ctx context.Context, at []node, each func(l link, isSource bool) bool) error {
	late := func(err error) error {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return errLate
		}
		return err
	}
	within, cancel := context.WithDeadline(ctx, r.until)
	defer cancel()
	var ask []string
	for _, n := range at {
		if _, asked := r.linked[n.id]; !asked {
			ask = append(ask, n.id)
		}
	}
	found, err := r.between.HaveLinks(within, ask)
	if err != nil {
		return late(err)
	}
	maps.Copy(r.linked, found)
	for _, n := range at {
		if !r.linked[n.id] {
			continue
		}
		links, read := r.linksOf[n.id]
		if !read {
			if len(r.linksOf) == linkedAt {
				r.leftLinks = true
				return nil
			}
			var more bool
			if links, more, err = r.between.Around(within, r.viewer, n.id); errors.Is(err, assetlinks.ErrNotFound) {
				err = nil
			}
			if err != nil {
				return late(err)
			}
			r.linksOf[n.id], r.leftLinks = links, r.leftLinks || more
		}
		ids := make([]string, len(links))
		for i, l := range links {
			ids[i] = l.Asset.ID
		}
		// No fact that nobody has confirmed and no agent, which a link may lead to as well
		far := map[string]node{}
		var got node
		if err := r.query(ctx, `SELECT `+nodeColumns+` FROM assets a WHERE a.id = ANY($1) AND `+r.open("a"), []any{ids}, got.columns(), func() {
			far[got.id] = got
			got.providers = nil
		}); err != nil {
			return err
		}
		for _, l := range links {
			kind, isSource, ok := l.Edge()
			if other, open := far[l.Asset.ID]; ok && open && !each(link{near: n, far: other, relation: kind}, isSource) {
				return nil
			}
		}
	}
	return nil
}

// stored reads the links of some relations from some things to the ones the viewer sees, a page at a time and always in the same order, until each says to stop. Each link is read by the index of its near end, so a page of a thing with very many reads no more than the page. The COALESCE is there for the planner, which takes a comparison of a worked out text to hold for next to no rows and would then read and sort them all.
func (r *reader) stored(ctx context.Context, at []node, from side, relations []string, unlisted bool, each func(link) bool) error {
	near, far := "source_mrn", "target_mrn"
	if from == fromTarget {
		near, far = far, near
	}
	in := "= ANY($2)"
	if unlisted {
		in = "<> ALL($2)"
	}
	sql := fmt.Sprintf(`
		SELECT s.n, e.id::text, e.%[2]s, e.relation, e.declared_by, e.created_at, `+strings.ReplaceAll(nodeColumns, "a.", "e.a_")+`
		FROM unnest($1::text[]) WITH ORDINALITY AS s(mrn, n) CROSS JOIN LATERAL (
			SELECT e.id, e.%[2]s, %[3]s AS relation, COALESCE(e.declared_by, '') AS declared_by, e.created_at, a.id AS a_id, a.mrn AS a_mrn, a.name AS a_name, a.type AS a_type, a.providers AS a_providers, a.metadata AS a_metadata
			FROM lineage_edges e JOIN assets a ON a.mrn = e.%[2]s
			WHERE e.%[1]s = s.mrn AND e.%[2]s <> e.%[1]s AND COALESCE(%[3]s %[4]s, false) AND e.%[2]s >= CASE s.n WHEN 1 THEN $3 ELSE '' END AND (s.n > 1 OR (e.%[2]s, e.id) > ($3, $4::uuid)) AND %[5]s
			ORDER BY e.%[2]s, e.id LIMIT $5
		) e ORDER BY s.n, e.%[2]s, e.id LIMIT $5`, near, far, relationOf, in, r.open("a"))
	mrns := make([]string, len(at))
	for i, n := range at {
		mrns[i] = n.mrn
	}
	after, afterID := "", "00000000-0000-0000-0000-000000000000"
	for len(at) > 0 {
		var (
			n    int
			name string
			by   string
			made time.Time
			got  node
			page []link
			last int
		)
		scan := append([]any{&n, &afterID, &after, &name, &by, &made}, got.columns()...)
		if err := r.query(ctx, sql, []any{mrns, relations, after, afterID, r.limits.page}, scan, func() {
			page, last = append(page, link{at[n-1], got, name, by, made}), n
			got.providers = nil
		}); err != nil {
			return fmt.Errorf("reading links: %w", err)
		}
		nodes := make([]node, len(page))
		for i, l := range page {
			nodes[i] = l.far
		}
		seen, err := r.visible(ctx, nodes)
		if err != nil {
			return err
		}
		for _, l := range page {
			if seen[l.far.id] && !each(l) {
				return nil
			}
		}
		if len(page) < r.limits.page {
			return nil
		}
		at, mrns = at[last-1:], mrns[last-1:]
	}
	return nil
}

// totals counts the parts of some containers that the viewer sees, of each up to a limit.
func (r *reader) totals(ctx context.Context, of []node, relation string) (map[string]Count, error) {
	out := map[string]Count{}
	if len(of) == 0 {
		return out, nil
	}
	if r.all {
		mrns := make([]string, len(of))
		for i, n := range of {
			mrns[i] = n.mrn
		}
		var (
			mrn string
			n   int
		)
		err := r.query(ctx, fmt.Sprintf(`
			SELECT s.mrn, (SELECT count(*) FROM (
				SELECT DISTINCT e.target_mrn FROM lineage_edges e JOIN assets a ON a.mrn = e.target_mrn
				WHERE e.source_mrn = s.mrn AND e.target_mrn <> s.mrn AND %s = $2 AND %s LIMIT $3) parts)
			FROM unnest($1::text[]) AS s(mrn)`, relationOf, r.open("a")), []any{mrns, relation, r.limits.things + 1}, []any{&mrn, &n}, func() {
			out[mrn] = Count{N: min(n, r.limits.things), More: n > r.limits.things}
		})
		return out, err
	}
	return out, r.totalsSeen(ctx, of, relation, out)
}

// partsAtOnce is how many times a page of links is read of parts that are only counted, of which nothing but the id is needed.
const partsAtOnce = 5

// totalsSeen counts the parts that somebody sees who may not see everything. Many containers share a page, since asking for each by itself what they may see would take most of the time an answer has.
func (r *reader) totalsSeen(ctx context.Context, of []node, relation string, out map[string]Count) error {
	sql := fmt.Sprintf(`
		SELECT s.n, e.id, e.target_mrn FROM unnest($1::text[]) WITH ORDINALITY AS s(mrn, n) CROSS JOIN LATERAL (
			SELECT DISTINCT a.id, e.target_mrn FROM lineage_edges e JOIN assets a ON a.mrn = e.target_mrn
			WHERE e.source_mrn = s.mrn AND e.target_mrn <> s.mrn AND COALESCE(%s = $2, false) AND e.target_mrn > CASE s.n WHEN 1 THEN $3 ELSE '' END AND %s
			ORDER BY e.target_mrn, a.id LIMIT $4
		) e ORDER BY s.n, e.target_mrn LIMIT $4`, relationOf, r.open("a"))
	mrns := make([]string, len(of))
	for i, n := range of {
		mrns[i] = n.mrn
	}
	page, most := r.limits.page*partsAtOnce, r.limits.things+1
	after, seen := "", make([]int, len(of))
	for first := 0; first < len(of); {
		var (
			n    int
			id   string
			ids  []string
			held []int
		)
		if err := r.query(ctx, sql, []any{mrns[first:], relation, after, page}, []any{&n, &id, &after}, func() {
			ids, held = append(ids, id), append(held, first+n-1)
		}); err != nil {
			return fmt.Errorf("counting parts: %w", err)
		}
		sees, err := r.sees(ctx, ids)
		if err != nil {
			return err
		}
		for i, id := range ids {
			if sees[id] {
				seen[held[i]]++
			}
		}
		upTo := len(of)
		if len(ids) == page {
			upTo = held[page-1]
		}
		if upTo < len(of) && seen[upTo] >= most {
			// Enough of this one, however many more it has
			upTo, after = upTo+1, ""
		}
		for i := first; i < upTo; i++ {
			out[of[i].mrn] = Count{N: min(seen[i], r.limits.things), More: seen[i] >= most}
		}
		first = upTo
	}
	return nil
}
