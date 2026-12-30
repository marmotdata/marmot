package land

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/safetext"
)

// maxName is how much of a name that a source or a person wrote is shown.
const maxName = 80

// shownName cleans a name for a place: one line, without what nobody can see.
func shownName(s string) string {
	s = safetext.Line(s)
	if utf8.RuneCountInString(s) > maxName {
		s = strings.TrimSpace(string([]rune(s)[:maxName-1])) + "…"
	}
	if s == "" {
		return "unnamed"
	}
	return s
}

// querier is what the land is read from: a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// reader reads things of the catalog and keeps one of each.
type reader struct {
	db querier
	// whole says that everything is read already, so that nothing has to be looked up.
	whole bool
	byMRN map[string]*item
	byID  map[string]*item
	// places are those with rows, by id.
	places map[string]*place

	productNames map[string]string
	productSizes map[string]int
	linked       bool
	newID        func(p *place) string
}

func newReader(db querier) *reader {
	return &reader{db: db, byMRN: map[string]*item{}, byID: map[string]*item{}, places: map[string]*place{}, productNames: map[string]string{}, productSizes: map[string]int{}, newID: func(*place) string { return uuid.NewString() }}
}

func (r *reader) keep(t *item) {
	r.byMRN[t.mrn], r.byID[t.id] = t, t
}

// readAll reads of the catalog what sees lets through. It stops and returns false once that is more than limit things.
func (r *reader) readAll(ctx context.Context, sees func(ids []string) (map[string]bool, error), limit int) (bool, error) {
	r.whole = true
	rows, err := r.db.Query(ctx, `SELECT id, name, mrn, type, is_stub FROM assets`)
	if err != nil {
		return false, fmt.Errorf("reading things: %w", err)
	}
	defer rows.Close()
	ground := 0
	var batch []*item
	flush := func() error {
		ids := make([]string, len(batch))
		for i, t := range batch {
			ids[i] = t.id
		}
		seen, err := sees(ids)
		if err != nil {
			return fmt.Errorf("asking what may be seen: %w", err)
		}
		for _, t := range batch {
			if seen[t.id] {
				r.keep(t)
				if t.ground() {
					ground++
				}
			}
		}
		batch = batch[:0]
		return nil
	}
	for rows.Next() {
		t := &item{}
		if err := rows.Scan(&t.id, &t.name, &t.mrn, &t.kind, &t.stub); err != nil {
			return false, fmt.Errorf("reading a thing: %w", err)
		}
		if batch = append(batch, t); len(batch) == 5000 {
			if err := flush(); err != nil {
				return false, err
			}
			if ground > limit {
				return false, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("reading things: %w", err)
	}
	if err := flush(); err != nil {
		return false, err
	}
	if ground > limit {
		return false, nil
	}
	if err := r.edges(ctx, `SELECT source_mrn, target_mrn, type = '`+installs+`' FROM `+linksOf+` e WHERE type IN ('`+contains+`', '`+installs+`') AND origin <> 'observed'`, r.mrns()); err != nil {
		return false, err
	}
	return true, r.readProducts(ctx, `SELECT m.asset_id, d.id::text, d.name FROM data_product_memberships m JOIN data_products d ON d.id = m.data_product_id`)
}

// linksOf are the links that start at the things with the MRNs in $1. Going from those is what keeps somebody who sees little from waiting for all links to be read.
const linksOf = `(SELECT l.* FROM (SELECT DISTINCT unnest($1::text[]) AS mrn) m CROSS JOIN LATERAL (SELECT * FROM lineage_edges WHERE source_mrn = m.mrn OFFSET 0) l)`

// mrns are those of the things read. They are never nil, which elsewhere stands for everything.
func (r *reader) mrns() []string { return slices.AppendSeq([]string{}, maps.Keys(r.byMRN)) }

// edges joins things by the links a query returns: both ends, and whether the first installs the second rather than contains it.
func (r *reader) edges(ctx context.Context, sql string, args ...any) error {
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("reading links: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var source, target string
		var installed bool
		if err := rows.Scan(&source, &target, &installed); err != nil {
			return fmt.Errorf("reading a link: %w", err)
		}
		s, t := r.byMRN[source], r.byMRN[target]
		if s == nil || t == nil || s == t {
			continue
		}
		if installed {
			s.installed = append(s.installed, t)
			continue
		}
		s.children, t.parents = append(s.children, t), append(t.parents, s)
	}
	return rows.Err()
}

func (r *reader) readProducts(ctx context.Context, sql string, args ...any) error {
	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("reading data products: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var asset, id, name string
		if err := rows.Scan(&asset, &id, &name); err != nil {
			return fmt.Errorf("reading a data product: %w", err)
		}
		t := r.byID[asset]
		if t == nil {
			continue
		}
		t.products = append(t.products, id)
		r.productNames[id] = shownName(name)
		if r.whole && t.ground() && !t.isPart() {
			r.productSizes[id]++
		}
	}
	return rows.Err()
}

const thingColumns = `a.id, a.name, a.mrn, a.type, a.is_stub, m.asset_id IS NOT NULL, COALESCE(m.place_id::text, ''), COALESCE(m.inner_id::text, ''), COALESCE(m.rule, ''), COALESCE(m.inner_rule, ''), COALESCE(m.through_id, ''), COALESCE(m.inner_through_id, ''), COALESCE(m.lies, ''), COALESCE(m.word, ''), m.products, m.waits`

// fetch reads things by "id" or "mrn", with where they lie, and returns those that are there.
func (r *reader) fetch(ctx context.Context, by string, values []string) ([]*item, error) {
	known := r.byID
	if by == "mrn" {
		known = r.byMRN
	}
	var missing []string
	for _, v := range values {
		if known[v] == nil {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 && !r.whole {
		rows, err := r.db.Query(ctx, `SELECT `+thingColumns+` FROM assets a LEFT JOIN land_members m ON m.asset_id = a.id WHERE a.`+by+` = ANY($1)`, missing)
		if err != nil {
			return nil, fmt.Errorf("reading things: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			t, w, placed := &item{}, &row{}, false
			if err := rows.Scan(&t.id, &t.name, &t.mrn, &t.kind, &t.stub, &placed, &w.place, &w.inner, &w.rule, &w.innerRule, &w.through, &w.innerThrough, &w.lies, &w.word, &w.products, &w.waits); err != nil {
				return nil, fmt.Errorf("reading a thing: %w", err)
			}
			if r.byID[t.id] != nil {
				continue
			}
			if placed {
				t.was = w
				t.seat = seat{in: r.places[w.place], rule: w.rule, through: w.through}
				t.inner = seat{in: r.places[w.inner], rule: w.innerRule, through: w.innerThrough}
				for _, key := range w.waits {
					at := &t.inner
					// In a place of a place a key begins with the id of that
					if strings.HasPrefix(key, rungContainer+":") || strings.HasPrefix(key, rungWord+":") {
						at = &t.seat
					}
					at.waits = append(at.waits, key)
				}
			}
			r.keep(t)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("reading things: %w", err)
		}
	}
	out := make([]*item, 0, len(values))
	for _, v := range values {
		if t := known[v]; t != nil {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, byMRN)
	return slices.Compact(out), nil
}

func mrnsOf(things []*item) []string {
	out := make([]string, len(things))
	for i, t := range things {
		out[i] = t.mrn
	}
	return out
}

func idsOf(things []*item) []string {
	out := make([]string, len(things))
	for i, t := range things {
		out[i] = t.id
	}
	return out
}

// samples is how many of the things in a container are looked at to tell that it is one.
const samples = "20"

// surround reads all that says where the things themselves lie: what they install and contain, what is around all of those, and their data products.
func (r *reader) surround(ctx context.Context, things []*item) error {
	if r.whole || len(things) == 0 {
		return nil
	}
	installed, err := r.ends(ctx, `SELECT DISTINCT target_mrn FROM lineage_edges WHERE source_mrn = ANY($1) AND type = '`+installs+`' AND origin <> 'observed'`, mrnsOf(things))
	if err != nil {
		return err
	}
	holders := append(slices.Clone(things), installed...)
	const inside = `FROM unnest($1::text[]) h, LATERAL (SELECT target_mrn FROM lineage_edges WHERE source_mrn = h AND type = '` + contains + `' AND origin <> 'observed' ORDER BY target_mrn LIMIT ` + samples + `) c`
	children, err := r.ends(ctx, `SELECT DISTINCT target_mrn `+inside, mrnsOf(holders))
	if err != nil {
		return err
	}
	for _, t := range holders {
		t.installed, t.children = nil, nil
	}
	around := slices.Concat(holders, children)
	above := map[*item]bool{}
	var all []*item
	for range deepest + 4 {
		var next []*item
		for _, t := range around {
			if !above[t] {
				above[t] = true
				t.parents = nil
				next = append(next, t)
			}
		}
		if len(next) == 0 {
			break
		}
		all = append(all, next...)
		if around, err = r.ends(ctx, `SELECT DISTINCT source_mrn FROM lineage_edges WHERE target_mrn = ANY($1) AND type = '`+contains+`' AND origin <> 'observed'`, mrnsOf(next)); err != nil {
			return err
		}
	}
	// A thing read before gets what is around it anew, as what was read then may have been less.
	if err := r.edges(ctx, `SELECT DISTINCT source_mrn, target_mrn, FALSE FROM lineage_edges WHERE target_mrn = ANY($1) AND type = '`+contains+`' AND origin <> 'observed'`, mrnsOf(all)); err != nil {
		return err
	}
	if err := r.edges(ctx, `SELECT DISTINCT source_mrn, target_mrn, TRUE FROM lineage_edges WHERE source_mrn = ANY($1) AND type = '`+installs+`' AND origin <> 'observed'`, mrnsOf(things)); err != nil {
		return err
	}
	for _, t := range all {
		t.settled, t.fromPath = false, nil
	}
	for _, t := range things {
		t.products = nil
	}
	return r.readProducts(ctx, `SELECT m.asset_id, d.id::text, d.name FROM data_product_memberships m JOIN data_products d ON d.id = m.data_product_id WHERE m.asset_id = ANY($1) ORDER BY 1, 2`, idsOf(things))
}

// ends fetches the things at the ends of links that a query returns the MRNs of.
func (r *reader) ends(ctx context.Context, sql string, mrns []string) ([]*item, error) {
	rows, err := r.db.Query(ctx, sql, mrns)
	if err != nil {
		return nil, fmt.Errorf("reading links: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading links: %w", err)
	}
	return r.fetch(ctx, "mrn", found)
}

// inOrder says of a link e that it only says what Flux installs first.
var inOrder = `(e.type = 'DEPENDS_ON' AND EXISTS (SELECT 1 FROM assets a WHERE a.mrn = e.source_mrn AND a.type IN (` + quote(ordered) + `)) AND EXISTS (SELECT 1 FROM assets a WHERE a.mrn = e.target_mrn AND a.type IN (` + quote(ordered) + `)))`

func quote(words []string) string { return "'" + strings.Join(words, "', '") + "'" }

// links reads what things name and how many name each of those.
func (r *reader) links(ctx context.Context, things []*item) error {
	if r.whole {
		if r.linked {
			return nil
		}
		r.linked = true
		rows, err := r.db.Query(ctx, `
			SELECT source_mrn, target_mrn FROM `+linksOf+` e WHERE type IN (`+quote(sourceNames)+`) AND origin <> 'observed'
			UNION SELECT target_mrn, source_mrn FROM `+linksOf+` e WHERE type IN (`+quote(targetNames)+`) AND origin <> 'observed' AND NOT `+inOrder, r.mrns())
		if err != nil {
			return fmt.Errorf("reading what names what: %w", err)
		}
		return r.name(rows, true)
	}
	things = slices.DeleteFunc(slices.Clone(things), func(t *item) bool { return t.linked })
	if len(things) == 0 {
		return nil
	}
	const pairs = `SELECT source_mrn AS by, target_mrn AS it FROM lineage_edges e WHERE source_mrn = ANY($1) AND type IN `
	sql := pairs + `(` + quote(sourceNames) + `) AND origin <> 'observed'
		UNION SELECT target_mrn, source_mrn FROM lineage_edges e WHERE target_mrn = ANY($1) AND type IN (` + quote(targetNames) + `) AND origin <> 'observed' AND NOT ` + inOrder
	named, err := r.ends(ctx, `SELECT DISTINCT it FROM (`+sql+`) l`, mrnsOf(things))
	if err != nil {
		return err
	}
	for _, t := range things {
		t.linked, t.named = true, nil
	}
	rows, err := r.db.Query(ctx, sql, mrnsOf(things))
	if err != nil {
		return fmt.Errorf("reading what names what: %w", err)
	}
	if err := r.name(rows, false); err != nil {
		return err
	}
	counts, err := r.db.Query(ctx, `SELECT h, (SELECT count(*) FROM (
			SELECT source_mrn FROM lineage_edges e WHERE target_mrn = h AND type IN (`+quote(sourceNames)+`) AND origin <> 'observed'
			UNION SELECT target_mrn FROM lineage_edges e WHERE source_mrn = h AND type IN (`+quote(targetNames)+`) AND origin <> 'observed' AND NOT `+inOrder+`) n)
		FROM unnest($1::text[]) h`, mrnsOf(named))
	if err != nil {
		return fmt.Errorf("counting what names a thing: %w", err)
	}
	defer counts.Close()
	for counts.Next() {
		var m string
		var n int
		if err := counts.Scan(&m, &n); err != nil {
			return fmt.Errorf("counting what names a thing: %w", err)
		}
		r.byMRN[m].namers = n
	}
	return counts.Err()
}

func (r *reader) name(rows pgx.Rows, count bool) error {
	defer rows.Close()
	for rows.Next() {
		var by, it string
		if err := rows.Scan(&by, &it); err != nil {
			return fmt.Errorf("reading what names what: %w", err)
		}
		if b, i := r.byMRN[by], r.byMRN[it]; b != nil && i != nil && b != i {
			b.named = append(b.named, i)
			if count {
				i.namers++
			}
		}
	}
	return rows.Err()
}

func (r *reader) id(p *place) string { return r.newID(p) }

func (r *reader) product(id string) (string, int) { return r.productNames[id], r.productSizes[id] }

// sizeProducts counts the things in the data products of the given ones, as readProducts does when everything is read.
func (r *reader) sizeProducts(ctx context.Context, things []*item) error {
	var ids []string
	for _, t := range things {
		for _, id := range t.products {
			if _, ok := r.productSizes[id]; !ok {
				r.productSizes[id] = 0
				ids = append(ids, id)
			}
		}
	}
	if r.whole || len(ids) == 0 {
		return nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT m.data_product_id::text, count(*) FROM data_product_memberships m JOIN assets a ON a.id = m.asset_id
		WHERE m.data_product_id = ANY($1::uuid[]) AND NOT a.is_stub AND split_part(split_part(a.mrn, '/', 5), '@', 1) <> 'marmot'
			AND NOT EXISTS (SELECT 1 FROM lineage_edges e JOIN assets w ON w.mrn = e.source_mrn WHERE e.target_mrn = a.mrn AND e.type = '`+contains+`' AND e.origin <> 'observed' AND w.id <> a.id AND NOT w.is_stub AND lower(w.type) IN (`+quote(wholes)+`))
		GROUP BY 1`, ids)
	if err != nil {
		return fmt.Errorf("counting data products: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return fmt.Errorf("counting data products: %w", err)
		}
		r.productSizes[id] = n
	}
	return rows.Err()
}

// spell looks for the container among the things first, then at how the name of the thing in it has it. An MRN is in small letters, so what it says of a container is looked up in what the source sent with the thing.
func (r *reader) spell(ctx context.Context, key string, of *item) (string, error) {
	if of.lies.moved {
		var first *item
		for _, i := range of.installed {
			if i.ground() && !i.isPart() && (first == nil || i.mrn < first.mrn) {
				first = i
			}
		}
		of = first
	}
	for c, up := of, 0; c != nil && up < deepest; c, up = c.container(), up+1 {
		if c.path().key == key && c.path().source != key {
			return shownName(c.path().own), nil
		}
	}
	p := of.path()
	level := key
	for i := range p.levels {
		if keyOf(p.source, p.levels[:i+1]) == key {
			level = p.levels[i]
			if level != clean(level) {
				return shownName(level), nil
			}
		}
	}
	var providers []string
	var written *string
	if err := r.db.QueryRow(ctx, `SELECT providers, (SELECT value FROM jsonb_each_text(CASE jsonb_typeof(metadata) WHEN 'object' THEN metadata ELSE '{}' END) WHERE lower(value) = $2 ORDER BY key LIMIT 1) FROM assets WHERE id = $1`, of.id, level).Scan(&providers, &written); err != nil {
		return "", fmt.Errorf("reading how a source writes a container: %w", err)
	}
	if level == p.source {
		for _, provider := range providers {
			if strings.ReplaceAll(clean(provider), "@", "-") == level {
				return shownName(provider), nil
			}
		}
	} else if written != nil {
		return shownName(*written), nil
	}
	return shownName(level), nil
}
