package land

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/core/answers"
)

// How one end of a link is told of the other, in the lowest bits of an arc. The rest of it is the number of the other end.
const (
	// passes: the other stops as well.
	passes = iota
	// passesAll: the other stops once all that it has of these have.
	passesAll
	// inward and outward are the two ends of a containment.
	inward
	outward
	// beside stops nothing.
	beside
	// installing is what puts another there, and earlier what is only installed before it. Neither stops anything.
	installing
	earlier

	howBits = 3
	howMask = 1<<howBits - 1
)

// The reasons that a thing isn't understood. All but the last are of something that most things of its type have.
const (
	noLink = iota
	noOrigin
	noDescription
	noOwner
	noFact
	namesUnread
	reasons
)

// Reasons are the names they go by.
var Reasons = [reasons]string{"link", "origin", "description", "owner", "fact", "unread"}

// nowhere is of a thing in no place that is counted.
const nowhere = -1

// class is what the relations tell apart in things.
type class struct {
	kind       string
	providers  []string
	showsParts bool
}

// web is every thing and link of a catalog as numbers, so that what rests on each of hundreds of places can be followed in memory. A thing goes by its place in these lists.
type web struct {
	mrns    []string
	class   []uint32
	classes []class
	// thing is the thing of the ground that each is or is a part of.
	thing []int32
	// also are the other things that show a part, as a chart may stand on several boards.
	also map[uint32][]int32
	// top and inner are the places that a thing of the ground lies in.
	top, inner []int32
	// has are the bits of what is known of a thing, by the reasons.
	has []uint8
	// used says that a person opened or queried it lately, and stub that it was only ever named.
	used, stub []bool

	// arcs[from[n]:from[n+1]] are the links of n.
	from, arcs []uint32
	// parts are how many a thing contains, and behind how many have to stop for it to.
	parts, behind []uint32

	// tells are the providers that say of anything what stops with it.
	tells map[string]bool

	places []*place
	number map[*place]int32
	// members are the things of each place.
	members [][]uint32
	// walkers are those made so far, as each takes as much memory as the web.
	walkers []*walker
}

func (w *web) links(n uint32) []uint32 { return w.arcs[w.from[n]:w.from[n+1]] }

// whereabouts says of an asset whether it is one of those counted here, whether it is a thing of the ground, and the shown places it lies in.
type whereabouts func(mrn, top, inner string, ground bool) (counted, thing bool, in, inside *place)

// readWeb reads the catalog, or only the assets with the given MRNs.
func readWeb(ctx context.Context, db querier, only []string, lies whereabouts) (*web, error) {
	w := &web{tells: map[string]bool{}, number: map[*place]int32{}, also: map[uint32][]int32{}}
	numbers := map[string]uint32{}
	if err := w.readThings(ctx, db, only, lies, numbers); err != nil {
		return nil, err
	}
	if err := w.readLinks(ctx, db, only, numbers); err != nil {
		return nil, err
	}
	w.whole()
	w.learn()
	return w, nil
}

func bit(reason int) string { return strconv.Itoa(1 << reason) }

func (w *web) readThings(ctx context.Context, db querier, only []string, lies whereabouts, numbers map[string]uint32) error {
	rows, err := db.Query(ctx, `
		SELECT a.mrn, a.type, array_to_string(a.providers, chr(31)), a.is_stub, m.asset_id IS NOT NULL AND m.rule <> '`+ruleHolds+`', COALESCE(m.place_id::text, ''), COALESCE(m.inner_id::text, ''),
			CASE WHEN COALESCE(btrim(a.description), '') <> '' OR COALESCE(btrim(a.user_description), '') <> '' THEN `+bit(noDescription)+` ELSE 0 END + CASE WHEN o.asset_id IS NOT NULL THEN `+bit(noOwner)+` ELSE 0 END + CASE WHEN f.asset_id IS NOT NULL THEN `+bit(noFact)+` ELSE 0 END,
			v.item_id IS NOT NULL OR q.mrn IS NOT NULL
		FROM assets a
		LEFT JOIN land_members m ON m.asset_id = a.id
		LEFT JOIN (SELECT DISTINCT asset_id FROM asset_owners) o ON o.asset_id = a.id
		LEFT JOIN (SELECT DISTINCT asset_id FROM asset_facts WHERE kind IN ('counts', 'values')) f ON f.asset_id = a.id
		LEFT JOIN (SELECT DISTINCT item_id FROM recent_views WHERE kind = 'asset' AND viewed_at > now() - interval '30 days') v ON v.item_id = a.id
		LEFT JOIN (SELECT DISTINCT mrn FROM data_query_table_stats_hourly WHERE principal_type = 'user' AND bucket > now() - interval '30 days') q ON q.mrn = a.mrn
		WHERE $1::text[] IS NULL OR a.mrn = ANY($1)`, only)
	if err != nil {
		return fmt.Errorf("reading what is known of things: %w", err)
	}
	defer rows.Close()
	classes := map[string]uint32{}
	for rows.Next() {
		var m, kind, providers, top, inner string
		var stub, ground, used bool
		var has int
		if err := rows.Scan(&m, &kind, &providers, &stub, &ground, &top, &inner, &has, &used); err != nil {
			return fmt.Errorf("reading what is known of a thing: %w", err)
		}
		if fromMarmot(m) {
			continue
		}
		counted, thing, in, inside := lies(m, top, inner, ground)
		if !counted {
			continue
		}
		key := kind + "\x1f" + providers
		c, ok := classes[key]
		if !ok {
			c = uint32(len(w.classes)) //nolint:gosec // G115: no more than there are things
			classes[key] = c
			w.classes = append(w.classes, class{kind: kind, providers: strings.Split(providers, "\x1f"), showsParts: answers.ShowsParts(kind)})
		}
		n := uint32(len(w.mrns)) //nolint:gosec // G115: an arc holds half a billion things
		numbers[m] = n
		w.mrns, w.class, w.used, w.stub, w.has = append(w.mrns, m), append(w.class, c), append(w.used, used), append(w.stub, stub), append(w.has, uint8(has)) //nolint:gosec // G115: the bits above
		self, t, i := int32(nowhere), int32(nowhere), int32(nowhere)
		if thing {
			self, t, i = int32(n), w.lie(in, n), w.lie(inside, n) //nolint:gosec // G115: as above
		}
		w.thing, w.top, w.inner = append(w.thing, self), append(w.top, t), append(w.inner, i)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading what is known of things: %w", err)
	}
	return nil
}

// lie lists a thing in a place and returns the number of that.
func (w *web) lie(p *place, thing uint32) int32 {
	if p == nil {
		return nowhere
	}
	n, ok := w.number[p]
	if !ok {
		n = int32(len(w.places)) //nolint:gosec // G115: there are fewer places than things
		w.number[p] = n
		w.places, w.members = append(w.places, p), append(w.members, nil)
	}
	w.members[n] = append(w.members[n], thing)
	return n
}

func (w *web) readLinks(ctx context.Context, db querier, only []string, numbers map[string]uint32) error {
	from, args := "lineage_edges", []any(nil)
	if only != nil {
		from, args = linksOf, []any{only}
	}
	rows, err := db.Query(ctx, `SELECT source_mrn, target_mrn, COALESCE(type, '') FROM `+from+` e WHERE origin <> 'observed'`, args...)
	if err != nil {
		return fmt.Errorf("reading links: %w", err)
	}
	defer rows.Close()
	type sort struct {
		relation string
		a, b     uint32
	}
	type says struct {
		stop  answers.Stop
		tells bool
	}
	stops, relations, told := map[sort]says{}, map[string]string{}, make([]bool, len(w.classes))
	var ends, arcs []uint32
	add := func(a, b, how uint32) { ends, arcs = append(ends, a), append(arcs, b<<howBits|how) }
	for rows.Next() {
		// The bytes are looked up as they are, as there may be ten million links with two MRNs each
		raw := rows.RawValues()
		a, known := numbers[string(raw[0])]
		b, known2 := numbers[string(raw[1])]
		if !known || !known2 || a == b {
			continue
		}
		relation, ok := relations[string(raw[2])]
		if !ok {
			relation = string(raw[2])
			relations[relation] = relation
		}
		link := sort{relation, w.class[a], w.class[b]}
		s, ok := stops[link]
		if !ok {
			from, to := w.classes[link.a], w.classes[link.b]
			s.stop = answers.StopOf(relation, from.kind, from.providers, to.kind)
			if stop := s.stop; stop == answers.StopsTarget || stop == answers.StopsSource || stop == answers.StopsSourceWithAll {
				s.tells = true
			}
			stops[link] = s
		}
		if s.tells {
			// One that was only ever named wasn't read from its source, which says nothing by it
			for _, n := range []uint32{a, b} {
				if c := w.class[n]; !w.stub[n] && !told[c] {
					told[c] = true
					for _, p := range w.classes[c].providers {
						if p != "" {
							w.tells[p] = true
						}
					}
				}
			}
		}
		switch s.stop {
		case answers.StopsTarget:
			add(a, b, passes)
		case answers.StopsSource:
			add(b, a, passes)
		case answers.StopsSourceWithAll:
			add(b, a, passesAll)
		case answers.StopsPart:
			add(a, b, inward)
			add(b, a, outward)
		case answers.InstallsTarget:
			add(a, b, installing)
		case answers.InstallsFirst:
			add(a, b, earlier)
		case answers.NoStop:
			add(a, b, beside)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading links: %w", err)
	}
	w.lay(ends, arcs)
	return nil
}

// lay lays the arcs out by the thing they start at, each once.
func (w *web) lay(ends, arcs []uint32) {
	n := len(w.mrns)
	w.from, w.parts, w.behind = make([]uint32, n+1), make([]uint32, n), make([]uint32, n)
	for _, a := range ends {
		w.from[a+1]++
	}
	for i := range n {
		w.from[i+1] += w.from[i]
	}
	w.arcs = make([]uint32, len(arcs))
	at := slices.Clone(w.from)
	for i, a := range ends {
		w.arcs[at[a]] = arcs[i]
		at[a]++
	}
	kept := uint32(0)
	for i := range n {
		mine := w.arcs[w.from[i]:at[i]]
		slices.Sort(mine)
		w.from[i] = kept
		for _, arc := range slices.Compact(mine) {
			w.arcs[kept] = arc
			kept++
			switch arc & howMask {
			case inward:
				w.parts[i]++
			case passesAll:
				w.behind[arc>>howBits]++
			}
		}
	}
	w.from[n], w.arcs = kept, w.arcs[:kept]
}

// whole gives each part the thing it is a part of.
func (w *web) whole() {
	var at, next []uint32
	for n, t := range w.thing {
		if t != nowhere && int(t) == n {
			at = append(at, uint32(n)) //nolint:gosec // G115: as in readThings
		}
	}
	for ; len(at) > 0; at, next = next, at[:0] {
		for _, a := range at {
			// What lies in a page or a cluster is no part of it
			if !isWhole(w.classes[w.class[a]].kind) && w.thing[a] == int32(a) { //nolint:gosec // G115: as above
				continue
			}
			for _, arc := range w.links(a) {
				b := arc >> howBits
				if arc&howMask != inward || w.stub[b] {
					continue
				}
				switch w.thing[b] {
				case nowhere:
					w.thing[b] = w.thing[a]
					next = append(next, b)
				case int32(b), w.thing[a]: //nolint:gosec // G115: as above
				default:
					if !slices.Contains(w.also[b], w.thing[a]) {
						w.also[b] = append(w.also[b], w.thing[a])
					}
				}
			}
		}
	}
}

// things calls each with the things that one is or is a part of.
func (w *web) things(n uint32, each func(t uint32)) {
	if w.thing[n] == nowhere {
		return
	}
	each(uint32(w.thing[n])) //nolint:gosec // G115: not negative
	for _, t := range w.also[n] {
		each(uint32(t)) //nolint:gosec // G115: as above
	}
}

// learn notes of each thing whether it is linked to another, comes from somewhere and names something that no source listed. A link of a part is one of its thing.
func (w *web) learn() {
	for n := range w.mrns {
		for _, arc := range w.links(uint32(n)) { //nolint:gosec // G115: as in readThings
			how, m := arc&howMask, arc>>howBits
			if how == inward || how == outward || w.thing[n] == w.thing[m] {
				continue
			}
			note := func(end, other uint32, origin bool) {
				w.things(end, func(t uint32) {
					w.has[t] |= 1 << noLink
					if w.stub[other] {
						w.has[t] |= 1 << namesUnread
					}
					if origin {
						w.has[t] |= 1 << noOrigin
					}
				})
			}
			note(uint32(n), m, false)             //nolint:gosec // G115: as above
			note(m, uint32(n), how == installing) //nolint:gosec // G115: as above
		}
	}
}
