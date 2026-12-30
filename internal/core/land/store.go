package land

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
)

// ErrNotFound is of a place that isn't there, or that the viewer sees nothing in. The two are not told apart.
var ErrNotFound = errors.New("place not found")

const (
	// partMost is how many things somebody who sees a part of the catalog may see for places to be worked out for them. Theirs are worked out at each request from those things alone, so that no name, number or order tells of the others.
	partMost = 20000
	// partsAtOnce is how many of those are worked out at a time.
	partsAtOnce = 2
	// MostThings is how many things of a place are listed at once.
	MostThings = 200
	// MostWhere is how many things are looked up at once.
	MostWhere = 100
)

// The states of an overview.
const (
	Ready = "ready"
	// Pending is before the land is first worked out.
	Pending = "pending"
	// TooMany is when more things are seen than places are worked out for.
	TooMany = "too_many"
)

// Overview is the land: its largest places, with the largest of theirs.
type Overview struct {
	State string `json:"state" enums:"ready,pending,too_many"`
	// Things is how many things there are, in places or not.
	Things int     `json:"things"`
	Places []Place `json:"places"`
	More   More    `json:"more"`
	// Unsorted is how many things are in no place.
	Unsorted int `json:"unsorted"`
} // @name LandOverview

// More counts the places that are not listed, and the things in them.
type More struct {
	Places int `json:"places"`
	Things int `json:"things"`
} // @name LandMore

// Place is a part of the land.
type Place struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// NamedBy is who gave it its name. Only a person's is a title: any other quotes what things are called at their source.
	NamedBy string `json:"named_by" enums:"person,source,marmot"`
	// Rule is what makes it a place: a data product, a container or a word that names begin with.
	Rule   string  `json:"rule" enums:"product,container,word"`
	Things int     `json:"things"`
	Places []Place `json:"places"`
} // @name LandPlace

// Inside is one place with the things in it.
type Inside struct {
	Place
	More More `json:"more"`
	// Unsorted is how many of its things are in none of its places, when it has places.
	Unsorted int     `json:"unsorted"`
	Members  []Thing `json:"members"`
	// Next is the "after" that lists the things that follow, when there are more.
	Next string `json:"next,omitempty"`
} // @name LandPlaceDetails

// Thing is an asset in a place.
type Thing struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	MRN  string `json:"mrn"`
	// Rule is why it is there: a data product or a container it is in, the container of all that it installs, the first word of its name, or something it names that is there.
	Rule string `json:"rule" enums:"product,container,installs,word,names"`
	// Through is the id of what it names, when that is why.
	Through string `json:"through,omitempty"`
} // @name LandThing

// Where says in which places things lie, in the order asked for.
type Where struct {
	Things []Whereabouts `json:"things"`
} // @name LandWhere

// Whereabouts is the place of one asset, and the place within that when it lies in one.
type Whereabouts struct {
	ID    string `json:"id"`
	Place string `json:"place"`
	Inner string `json:"inner,omitempty"`
} // @name LandWhereabouts

// Store reads the land as somebody sees it.
type Store struct {
	db    *pgxpool.Pool
	sight sight.Sight
	parts chan struct{}
}

func NewStore(db *pgxpool.Pool, s sight.Sight) *Store {
	return &Store{db: db, sight: s, parts: make(chan struct{}, partsAtOnce)}
}

// Overview returns the land.
func (s *Store) Overview(ctx context.Context, viewer auth.Principal) (*Overview, error) {
	land, part, err := s.whole(ctx, viewer)
	if err != nil || land == nil {
		return &Overview{State: Pending, Places: []Place{}}, err
	}
	if part != nil && part.tooMany {
		return &Overview{State: TooMany, Places: []Place{}}, nil
	}
	if part == nil {
		if err := s.fill(ctx, land, true); err != nil {
			return nil, err
		}
	}
	o := &Overview{State: Ready, Things: land.things}
	o.Places, o.More, o.Unsorted = land.view(2)
	return o, nil
}

// Place returns one place and the things in it, in the order of their ids, from the one that follows after.
func (s *Store) Place(ctx context.Context, viewer auth.Principal, id, after string, limit int) (*Inside, error) {
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		return nil, ErrNotFound
	}
	land, part, err := s.whole(ctx, viewer)
	if err != nil {
		return nil, err
	}
	if land == nil || land.id == id || part != nil && part.tooMany {
		return nil, ErrNotFound
	}
	limit = min(max(limit, 1), MostThings)
	var at *place
	var members []Thing
	if part != nil {
		if at = part.places[id]; at == nil || at.state != live {
			return nil, ErrNotFound
		}
		members = part.membersOf(at, after, limit+1)
	} else {
		if at, err = s.one(ctx, id); err != nil {
			return nil, err
		}
		if err := s.fill(ctx, at, false); err != nil {
			return nil, err
		}
		if members, err = s.membersOf(ctx, id, after, limit+1); err != nil {
			return nil, err
		}
	}
	in := &Inside{Place: at.shownAs(), Members: members}
	if len(in.Members) > limit {
		in.Members = in.Members[:limit]
		in.Next = in.Members[limit-1].ID
	}
	in.Places, in.More, in.Unsorted = at.view(1)
	if at.split == nil {
		in.Unsorted = 0
	}
	return in, nil
}

// Where looks up where assets lie. One that is hidden, gone or in no place is left out, and which of those it is isn't told.
func (s *Store) Where(ctx context.Context, viewer auth.Principal, ids []string) (*Where, error) {
	land, part, err := s.whole(ctx, viewer)
	if err != nil {
		return nil, err
	}
	found := map[string]Whereabouts{}
	switch {
	case land == nil || part != nil && part.tooMany:
	case part != nil:
		for _, t := range part.things {
			if t.seat.in == nil {
				continue
			}
			at := Whereabouts{ID: t.id, Place: t.seat.in.id}
			if t.inner.in != nil {
				at.Inner = t.inner.in.id
			}
			found[t.id] = at
		}
	default:
		rows, err := s.db.Query(ctx, `SELECT a.id, m.place_id::text, COALESCE(m.inner_id::text, '') FROM land_members m JOIN assets a ON a.id = m.asset_id WHERE m.asset_id = ANY($1) AND m.place_id IS NOT NULL`, ids)
		if err != nil {
			return nil, fmt.Errorf("reading where things lie: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var at Whereabouts
			if err := rows.Scan(&at.ID, &at.Place, &at.Inner); err != nil {
				return nil, fmt.Errorf("reading where a thing lies: %w", err)
			}
			found[at.ID] = at
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("reading where things lie: %w", err)
		}
	}
	out := &Where{Things: []Whereabouts{}}
	for _, id := range ids {
		if at, ok := found[id]; ok {
			out.Things = append(out.Things, at)
			delete(found, id)
		}
	}
	return out, nil
}

// whole returns the land itself, nil before there is one, and for somebody who sees a part of the catalog that part.
func (s *Store) whole(ctx context.Context, viewer auth.Principal) (*place, *part, error) {
	land := &place{state: live}
	if err := s.db.QueryRow(ctx, `SELECT id::text, things FROM land_places WHERE parent_id IS NULL`).Scan(&land.id, &land.things); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, fmt.Errorf("reading the land: %w", err)
	}
	all, err := s.sight.SeesEverything(ctx, viewer)
	if err != nil {
		return nil, nil, fmt.Errorf("asking what may be seen: %w", err)
	}
	if all {
		return land, nil, nil
	}
	p, err := s.part(ctx, viewer, land.id)
	if err != nil {
		return nil, nil, err
	}
	return p.land, p, nil
}

const viewColumns = `p.id::text, p.rung, p.key, p.name, p.named_by, p.state, p.things, p.shown, p.split`

func scanView(row pgx.Row, more ...any) (*place, error) {
	k := &place{}
	return k, row.Scan(append([]any{&k.id, &k.rung, &k.key, &k.name, &k.namedBy, &k.state, &k.things, &k.shown, &k.split}, more...)...)
}

func (s *Store) one(ctx context.Context, id string) (*place, error) {
	k, err := scanView(s.db.QueryRow(ctx, `SELECT `+viewColumns+` FROM land_places p WHERE p.id = $1 AND p.state = '`+live+`' AND p.parent_id IS NOT NULL`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a place: %w", err)
	}
	return k, nil
}

// fill reads the places in one, and those in each that is shown when inner.
func (s *Store) fill(ctx context.Context, at *place, inner bool) error {
	known, of := map[string]*place{at.id: at}, []string{at.id}
	for len(of) > 0 {
		rows, err := s.db.Query(ctx, `SELECT `+viewColumns+`, p.parent_id::text FROM land_places p WHERE p.parent_id = ANY($1::uuid[]) AND p.state = '`+live+`'`, of)
		if err != nil {
			return fmt.Errorf("reading places: %w", err)
		}
		of = nil
		for rows.Next() {
			var parent string
			k, err := scanView(rows, &parent)
			if err != nil {
				rows.Close()
				return fmt.Errorf("reading a place: %w", err)
			}
			known[parent].adopt(k)
			if inner && parent == at.id && k.shown && k.split != nil {
				known[k.id] = k
				of = append(of, k.id)
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("reading places: %w", err)
		}
	}
	return nil
}

func (s *Store) membersOf(ctx context.Context, id, after string, limit int) ([]Thing, error) {
	rows, err := s.db.Query(ctx, `
		SELECT * FROM (
			(SELECT a.id, a.name, a.type, a.mrn, m.rule, COALESCE(m.through_id, '') FROM land_members m JOIN assets a ON a.id = m.asset_id WHERE m.place_id = $1 AND m.asset_id > $2 ORDER BY m.asset_id LIMIT $3)
			UNION ALL
			(SELECT a.id, a.name, a.type, a.mrn, m.inner_rule, COALESCE(m.inner_through_id, '') FROM land_members m JOIN assets a ON a.id = m.asset_id WHERE m.inner_id = $1 AND m.asset_id > $2 ORDER BY m.asset_id LIMIT $3)
		) t ORDER BY 1`, id, after, limit)
	if err != nil {
		return nil, fmt.Errorf("reading what lies in a place: %w", err)
	}
	defer rows.Close()
	out := []Thing{}
	for rows.Next() {
		var t Thing
		if err := rows.Scan(&t.ID, &t.Name, &t.Type, &t.MRN, &t.Rule, &t.Through); err != nil {
			return nil, fmt.Errorf("reading what lies in a place: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (p *place) shownAs() Place {
	return Place{ID: p.id, Name: p.name, NamedBy: p.namedBy, Rule: p.rung, Things: p.things, Places: []Place{}}
}

// view lists the places of p that are shown, so many levels deep, and counts the others and the things in none.
func (p *place) view(levels int) ([]Place, More, int) {
	places, more, unsorted := []Place{}, More{}, p.things
	for _, k := range p.living() {
		unsorted -= k.things
		if !k.shown {
			more.Places++
			more.Things += k.things
			continue
		}
		v := k.shownAs()
		if levels > 1 {
			v.Places, _, _ = k.view(levels - 1)
		}
		places = append(places, v)
	}
	return places, more, max(unsorted, 0)
}

// part is the land of somebody who sees a part of the catalog.
type part struct {
	land    *place
	things  []*item
	places  map[string]*place
	tooMany bool
}

// part works out a land from what the viewer sees. Its ids are derived from the land's own, which nobody is shown, so they are lasting and say nothing.
func (s *Store) part(ctx context.Context, viewer auth.Principal, secret string) (*part, error) {
	select {
	case s.parts <- struct{}{}:
		defer func() { <-s.parts }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	p := &part{land: &place{rung: rungLand, state: live}, places: map[string]*place{}}
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		r := newReader(tx)
		r.newID = func(k *place) string {
			var path []string
			for at := k; at != nil && at.rung != rungLand; at = at.parent {
				path = append(path, at.rung, at.key)
			}
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(strings.Join(path, "\x00")))
			id := uuid.UUID(mac.Sum(nil)[:16])
			id[6], id[8] = id[6]&0x0f|0x80, id[8]&0x3f|0x80
			return id.String()
		}
		few, err := r.readAll(ctx, func(ids []string) (map[string]bool, error) { return s.sight.Sees(ctx, viewer, ids) }, partMost)
		if err != nil || !few {
			p.tooMany = !few
			return err
		}
		l := &ladder{names: r, chains: chains{}}
		for _, t := range r.byID {
			if t.ground() && !l.chains.of(t).part {
				t.inHand = true
				p.things = append(p.things, t)
			}
		}
		return l.lay(ctx, p.land, p.things)
	})
	if err != nil {
		return nil, fmt.Errorf("working out the land that somebody sees: %w", err)
	}
	slices.SortFunc(p.things, func(a, b *item) int { return strings.Compare(a.id, b.id) })
	for _, k := range p.land.kids {
		p.places[k.id] = k
		for _, in := range k.kids {
			p.places[in.id] = in
		}
	}
	return p, nil
}

func (p *part) membersOf(at *place, after string, limit int) []Thing {
	out := []Thing{}
	for _, t := range p.things {
		if len(out) == limit {
			break
		}
		where := t.seat
		if t.inner.in == at {
			where = t.inner
		}
		if where.in == at && t.id > after {
			out = append(out, Thing{ID: t.id, Name: t.name, Type: t.kind, MRN: t.mrn, Rule: where.rule, Through: where.through})
		}
	}
	return out
}
