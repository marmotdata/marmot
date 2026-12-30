package land

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/background"
)

const (
	// growing is the state of a land that is too small to be kept as it is: it is worked out anew as things come, until there is something to walk between.
	growing = "growing"
	// settled is how many things a land has, in enough places, once it is kept.
	settled = 50
	// atOnce is how many changes are placed in one transaction.
	atOnce = 5000
)

var passLock = background.GenerateLockID("land-places")

// Refresh places all that has changed since the last time. A replica that finds another at it leaves it to that one.
func Refresh(ctx context.Context, db *pgxpool.Pool) error {
	for more := true; more; {
		if err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
			var got bool
			err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, passLock).Scan(&got)
			if err != nil || !got {
				more = false
				return err
			}
			more, err = (&pass{tx: tx}).run(ctx)
			return err
		}); err != nil {
			return fmt.Errorf("working out the land: %w", err)
		}
	}
	return nil
}

// pass is one transaction in which the land is brought up to date.
type pass struct {
	tx     pgx.Tx
	reader *reader
	ladder *ladder
	land   *place
	// read are the places whose own places have been read.
	read map[*place]bool
	// inHand are the things placed anew, and lost the ids of those that lie nowhere any more.
	inHand []*item
	lost   []string
	// young says that the land is in its first day, cameSince that a source came after it was laid out and cameLately that one did in the last day, as a run may take hours.
	young, cameSince, cameLately bool
	// dead are the ids of the places that fell apart.
	dead []string
}

func (p *pass) run(ctx context.Context) (more bool, err error) {
	p.start()
	if err := p.readLand(ctx); err != nil {
		return false, err
	}
	if p.land == nil {
		return false, p.anew(ctx)
	}
	if p.land.state == growing && p.land.things >= 2*p.land.splitWith && p.land.things >= settled {
		return false, p.anew(ctx)
	}
	rows, err := p.tx.Query(ctx, `DELETE FROM land_changed WHERE id IN (SELECT id FROM land_changed ORDER BY id LIMIT $1) RETURNING COALESCE(asset_id, ''), COALESCE(mrn, '')`, atOnce)
	if err != nil {
		return false, fmt.Errorf("reading what changed: %w", err)
	}
	ids, mrns, drained := map[string]bool{}, map[string]bool{}, 0
	for rows.Next() {
		var id, m string
		if err := rows.Scan(&id, &m); err != nil {
			return false, fmt.Errorf("reading what changed: %w", err)
		}
		if drained++; id != "" {
			ids[id] = true
		} else {
			mrns[m] = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("reading what changed: %w", err)
	}
	if drained > 0 && p.land.state == growing && p.land.things < settled {
		return false, p.anew(ctx)
	}
	renamed, err := p.rename(ctx)
	if err != nil {
		return false, err
	}
	if drained > 0 {
		if err := p.change(ctx, slices.Sorted(maps.Keys(ids)), slices.Sorted(maps.Keys(mrns))); err != nil {
			return false, err
		}
	}
	if err := p.write(ctx, nil); err != nil {
		return false, err
	}
	placed, err := p.placeJobs(ctx)
	if err != nil {
		return false, err
	}
	if err := p.arrive(ctx); err != nil {
		return false, err
	}
	if err := p.revise(ctx, drained > 0 || renamed || placed); err != nil {
		return false, err
	}
	return drained == atOnce || p.land.state == growing && p.land.things >= 2*p.land.splitWith, nil
}

func (p *pass) start() {
	p.reader = newReader(p.tx)
	p.ladder = &ladder{names: p.reader, chains: chains{}}
	p.read = map[*place]bool{}
}

const placeColumns = `id::text, rung, key, name, named_by, state, things, shown, split, split_with, folds, chain`

// readLand reads the land and the places in it.
func (p *pass) readLand(ctx context.Context) error {
	kids, err := p.places(ctx, `SELECT '', `+placeColumns+` FROM land_places WHERE parent_id IS NULL`)
	if err != nil || len(kids) == 0 {
		return err
	}
	p.land = kids[0].place
	var opened, worded []string
	if err := p.tx.QueryRow(ctx, `SELECT opened, worded, sources, COALESCE(came_at, '-infinity'::timestamptz) > laid_at, COALESCE(came_at, '-infinity'::timestamptz) > now() - interval '1 day', first_at > now() - interval '1 day' FROM land_places WHERE parent_id IS NULL`).Scan(&opened, &worded, &p.land.sources, &p.cameSince, &p.cameLately, &p.young); err != nil {
		return fmt.Errorf("reading the land: %w", err)
	}
	p.land.opened, p.land.worded = setOf(opened), setOf(worded)
	p.reader.places[p.land.id] = p.land
	return p.readKids(ctx, []*place{p.land})
}

func setOf(keys []string) map[string]bool {
	set := map[string]bool{}
	for _, k := range keys {
		set[k] = true
	}
	return set
}

type readPlace struct {
	parent string
	*place
}

func (p *pass) places(ctx context.Context, sql string, args ...any) ([]readPlace, error) {
	rows, err := p.tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("reading places: %w", err)
	}
	defer rows.Close()
	var out []readPlace
	for rows.Next() {
		k := readPlace{place: &place{}}
		if err := rows.Scan(&k.parent, &k.id, &k.rung, &k.key, &k.name, &k.namedBy, &k.state, &k.things, &k.shown, &k.split, &k.splitWith, &k.fold, &k.chain); err != nil {
			return nil, fmt.Errorf("reading a place: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// readKids reads the places in each of the given ones.
func (p *pass) readKids(ctx context.Context, of []*place) error {
	var ids []string
	for _, k := range of {
		if !p.read[k] {
			p.read[k] = true
			if !k.added {
				ids = append(ids, k.id)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	kids, err := p.places(ctx, `SELECT parent_id::text, `+placeColumns+` FROM land_places WHERE parent_id = ANY($1::uuid[]) ORDER BY id`, ids)
	if err != nil {
		return err
	}
	for _, k := range kids {
		p.reader.places[k.parent].adopt(k.place)
		p.reader.places[k.id] = k.place
	}
	return nil
}

// revise says that answers about the land differ from before.
func (p *pass) revise(ctx context.Context, differ bool) error {
	if !differ {
		return nil
	}
	if _, err := p.tx.Exec(ctx, `UPDATE land_places SET revision = revision + 1 WHERE parent_id IS NULL`); err != nil {
		return fmt.Errorf("saving that the land changed: %w", err)
	}
	return nil
}

// rename gives the places of data products the names those have now, and says whether any had another.
func (p *pass) rename(ctx context.Context) (renamed bool, err error) {
	rows, err := p.tx.Query(ctx, `SELECT d.id::text, d.name FROM land_places l JOIN data_products d ON d.id::text = l.key WHERE l.rung = '`+rungProduct+`' AND l.state = '`+live+`'`)
	if err != nil {
		return false, fmt.Errorf("reading the names of data products: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return false, fmt.Errorf("reading the name of a data product: %w", err)
		}
		name = shownName(name)
		if k := p.land.liveKid(rungProduct, id); k != nil {
			if k.name != name {
				k.name, k.touched, renamed = name, true, true
			}
		}
	}
	return renamed, rows.Err()
}

// arrive notes the sources that came, and lays the land out again where that is due. In its first day it is whenever it has doubled, so that it doesn't show for good in which order the first sources came. Later it is when a source came and a container holds more than half of everything: one that only grew stays closed.
func (p *pass) arrive(ctx context.Context) error {
	known := setOf(p.land.sources)
	for _, t := range p.inHand {
		if source := sourceOf(t.mrn); !known[source] {
			known[source], p.cameSince, p.cameLately = true, true, true
		}
	}
	if len(known) > len(p.land.sources) {
		if _, err := p.tx.Exec(ctx, `UPDATE land_places SET sources = $1, came_at = now() WHERE parent_id IS NULL`, slices.Sorted(maps.Keys(known))); err != nil {
			return fmt.Errorf("saving which sources there are: %w", err)
		}
	}
	doubled := p.land.things >= settled && p.land.things >= 2*p.land.splitWith
	if (!p.young || !doubled) && (!p.cameLately || !p.cameSince && !doubled || !p.land.overfull()) {
		return nil
	}
	again := &pass{tx: p.tx}
	again.start()
	if err := again.readLand(ctx); err != nil {
		return err
	}
	return again.anew(ctx)
}

// anew works out the whole land. Places that come out as they were keep their ids.
func (p *pass) anew(ctx context.Context) error {
	if _, err := p.tx.Exec(ctx, `DELETE FROM land_changed`); err != nil {
		return fmt.Errorf("forgetting what changed: %w", err)
	}
	if p.land == nil {
		p.land = &place{rung: rungLand, namedBy: bySource, added: true}
		p.land.id = p.reader.id(p.land)
	}
	if err := p.readKids(ctx, slices.Collect(maps.Values(p.land.kids))); err != nil {
		return err
	}
	for _, k := range p.land.kids {
		k.end(open)
	}
	p.land.opened, p.land.worded = nil, nil
	p.land.inside, p.land.tools = nil, map[string][]*place{}
	g, err := gather(ctx, p.tx, p.reader, p.ladder.chains)
	if err != nil {
		return err
	}
	p.ladder.names, p.ladder.gathered = g, g
	if err := p.ladder.lay(ctx, p.land, g.kins); err != nil {
		return err
	}
	p.land.state = growing
	if p.land.things >= settled && len(p.land.living()) >= enough {
		p.land.state = live
	}
	if err := p.write(ctx, g); err != nil {
		return err
	}
	if _, err := p.placeJobs(ctx); err != nil {
		return err
	}
	sources := map[string]bool{}
	for _, k := range g.kins {
		sources[sourceOf(k.mrn)] = true
	}
	if _, err := p.tx.Exec(ctx, `UPDATE land_places SET opened = $1, worded = $2, sources = $3, laid_at = now() WHERE parent_id IS NULL`, slices.Sorted(maps.Keys(p.land.opened)), slices.Sorted(maps.Keys(p.land.worded)), slices.Sorted(maps.Keys(sources))); err != nil {
		return fmt.Errorf("saving how the land is laid out: %w", err)
	}
	return p.revise(ctx, true)
}

// end has a place and all in it fall apart.
func (p *place) end(as string) {
	p.state, p.things, p.split, p.splitWith, p.inside, p.shown, p.touched = as, 0, nil, 0, nil, false, true
	for _, k := range p.kids {
		k.end(as)
	}
}

// lay places everything there is in a land where nothing lies yet.
func (l *ladder) lay(ctx context.Context, land *place, things []*item) error {
	things = slices.SortedFunc(slices.Values(things), byMRN)
	l.all = countAll(things)
	land.things, land.split = 0, nil
	var free []*item
	for _, t := range things {
		if len(t.products) == 0 && !t.lies.holds {
			free = append(free, t)
		}
	}
	l.divide(land, free)
	land.splitWith = l.all
	if err := l.put(ctx, land, things); err != nil {
		return err
	}
	in := map[*place][]*item{}
	for _, t := range append(things, l.found...) {
		if t.counts() {
			land.things += t.count()
		}
		in[t.seat.in] = append(in[t.seat.in], t)
	}
	land.show()
	l.inner = true
	defer func() { l.inner = false }()
	if l.gathered != nil {
		if err := l.gathered.tell(ctx, in); err != nil {
			return err
		}
	}
	for _, k := range land.living() {
		if k.things > large {
			l.divide(k, in[k])
			if err := l.put(ctx, k, in[k]); err != nil {
				return err
			}
			k.show()
		}
	}
	return nil
}

// counts says whether a thing is one of those in the land. A container is not: it is what things are in.
func (t *item) counts() bool { return t.seat.in != nil || !t.lies.holds }

// counted is counts of where it lay before.
func (w *row) counted() bool { return w != nil && (w.place != "" || w.rule != ruleHolds) }

// take takes a thing out of where it lies, to be placed anew or not at all.
func (p *pass) take(t *item) {
	if t.seat.in != nil {
		t.seat.in.lose()
	}
	p.takeInner(t)
	t.seat = seat{}
}

func (p *pass) takeInner(t *item) {
	if t.inner.in != nil {
		t.inner.in.lose()
	}
	t.inner = seat{}
}

func (p *place) lose() { p.things--; p.touched = true }

func (p *pass) hold(t *item) {
	if !t.inHand {
		t.inHand = true
		p.inHand = append(p.inHand, t)
	}
}

// change places the things that changed, those that wait for one of them, and those whose place falls apart by it.
func (p *pass) change(ctx context.Context, ids, mrns []string) error {
	things, err := p.reader.fetch(ctx, "id", ids)
	if err != nil {
		return err
	}
	more, err := p.reader.fetch(ctx, "mrn", mrns)
	if err != nil {
		return err
	}
	things = append(things, more...)
	slices.SortFunc(things, byMRN)
	things = slices.Compact(things)
	if err := p.gone(ctx, ids); err != nil {
		return err
	}
	if err := p.know(ctx, things); err != nil {
		return err
	}
	p.ladder.all = p.land.things
	var loose []*item
	inner := map[*place][]*item{}
	for _, t := range things {
		if !t.ground() || t.lies.part {
			if t.was != nil {
				p.take(t)
				p.lost = append(p.lost, t.id)
				if t.was.counted() {
					p.land.things--
				}
			}
			continue
		}
		p.hold(t)
		if t.lies.holds {
			for _, in := range []*place{p.land, t.seat.in} {
				if in == nil {
					continue
				}
				if k := in.liveKid(rungContainer, t.path().key); k != nil && t.was != nil && !strings.HasPrefix(k.name, shownName(t.path().own)) {
					in.call(k, shownName(t.path().own))
				}
			}
		}
		switch {
		case !t.stays():
			p.take(t)
			loose = append(loose, t)
		case !t.staysInner():
			p.takeInner(t)
			inner[t.seat.in] = append(inner[t.seat.in], t)
		}
	}
	for range 5 {
		if err := p.place(ctx, loose, inner); err != nil {
			return err
		}
		loose, inner = nil, map[*place][]*item{}
		for _, k := range p.land.kids {
			if k.state != live || !k.touched {
				continue
			}
			if k.things < lasting && (k.rung != rungProduct || k.things < 1) {
				left, err := p.members(ctx, k, false)
				if err != nil {
					return err
				}
				if err := p.readKids(ctx, []*place{k}); err != nil {
					return err
				}
				for _, t := range left {
					p.take(t)
				}
				loose = append(loose, left...)
				p.dead = append(p.dead, k.id)
				k.end(gone)
				continue
			}
			for _, in := range k.kids {
				if in.state == live && in.touched && in.things < lasting {
					left, err := p.members(ctx, in, true)
					if err != nil {
						return err
					}
					for _, t := range left {
						p.takeInner(t)
					}
					inner[k] = append(inner[k], left...)
					p.dead = append(p.dead, in.id)
					in.end(gone)
				}
			}
		}
		if len(loose)+len(inner) == 0 {
			break
		}
		slices.SortFunc(loose, byMRN)
	}
	for _, t := range p.inHand {
		if t.was.counted() {
			p.land.things--
		}
		if t.counts() {
			p.land.things++
		}
	}
	p.land.touched = true
	p.land.show()
	for k := range p.read {
		if k != p.land && k.state == live {
			k.show()
		}
	}
	return nil
}

// know reads and works out where things lie by themselves.
func (p *pass) know(ctx context.Context, things []*item) error {
	if err := p.reader.surround(ctx, things); err != nil {
		return err
	}
	var in []*place
	for _, t := range things {
		p.ladder.chains.of(t)
		if t.seat.in != nil {
			in = append(in, t.seat.in)
		}
	}
	if err := p.readKids(ctx, in); err != nil {
		return err
	}
	for _, t := range things {
		// The places in a place are read only now.
		if !t.inHand && t.was != nil {
			t.inner.in = p.reader.places[t.was.inner]
		}
	}
	return p.reader.sizeProducts(ctx, things)
}

// gone takes out the things that are no longer in the catalog.
func (p *pass) gone(ctx context.Context, ids []string) error {
	var missing []string
	for _, id := range ids {
		if p.reader.byID[id] == nil {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	rows, err := p.tx.Query(ctx, `SELECT asset_id, COALESCE(place_id::text, ''), COALESCE(inner_id::text, ''), rule FROM land_members WHERE asset_id = ANY($1)`, missing)
	if err != nil {
		return fmt.Errorf("reading where removed things lay: %w", err)
	}
	var left []*row
	for rows.Next() {
		var id string
		w := &row{}
		if err := rows.Scan(&id, &w.place, &w.inner, &w.rule); err != nil {
			return fmt.Errorf("reading where a removed thing lay: %w", err)
		}
		left = append(left, w)
		p.lost = append(p.lost, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading where removed things lay: %w", err)
	}
	for _, w := range left {
		if w.counted() {
			p.land.things--
		}
		in := p.reader.places[w.place]
		if in == nil {
			continue
		}
		in.lose()
		if err := p.readKids(ctx, []*place{in}); err != nil {
			return err
		}
		if k := p.reader.places[w.inner]; k != nil {
			k.lose()
		}
	}
	return nil
}

// stays says whether a thing still lies where it was put: it does unless something of its own changed. A link that put it there isn't asked for again, and one that is unsorted stays so until a place that it waits for is born.
func (t *item) stays() bool {
	at := t.seat.in
	if at == nil {
		return t.asItWas()
	}
	if at.state != live {
		return false
	}
	if at.rung == rungProduct {
		return slices.Contains(t.products, at.key) && !slices.ContainsFunc(t.products, func(id string) bool { return !slices.Contains(t.was.products, id) })
	}
	if len(t.products) > 0 || t.was.lies != t.lies.deepest() || t.seat.rule != ruleContainer && t.seat.rule != ruleInstalls && t.was.word != t.firstWord() {
		return false
	}
	t.seat.byContainer(t)
	return true
}

// staysInner is stays for the places of its place.
func (t *item) staysInner() bool {
	if t.seat.in == nil || t.seat.in.split == nil {
		return true
	}
	at := t.inner.in
	if t.was.lies != t.lies.deepest() || at != nil && at.state != live || t.inner.rule != ruleContainer && t.inner.rule != ruleInstalls && t.was.word != t.firstWord() {
		return false
	}
	t.inner.byContainer(t)
	return true
}

// byContainer sets why a thing lies in a container, which may be another reason than it was.
func (s *seat) byContainer(t *item) {
	switch {
	case s.rule != ruleContainer && s.rule != ruleInstalls:
	case t.lies.moved:
		s.rule = ruleInstalls
	default:
		s.rule = ruleContainer
	}
}

// place puts loose things in the land, and those and the given others in the places of their places.
func (p *pass) place(ctx context.Context, loose []*item, inner map[*place][]*item) error {
	if len(loose) > 0 {
		waiting, err := p.waiting(ctx, p.land, loose)
		if err != nil {
			return err
		}
		loose = append(loose, waiting...)
		slices.SortFunc(loose, byMRN)
		if err := p.ladder.put(ctx, p.land, loose); err != nil {
			return err
		}
		for _, t := range loose {
			if t.seat.in != nil {
				inner[t.seat.in] = append(inner[t.seat.in], t)
			}
		}
	}
	p.ladder.inner = true
	defer func() { p.ladder.inner = false }()
	if err := p.readKids(ctx, slices.Collect(maps.Keys(inner))); err != nil {
		return err
	}
	for _, at := range slices.SortedFunc(maps.Keys(inner), func(a, b *place) int { return strings.Compare(a.rung+a.key, b.rung+b.key) }) {
		things := inner[at]
		if at.split == nil {
			if at.things <= large {
				continue
			}
			members, err := p.members(ctx, at, false)
			if err != nil {
				return err
			}
			things = members
			p.ladder.divide(at, things)
		} else {
			waiting, err := p.waiting(ctx, at, things)
			if err != nil {
				return err
			}
			things = append(things, waiting...)
			slices.SortFunc(things, byMRN)
		}
		if err := p.ladder.put(ctx, at, things); err != nil {
			return err
		}
	}
	return nil
}

// members returns what lies in a place, or in a place of a place, and holds all of it.
func (p *pass) members(ctx context.Context, at *place, inner bool) ([]*item, error) {
	column := "place_id"
	if inner {
		column = "inner_id"
	}
	rows, err := p.tx.Query(ctx, `SELECT asset_id FROM land_members WHERE `+column+` = $1`, at.id)
	if err != nil {
		return nil, fmt.Errorf("reading what lies in a place: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading what lies in a place: %w", err)
	}
	things, err := p.bring(ctx, ids)
	if err != nil {
		return nil, err
	}
	things = append(things, p.inHand...)
	slices.SortFunc(things, byMRN)
	return slices.DeleteFunc(slices.Compact(things), func(t *item) bool {
		return !inner && t.seat.in != at || inner && t.inner.in != at
	}), nil
}

// bring reads things by their ids and holds those that aren't held yet.
func (p *pass) bring(ctx context.Context, ids []string) ([]*item, error) {
	ids = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(p.lost, id) })
	things, err := p.reader.fetch(ctx, "id", ids)
	if err != nil {
		return nil, err
	}
	fresh := slices.DeleteFunc(slices.Clone(things), func(t *item) bool { return t.inHand })
	if err := p.know(ctx, fresh); err != nil {
		return nil, err
	}
	for _, t := range fresh {
		p.hold(t)
	}
	return things, nil
}

// waiting returns the things that wait for a place in at which the given ones may make. Those that lie in a container around their own meanwhile are taken out of it only when there are enough for their own.
func (p *pass) waiting(ctx context.Context, at *place, things []*item) ([]*item, error) {
	keys, held := map[string]int{}, at.held(things)
	for _, t := range things {
		aims, byWord := at.aims(t, held)
		for _, key := range aims {
			keys[waitKey(at, rungContainer, key)]++
		}
		if stem := firstWord(t.path().own, at.skip()).stem; byWord && stem != "" {
			keys[waitKey(at, rungWord, stem)]++
		}
	}
	rows, err := p.tx.Query(ctx, `SELECT asset_id FROM land_members WHERE waits && $1`, slices.Sorted(maps.Keys(keys)))
	if err != nil {
		return nil, fmt.Errorf("reading what waits for a place: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading what waits for a place: %w", err)
	}
	ids = slices.DeleteFunc(ids, func(id string) bool {
		t := p.reader.byID[id]
		return t != nil && slices.Contains(things, t)
	})
	waiting, err := p.bring(ctx, ids)
	waiting = slices.DeleteFunc(waiting, func(t *item) bool { return at != p.land && t.seat.in != at })
	for _, t := range waiting {
		for _, key := range p.ladder.seatOf(t).waits {
			if keys[key] > 0 {
				keys[key]++
			}
		}
	}
	waiting = slices.DeleteFunc(waiting, func(t *item) bool {
		s := p.ladder.seatOf(t)
		return s.in != nil && !slices.ContainsFunc(s.waits, func(key string) bool { return keys[key] >= born })
	})
	for _, t := range waiting {
		t.waited = t.was != nil
		if at == p.land {
			p.take(t)
		} else {
			p.takeInner(t)
		}
	}
	return waiting, err
}

// errNoPlace is a fault of the pass itself.
var errNoPlace = errors.New("a place holds fewer things than none")

// savePlaces saves the places that are not as they were.
func (p *pass) savePlaces(ctx context.Context) error {
	b := &pgx.Batch{}
	for _, k := range p.land.kids {
		for _, in := range k.kids {
			if in.state == open {
				p.dead = append(p.dead, in.id)
			}
		}
		if k.state == open {
			p.dead = append(p.dead, k.id)
		}
	}
	// Their own places go with them
	if len(p.dead) > 0 {
		b.Queue(`DELETE FROM land_places WHERE id = ANY($1::uuid[])`, p.dead)
	}
	save := func(k *place) error {
		if k.things < 0 {
			return fmt.Errorf("%w: %s", errNoPlace, k.id)
		}
		if !k.touched && !k.added || k.state == gone || k.state == open {
			return nil
		}
		if k.state != live {
			k.shown = false
		}
		var parent *string
		if k.parent != nil {
			parent = &k.parent.id
		}
		b.Queue(`INSERT INTO land_places (id, parent_id, rung, key, name, named_by, state, things, shown, split, split_with, folds, chain) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, named_by = EXCLUDED.named_by, state = EXCLUDED.state, things = EXCLUDED.things, shown = EXCLUDED.shown, split = EXCLUDED.split, split_with = EXCLUDED.split_with, folds = EXCLUDED.folds, chain = EXCLUDED.chain, changed_on = CURRENT_DATE
			WHERE (land_places.name, land_places.state, land_places.things, land_places.shown, land_places.split, land_places.split_with, land_places.folds, land_places.chain) IS DISTINCT FROM (EXCLUDED.name, EXCLUDED.state, EXCLUDED.things, EXCLUDED.shown, EXCLUDED.split, EXCLUDED.split_with, EXCLUDED.folds, EXCLUDED.chain)`,
			k.id, parent, k.rung, k.key, k.name, k.namedBy, k.state, k.things, k.shown, k.split, k.splitWith, k.fold, k.chain)
		return nil
	}
	if p.land.touched || p.land.added {
		if err := save(p.land); err != nil {
			return err
		}
	}
	for _, k := range p.land.kids {
		if err := save(k); err != nil {
			return err
		}
		for _, in := range k.kids {
			if err := save(in); err != nil {
				return err
			}
		}
	}
	if err := p.tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("saving places: %w", err)
	}
	return nil
}

// write saves the places and things that are not as they were, or all that were gathered.
func (p *pass) write(ctx context.Context, all *gathering) error {
	if err := p.savePlaces(ctx); err != nil {
		return err
	}
	if all != nil {
		if _, err := p.tx.Exec(ctx, `DELETE FROM land_members`); err != nil {
			return fmt.Errorf("clearing where things lay: %w", err)
		}
		return all.save(ctx)
	}
	p.inHand = slices.DeleteFunc(p.inHand, func(t *item) bool { return t.was != nil && t.was.same(t.row()) })
	ids := append(slices.Clone(p.lost), idsOf(p.inHand)...)
	if len(ids) == 0 {
		return nil
	}
	if _, err := p.tx.Exec(ctx, `DELETE FROM land_members WHERE asset_id = ANY($1)`, ids); err != nil {
		return fmt.Errorf("clearing where things lay: %w", err)
	}
	if _, err := p.tx.CopyFrom(ctx, pgx.Identifier{"land_members"}, []string{"asset_id", "place_id", "inner_id", "rule", "inner_rule", "through_id", "inner_through_id", "lies", "word", "products", "waits"},
		pgx.CopyFromSlice(len(p.inHand), func(i int) ([]any, error) {
			t := p.inHand[i]
			w := t.row()
			return []any{t.id, orNull(w.place), orNull(w.inner), w.rule, w.innerRule, orNull(w.through), orNull(w.innerThrough), w.lies, w.word, w.products, w.waits}, nil
		})); err != nil {
		return fmt.Errorf("saving where things lie: %w", err)
	}
	return nil
}

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// row is what is stored of where a thing lies.
func (t *item) row() *row {
	w := &row{rule: t.seat.rule, innerRule: t.inner.rule, through: t.seat.through, innerThrough: t.inner.through, lies: t.lies.deepest(), word: t.firstWord(), products: t.products, waits: append(slices.Clone(t.seat.waits), t.inner.waits...)}
	if len(w.waits) == 0 {
		w.waits = nil
	}
	if t.seat.in != nil {
		w.place = t.seat.in.id
	} else if t.lies.holds {
		w.rule = ruleHolds
	}
	if t.inner.in != nil {
		w.inner = t.inner.in.id
	}
	return w
}

func (w *row) same(o *row) bool {
	return w.place == o.place && w.inner == o.inner && w.rule == o.rule && w.innerRule == o.innerRule && w.through == o.through && w.innerThrough == o.innerThrough && w.lies == o.lies && w.word == o.word && slices.Equal(w.products, o.products) && slices.Equal(w.waits, o.waits)
}
