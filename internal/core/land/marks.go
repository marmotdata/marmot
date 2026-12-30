package land

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// named is how many single things of a place are told of by themselves, and staying how many that most rests on one has to be among to go on being told of.
	named   = 18
	staying = 27
	// lotsApart is how many of the parts of places in which most rests on a place are told of, before the others are summed by place.
	lotsApart = 48
	// between is how many times as long as working the marks out took is left before they are worked out again.
	between = 30
)

// marks are what is worked out of a shown place, or of the land itself.
type marks struct {
	// Unclear is how many of its things aren't understood, and Why how many of them for each reason.
	Unclear int          `json:"unclear"`
	Why     [reasons]int `json:"why"`
	// Rests is unset where nothing that was read says of anything here what stops with it.
	Rests *rests `json:"rests,omitempty"`
	// Ties are the links between its places.
	Ties []tie `json:"ties,omitempty"`
	// Told is of the land alone: something says of a thing what stops with it.
	Told bool `json:"told,omitempty"`
}

// singles are the things of a place that are told of by themselves, and the links between them.
type singles struct {
	Things []mark `json:"things"`
	Ties   []tie  `json:"ties,omitempty"`
}

// rests counts the things that stop with those of a place.
type rests struct {
	// Out are those outside the place, or outside the place that it is in, and In the ones in that but not in itself.
	Out int `json:"out"`
	In  int `json:"in,omitempty"`
	// Steps is how far away the last of them is, and Used how many a person opened or queried lately.
	Steps int   `json:"steps,omitempty"`
	Used  int   `json:"used,omitempty"`
	By    []lot `json:"by,omitempty"`
}

// lot is how many of them lie in one place.
type lot struct {
	Top   string `json:"top"`
	Inner string `json:"inner,omitempty"`
	N     int    `json:"n"`
}

type tie struct {
	A string `json:"a"`
	B string `json:"b"`
	N int    `json:"n"`
	// Installs is set when all of the links say what is installed by, from or after what.
	Installs bool `json:"installs,omitempty"`
}

// mark is what is worked out of a single thing.
type mark struct {
	MRN   string `json:"mrn"`
	Rests *rests `json:"rests,omitempty"`
	Lacks uint8  `json:"lacks,omitempty"`
	// at is its number in the web.
	at uint32
}

// Mark works out what rests on the shown places and what of them isn't understood, unless that was done a short while ago.
func Mark(ctx context.Context, db *pgxpool.Pool) error { return markLand(ctx, db, false) }

func markLand(ctx context.Context, db *pgxpool.Pool, now bool) error {
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var got bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, passLock).Scan(&got); err != nil || !got {
			return err
		}
		var due bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or($3 OR marked_at IS NULL OR marked_at + greatest($1::bigint, marked_in_ms::bigint * $2) * interval '1 millisecond' <= clock_timestamp()), FALSE) FROM land_places WHERE parent_id IS NULL`, every.Milliseconds(), between, now).Scan(&due); err != nil || !due {
			return err
		}
		began := time.Now()
		land, was, err := readShown(ctx, tx)
		if err != nil {
			return err
		}
		byID := map[string]*place{}
		for _, k := range land.kids {
			byID[k.id] = k
			for _, in := range k.kids {
				byID[in.id] = in
			}
		}
		w, err := readWeb(ctx, tx, nil, func(_, top, inner string, ground bool) (bool, bool, *place, *place) {
			return true, ground, byID[top], byID[inner]
		})
		if err != nil {
			return err
		}
		w.mark(land)
		return saveMarks(ctx, tx, land, was, time.Since(began))
	})
	if err != nil {
		return fmt.Errorf("working out what rests on the places of the land: %w", err)
	}
	return nil
}

// readShown reads the land with the places that are shown, and what was worked out of each, by id.
func readShown(ctx context.Context, tx pgx.Tx) (*place, map[string][2]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+viewColumns+`, p.marks::text, p.named::text, COALESCE(p.parent_id::text, '') FROM land_places p LEFT JOIN land_places o ON o.id = p.parent_id
		WHERE p.parent_id IS NULL OR p.state = '`+live+`' AND p.shown AND (o.parent_id IS NULL OR o.state = '`+live+`' AND o.shown)
		ORDER BY o.id IS NOT NULL, o.parent_id IS NOT NULL, p.id`)
	if err != nil {
		return nil, nil, fmt.Errorf("reading places: %w", err)
	}
	defer rows.Close()
	was, places := map[string][2]string{}, map[string]*place{}
	var land *place
	for rows.Next() {
		var parent string
		var stored, singly *string
		k, err := scanView(rows, &stored, &singly, &parent)
		if err != nil {
			return nil, nil, fmt.Errorf("reading a place: %w", err)
		}
		if err := k.read(stored, singly); err != nil {
			return nil, nil, err
		}
		if was[k.id], err = k.written(); err != nil {
			return nil, nil, err
		}
		places[k.id] = k
		if parent == "" {
			land = k
		} else {
			places[parent].adopt(k)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("reading places: %w", err)
	}
	return land, was, nil
}

// read takes in what is stored of the marks of a place.
func (p *place) read(stored, singly *string) error {
	if stored != nil {
		p.marks = &marks{}
		if err := json.Unmarshal([]byte(*stored), p.marks); err != nil {
			return fmt.Errorf("reading what was worked out of a place: %w", err)
		}
	}
	if singly != nil {
		p.named = &singles{}
		if err := json.Unmarshal([]byte(*singly), p.named); err != nil {
			return fmt.Errorf("reading what was worked out of the things of a place: %w", err)
		}
	}
	return nil
}

// written returns the marks of a place as they are stored, empty for none.
func (p *place) written() (out [2]string, err error) {
	if p.marks != nil {
		b, err := json.Marshal(p.marks)
		if err != nil {
			return out, fmt.Errorf("writing what was worked out of a place: %w", err)
		}
		out[0] = string(b)
	}
	if p.named != nil {
		b, err := json.Marshal(p.named)
		if err != nil {
			return out, fmt.Errorf("writing what was worked out of the things of a place: %w", err)
		}
		out[1] = string(b)
	}
	return out, nil
}

func saveMarks(ctx context.Context, tx pgx.Tx, land *place, was map[string][2]string, took time.Duration) error {
	var ids, all, singly []string
	save := func(k *place) error {
		now, err := k.written()
		if err != nil {
			return err
		}
		if now != was[k.id] {
			ids, all, singly = append(ids, k.id), append(all, now[0]), append(singly, now[1])
		}
		return nil
	}
	if err := save(land); err != nil {
		return err
	}
	for _, k := range land.kids {
		if err := save(k); err != nil {
			return err
		}
		for _, in := range k.kids {
			if err := save(in); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE land_places p SET marks = NULLIF(m.marks, '')::jsonb, named = NULLIF(m.named, '')::jsonb FROM unnest($1::uuid[], $2::text[], $3::text[]) m(id, marks, named) WHERE p.id = m.id`, ids, all, singly); err != nil {
		return fmt.Errorf("saving what was worked out of places: %w", err)
	}
	hidden, err := tx.Exec(ctx, `UPDATE land_places p SET marks = NULL, named = NULL WHERE marks IS NOT NULL AND (NOT shown OR parent_id IN (SELECT id FROM land_places WHERE NOT shown AND parent_id IS NOT NULL)) AND parent_id IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("forgetting what was worked out of places: %w", err)
	}
	more := 0
	if len(ids) > 0 || hidden.RowsAffected() > 0 {
		more = 1
	}
	if _, err := tx.Exec(ctx, `UPDATE land_places SET marked_at = clock_timestamp(), marked_in_ms = $1, revision = revision + $2 WHERE parent_id IS NULL`, took.Milliseconds(), more); err != nil {
		return fmt.Errorf("saving when places were worked out: %w", err)
	}
	return nil
}

// mark works out the marks of the land and of its shown places.
func (w *web) mark(land *place) {
	land.marks = &marks{}
	for _, k := range land.kids {
		k.marks = nil
		if k.shown && k.state == live {
			k.marks = &marks{}
		}
		for _, in := range k.kids {
			in.marks = nil
			if k.marks != nil && in.shown && in.state == live {
				in.marks = &marks{}
			}
		}
	}
	lacks := w.lacks()
	w.fog(land, lacks)
	land.marks.Told = len(w.tells) > 0
	k := newWalker(w)
	for i, p := range w.places {
		if w.says(w.members[i]...) {
			p.marks.Rests = k.rests(w.members[i], int32(i)) //nolint:gosec // G115: fewer than there are things
		}
	}
	w.tie(land)
	direct := w.direct()
	for i, p := range w.places {
		was := map[string]bool{}
		if p.named != nil {
			for _, t := range p.named.Things {
				was[t.MRN] = true
			}
			p.named = nil
		}
		if len(p.living()) > 0 {
			continue
		}
		p.named = &singles{Things: k.named(w.members[i], direct, was)}
		for j := range p.named.Things {
			t := &p.named.Things[j]
			t.Lacks = lacks[t.at]
		}
	}
	w.tieThings()
}

// lacks returns for each thing the reasons that it isn't understood: it names something that no source listed, or has not what more than half of its type have.
func (w *web) lacks() []uint8 {
	all, have := map[string]int{}, map[string]*[reasons]int{}
	for n, t := range w.thing {
		if int(t) != n {
			continue
		}
		kind := w.classes[w.class[n]].kind
		if all[kind]++; have[kind] == nil {
			have[kind] = &[reasons]int{}
		}
		for r := range namesUnread {
			if w.has[n]&(1<<r) != 0 {
				have[kind][r]++
			}
		}
	}
	usual := make([]uint8, len(w.classes))
	for i, c := range w.classes {
		if h := have[c.kind]; h != nil {
			for r := range namesUnread {
				if h[r]*2 > all[c.kind] {
					usual[i] |= 1 << r
				}
			}
		}
	}
	out := make([]uint8, len(w.mrns))
	for n, t := range w.thing {
		if int(t) == n {
			out[n] = usual[w.class[n]]&^w.has[n] | w.has[n]&(1<<namesUnread)
		}
	}
	return out
}

// fog counts what isn't understood. In the land that takes in what is in no place, which has no other reason.
func (w *web) fog(land *place, lacks []uint8) {
	count := func(m *marks, l uint8) {
		if l == 0 {
			return
		}
		m.Unclear++
		for r := range reasons {
			if l&(1<<r) != 0 {
				m.Why[r]++
			}
		}
	}
	for i, p := range w.places {
		for _, t := range w.members[i] {
			count(p.marks, lacks[t])
			if p.parent == land {
				count(land.marks, lacks[t])
			}
		}
	}
}

// says tells whether any source of the things says what stops with something.
func (w *web) says(things ...uint32) bool {
	return slices.ContainsFunc(things, func(t uint32) bool {
		return slices.ContainsFunc(w.classes[w.class[t]].providers, func(p string) bool { return w.tells[p] })
	})
}

// rests counts what stops with the things of a place.
func (k *walker) rests(things []uint32, at int32) *rests {
	r := &rests{}
	around := int32(nowhere)
	if p := k.places[at]; p.parent.parent != nil {
		around = k.number[p.parent]
	}
	by := map[lot]int{}
	k.from(things, func(t uint32, step int) {
		r.Steps = step
		if k.used[t] {
			r.Used++
		}
		if around != nowhere && k.top[t] == around {
			r.In++
		} else {
			r.Out++
		}
		if k.top[t] != nowhere {
			l := lot{Top: k.places[k.top[t]].id}
			// From inside a place the others are seen as one each
			if k.inner[t] != nowhere && (around == nowhere || k.top[t] == around) {
				l.Inner = k.places[k.inner[t]].id
			}
			by[l]++
		}
	})
	r.By = lots(by)
	if len(r.By) > lotsApart {
		rest := map[lot]int{}
		for _, l := range r.By[lotsApart:] {
			rest[lot{Top: l.Top}] += l.N
		}
		r.By = append(r.By[:lotsApart:lotsApart], lots(rest)...)
	}
	return r
}

func lots(by map[lot]int) []lot {
	var out []lot
	for l, n := range by {
		l.N = n
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b lot) int {
		return cmp.Or(cmp.Compare(b.N, a.N), cmp.Compare(a.Top, b.Top), cmp.Compare(a.Inner, b.Inner))
	})
	return out
}

// direct counts how many others stop at once with each thing, or with a part of it, which says well enough which to follow further.
func (w *web) direct() []uint32 {
	out := make([]uint32, len(w.mrns))
	for n := range w.mrns {
		for _, arc := range w.links(uint32(n)) { //nolint:gosec // G115: as in readThings
			if how := arc & howMask; (how == passes || how == passesAll) && w.thing[arc>>howBits] != w.thing[n] {
				w.things(uint32(n), func(t uint32) { out[t]++ }) //nolint:gosec // G115: as above
			}
		}
	}
	return out
}

// named picks the things of a place that are told of by themselves, those that most rests on first. One that was stays while it is still near the top, so that names don't take turns.
func (k *walker) named(things []uint32, direct []uint32, was map[string]bool) []mark {
	order := slices.SortedFunc(slices.Values(things), func(a, b uint32) int {
		return cmp.Or(cmp.Compare(direct[b], direct[a]), cmp.Compare(k.mrns[a], k.mrns[b]))
	})
	var out []mark
	for _, t := range order[:min(len(order), staying)] {
		m := mark{MRN: k.mrns[t], at: t}
		if k.says(t) {
			m.Rests = &rests{}
			k.from([]uint32{t}, func(other uint32, step int) {
				m.Rests.Out++
				m.Rests.Steps = step
				if k.used[other] {
					m.Rests.Used++
				}
			})
		}
		out = append(out, m)
	}
	n := func(m mark) int {
		if m.Rests == nil {
			return 0
		}
		return m.Rests.Out
	}
	most := func(a, b mark) int { return cmp.Or(cmp.Compare(n(b), n(a)), cmp.Compare(a.MRN, b.MRN)) }
	slices.SortFunc(out, func(a, b mark) int {
		if was[a.MRN] != was[b.MRN] {
			if was[a.MRN] {
				return -1
			}
			return 1
		}
		return most(a, b)
	})
	out = out[:min(len(out), named)]
	slices.SortFunc(out, most)
	return out
}

// tie counts the links between the places of the land, and between those of each.
func (w *web) tie(land *place) {
	type pair struct{ a, b int32 }
	all, installs := map[pair]int{}, map[pair]int{}
	w.pairs(func(a, b uint32, how uint32) {
		p := pair{w.top[a], w.top[b]}
		if p.a == p.b {
			p = pair{w.inner[a], w.inner[b]}
		}
		if p.a == nowhere || p.b == nowhere || p.a == p.b {
			return
		}
		if p.a > p.b {
			p.a, p.b = p.b, p.a
		}
		all[p]++
		if how == installing || how == earlier {
			installs[p]++
		}
	})
	for p, n := range all {
		in := w.places[p.a].parent
		in.marks.Ties = append(in.marks.Ties, newTie(w.places[p.a].id, w.places[p.b].id, n, installs[p]))
	}
	sortTies(land.marks.Ties)
	for _, p := range w.places {
		sortTies(p.marks.Ties)
	}
}

// tieThings counts the links between the things that are told of in one place.
func (w *web) tieThings() {
	at := map[uint32]*place{}
	for _, p := range w.places {
		if p.named != nil {
			for _, t := range p.named.Things {
				at[t.at] = p
			}
		}
	}
	type pair struct{ a, b uint32 }
	all, installs := map[pair]int{}, map[pair]int{}
	w.pairs(func(a, b uint32, how uint32) {
		if at[a] == nil || at[a] != at[b] {
			return
		}
		p := pair{min(a, b), max(a, b)}
		all[p]++
		if how == installing || how == earlier {
			installs[p]++
		}
	})
	for p, n := range all {
		m := at[p.a].named
		m.Ties = append(m.Ties, newTie(w.mrns[p.a], w.mrns[p.b], n, installs[p]))
	}
	for _, p := range w.places {
		if p.named != nil {
			sortTies(p.named.Ties)
		}
	}
}

// pairs calls each with the things at the two ends of every link but those that say what lies in what.
func (w *web) pairs(each func(a, b uint32, how uint32)) {
	for n := range w.mrns {
		for _, arc := range w.links(uint32(n)) { //nolint:gosec // G115: as in readThings
			how := arc & howMask
			if how == inward || how == outward {
				continue
			}
			w.things(uint32(n), func(a uint32) { //nolint:gosec // G115: as above
				w.things(arc>>howBits, func(b uint32) {
					if a != b {
						each(a, b, how)
					}
				})
			})
		}
	}
}

func newTie(a, b string, n, installs int) tie {
	return tie{A: min(a, b), B: max(a, b), N: n, Installs: n == installs}
}

func sortTies(ties []tie) {
	slices.SortFunc(ties, func(a, b tie) int { return cmp.Or(cmp.Compare(a.A, b.A), cmp.Compare(a.B, b.B)) })
}

// height is how high a place stands on which n things rest: the same for every catalog, a step for ten times as many.
func height(n int) float64 { return round(math.Log10(1+float64(n)) / 6) }

// relief is how high the ground is for what rests on it from the same place: always lower than a place on which one thing rests from outside.
func relief(n int) float64 { return round(0.05 * min(1, math.Log10(1+float64(n))/2)) }

func round(v float64) float64 { return math.Round(v*1e4) / 1e4 }
