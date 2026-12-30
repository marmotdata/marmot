package land

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	// Pending is while there are things and none is placed yet, as after a first import.
	Pending = "pending"
	// TooMany is when more things are seen than places are worked out for.
	TooMany = "too_many"
)

// Overview is the land: its largest places, with the largest of theirs.
type Overview struct {
	State string `json:"state" enums:"ready,pending,too_many"`
	// Working is set while the catalog has things that were never placed, so that asking again soon tells more.
	Working bool `json:"working,omitempty"`
	// Things is how many things there are, in places or not.
	Things int     `json:"things"`
	Places []Place `json:"places"`
	More   More    `json:"more"`
	// Unsorted is how many things are in no place.
	Unsorted int `json:"unsorted"`
	// Known is how many of the things are understood. Like every number that isn't known, it is left out until it is.
	Known *int `json:"known,omitempty"`
	Level
} // @name LandOverview

// Level is what is known of the land, or of one place, beside its places.
type Level struct {
	Reads Reads `json:"reads"`
	// Ties are the places, or the things of a place without places, that are linked: the ids of both, how near they belong from 0 to 1, the number of links in steps from 1 to 4 for 1, 10, 100 and 1,000, and "install" when all of them only say what is installed by, from or after what.
	Ties [][]any `json:"ties,omitempty"`
	// Reach says for each place where the things lie that rest on it: the id of a place, or of one and a place in it with a slash between, and how many.
	Reach map[string][][]any `json:"reach,omitempty"`
	// Out is Reach for the places outside this one.
	Out map[string][][]any `json:"out,omitempty"`
}

// Reads says what the sources tell of at all.
type Reads struct {
	// Need is set when any link that was read says that a thing stops with another. Without it nothing is known of what rests on what.
	Need bool `json:"need"`
} // @name LandReads

// Resting is what rests on a place or a thing.
type Resting struct {
	// Depend is how many things outside it would stop if it did, through at most 8 steps. It is left out when nothing that was read could say.
	Depend *int `json:"depend,omitempty"`
	// DependSteps is how many steps away the last of them is, and DependUsed how many of them a person opened or queried in the last 30 days.
	DependSteps int  `json:"depend_steps,omitempty"`
	DependUsed  *int `json:"depend_used,omitempty"`
	// Height is log10(1 + depend) / 6, the same for every catalog.
	Height *float64 `json:"height,omitempty"`
}

// Unclear is one reason for which things aren't understood.
type Unclear struct {
	// Reason is what they lack that most things of their type have, or unread for a thing that names one no source listed.
	Reason string `json:"reason" enums:"link,origin,description,owner,fact,unread"`
	Things int    `json:"things"`
} // @name LandUnclear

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
	// Known is how many of its things are understood, Fog the share that isn't, and Unclear why not. One thing may lack several.
	Known   *int      `json:"known,omitempty"`
	Fog     *float64  `json:"fog,omitempty"`
	Unclear []Unclear `json:"unclear,omitempty"`
	Resting
	// Inside is how many things of the place around it would stop if it did, where Depend leaves those out, and Relief how high that lets it stand: always under the lowest height.
	Inside *int     `json:"inside,omitempty"`
	Relief *float64 `json:"relief,omitempty"`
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
	Level
} // @name LandPlaceDetails

// Thing is an asset in a place.
type Thing struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	MRN  string `json:"mrn"`
	// Rule is why it is there: a data product or a container it is in, the container of all that it installs, the first word of its name, something it names that is there, or, of a job, that all it writes is there, or all it reads when it writes nothing.
	Rule string `json:"rule" enums:"product,container,installs,word,names,writes,reads"`
	// Through is the id of what it names, writes or reads, when that is why.
	Through string `json:"through,omitempty"`
	// Fog is 1 for a thing that isn't understood and 0 for one that is, and Lacks why. They are told, as what rests on it is, of the things of a place on which most rests, which are listed first.
	Fog   *int     `json:"fog,omitempty"`
	Lacks []string `json:"lacks,omitempty"`
	Resting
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
	// What others see is placed for each answer, so for them nothing is left to do, and that there is more isn't told
	if part == nil {
		if o.Working, err = s.working(ctx); err != nil {
			return nil, err
		}
		if o.Working && o.Things == 0 {
			o.State = Pending
		}
	}
	o.Places, o.More, o.Unsorted = land.view(2)
	o.Level = land.level()
	if land.marks != nil {
		known := max(0, o.Things-o.Unsorted-land.marks.Unclear)
		o.Known = &known
	}
	return o, nil
}

// working says whether a source listed things that no pass has looked at yet.
func (s *Store) working(ctx context.Context) (yes bool, err error) {
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM land_changed c JOIN assets a ON a.id = c.asset_id
		WHERE NOT a.is_stub AND split_part(split_part(a.mrn, '/', 5), '@', 1) <> 'marmot' AND NOT EXISTS (SELECT 1 FROM land_members m WHERE m.asset_id = a.id))`).Scan(&yes); err != nil {
		return false, fmt.Errorf("reading what waits to be placed: %w", err)
	}
	return yes, nil
}

// Revision returns what stands for all that somebody who sees everything is told of the land, and is another once any of it differs. It is empty for anybody else, and before there is a land.
func (s *Store) Revision(ctx context.Context, viewer auth.Principal) (string, error) {
	all, err := s.sight.SeesEverything(ctx, viewer)
	if err != nil {
		return "", fmt.Errorf("asking what may be seen: %w", err)
	}
	if !all {
		return "", nil
	}
	var land string
	var revision int64
	if err := s.db.QueryRow(ctx, `SELECT id::text, revision FROM land_places WHERE parent_id IS NULL`).Scan(&land, &revision); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("reading the revision of the land: %w", err)
	}
	working, err := s.working(ctx)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(land))
	_, _ = fmt.Fprint(mac, "revision ", revision, working)
	return hex.EncodeToString(mac.Sum(nil)[:16]), nil
}

// Place returns one place and the things in it, those told of by themselves first and then in the order of their ids, from the one that follows after.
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
		if members, err = s.membersOf(ctx, at, after, limit+1); err != nil {
			return nil, err
		}
	}
	at.tell(members)
	in := &Inside{Place: at.shownAs(false), Members: members, Level: at.level()}
	if at.marks == nil && land.marks != nil {
		// Nothing was worked out of it, which doesn't say that nothing could be
		in.Reads.Need = land.marks.Told
	}
	if at.named != nil {
		ids := map[string]string{}
		for _, t := range members {
			ids[t.MRN] = t.ID
		}
		in.Ties = nearness(at.named.Ties, ids)
	}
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

// wholeOf finds where the thing lies that a is part of: of several the first by MRN, as whole does.
var wholeOf = `SELECT m.place_id, m.inner_id FROM lineage_edges e JOIN assets o ON o.mrn = e.source_mrn LEFT JOIN land_members m ON m.asset_id = o.id
	WHERE e.target_mrn = a.mrn AND e.type = '` + contains + `' AND e.origin <> 'observed' AND o.id <> a.id AND NOT o.is_stub AND lower(o.type) IN (` + quote(wholes) + `) ORDER BY o.mrn COLLATE "C" LIMIT 1`

// Where looks up where assets lie, a part where its whole does. One that is hidden, gone or in no place is left out, and which of those it is isn't told.
func (s *Store) Where(ctx context.Context, viewer auth.Principal, ids []string) (*Where, error) {
	land, part, err := s.whole(ctx, viewer)
	if err != nil {
		return nil, err
	}
	found := map[string]Whereabouts{}
	switch {
	case land == nil || part != nil && part.tooMany:
	case part != nil:
		for _, t := range slices.Concat(part.things, part.parts) {
			lies := t
			if t.lies.part {
				lies = t.whole()
			}
			if lies == nil || lies.seat.in == nil {
				continue
			}
			at := Whereabouts{ID: t.id, Place: lies.seat.in.id}
			if lies.inner.in != nil {
				at.Inner = lies.inner.in.id
			}
			found[t.id] = at
		}
	default:
		rows, err := s.db.Query(ctx, `
			SELECT a.id, m.place_id::text, COALESCE(m.inner_id::text, '') FROM land_members m JOIN assets a ON a.id = m.asset_id WHERE m.asset_id = ANY($1) AND m.place_id IS NOT NULL
			UNION ALL SELECT a.id, w.place_id::text, COALESCE(w.inner_id::text, '') FROM assets a, LATERAL (`+wholeOf+`) w WHERE a.id = ANY($1) AND w.place_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM land_members m WHERE m.asset_id = a.id)`, ids)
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
	land := &place{rung: rungLand, state: live}
	var stored *string
	if err := s.db.QueryRow(ctx, `SELECT id::text, things, marks::text FROM land_places WHERE parent_id IS NULL`).Scan(&land.id, &land.things, &stored); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, fmt.Errorf("reading the land: %w", err)
	}
	if err := land.read(stored, nil); err != nil {
		return nil, nil, err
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
	var stored, singly *string
	k, err := scanView(s.db.QueryRow(ctx, `SELECT `+viewColumns+`, p.marks::text, p.named::text FROM land_places p WHERE p.id = $1 AND p.state = '`+live+`' AND p.parent_id IS NOT NULL`, id), &stored, &singly)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a place: %w", err)
	}
	return k, k.read(stored, singly)
}

// fill reads the places in one, and those in each that is shown when inner.
func (s *Store) fill(ctx context.Context, at *place, inner bool) error {
	known, of := map[string]*place{at.id: at}, []string{at.id}
	for len(of) > 0 {
		rows, err := s.db.Query(ctx, `SELECT `+viewColumns+`, p.marks::text, p.parent_id::text FROM land_places p WHERE p.parent_id = ANY($1::uuid[]) AND p.state = '`+live+`'`, of)
		if err != nil {
			return fmt.Errorf("reading places: %w", err)
		}
		of = nil
		for rows.Next() {
			var parent string
			var stored *string
			k, err := scanView(rows, &stored, &parent)
			if err == nil {
				err = k.read(stored, nil)
			}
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

// membersOf lists the things of a place. Those told of by themselves come first, in their order.
func (s *Store) membersOf(ctx context.Context, at *place, after string, limit int) ([]Thing, error) {
	const read = `SELECT a.id, a.name, a.type, a.mrn, CASE WHEN m.place_id = $1 THEN m.rule ELSE m.inner_rule END, COALESCE(CASE WHEN m.place_id = $1 THEN m.through_id ELSE m.inner_through_id END, '') FROM land_members m JOIN assets a ON a.id = m.asset_id `
	collect := func(sql string, args ...any) ([]Thing, error) {
		rows, err := s.db.Query(ctx, sql, args...)
		if err != nil {
			return nil, fmt.Errorf("reading what lies in a place: %w", err)
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Thing, error) {
			var t Thing
			err := row.Scan(&t.ID, &t.Name, &t.Type, &t.MRN, &t.Rule, &t.Through)
			return t, err
		})
		if err != nil {
			return nil, fmt.Errorf("reading what lies in a place: %w", err)
		}
		return found, nil
	}
	first := at.alone()
	out, err := collect(read+`WHERE a.mrn = ANY($2) AND $1 IN (m.place_id, m.inner_id) ORDER BY array_position($2, a.mrn::text)`, at.id, first)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(out, func(t Thing) bool { return t.ID == after }); i >= 0 {
		out, after = out[i+1:], ""
	} else if after != "" {
		out = []Thing{}
	}
	if len(out) >= limit {
		return out[:limit], nil
	}
	rest, err := collect(`(`+read+`WHERE m.place_id = $1 AND m.asset_id > $2 AND a.mrn <> ALL($4) ORDER BY m.asset_id LIMIT $3) UNION ALL (`+read+`WHERE m.inner_id = $1 AND m.asset_id > $2 AND a.mrn <> ALL($4) ORDER BY m.asset_id LIMIT $3) ORDER BY 1`, at.id, after, limit-len(out), first)
	if err != nil {
		return nil, err
	}
	return append(out, rest...), nil
}

// alone are the MRNs of the things of a place that are told of by themselves.
func (p *place) alone() []string {
	out := []string{}
	if p.named != nil {
		for _, t := range p.named.Things {
			out = append(out, t.MRN)
		}
	}
	return out
}

// view lists the places of p that are shown, so many levels deep, and counts the others and the things in none.
func (p *place) view(levels int) ([]Place, More, int) { return p.list(levels, false) }

func (p *place) list(levels int, part bool) ([]Place, More, int) {
	places, more, unsorted := []Place{}, More{}, p.things
	for _, k := range p.living() {
		unsorted -= k.things
		if !k.shown {
			more.Places++
			more.Things += k.things
			continue
		}
		v := k.shownAs(part)
		if levels > 1 {
			v.Places, _, _ = k.list(levels-1, true)
		}
		places = append(places, v)
	}
	return places, more, max(unsorted, 0)
}

// part is the land of somebody who sees a part of the catalog.
type part struct {
	land   *place
	things []*item
	// parts are the things that are part of another, and lie where that does.
	parts   []*item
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
		// A plan made for any number of MRNs reads every link there is
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_custom_plan`); err != nil {
			return err
		}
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
			switch {
			case !t.ground():
			case l.chains.of(t).part:
				p.parts = append(p.parts, t)
			default:
				t.inHand = true
				p.things = append(p.things, t)
			}
		}
		if err := l.lay(ctx, p.land, p.things); err != nil {
			return err
		}
		if err := l.jobsByData(ctx, tx, p.land, p.things, r.byMRN); err != nil {
			return err
		}
		shown := func(k *place) *place {
			if k == nil || !k.shown {
				return nil
			}
			return k
		}
		w, err := readWeb(ctx, tx, r.mrns(), func(m, _, _ string, _ bool) (bool, bool, *place, *place) {
			t := r.byMRN[m]
			in, inside := shown(t.seat.in), shown(t.inner.in)
			if in == nil {
				inside = nil
			}
			return true, t.inHand && t.counts(), in, inside
		})
		if err != nil {
			return err
		}
		w.mark(p.land)
		return nil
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
	first, byMRN := at.alone(), map[string]Thing{}
	var out []Thing
	for _, t := range p.things {
		where := t.seat
		if t.inner.in == at {
			where = t.inner
		}
		if where.in != at {
			continue
		}
		shown := Thing{ID: t.id, Name: t.name, Type: t.kind, MRN: t.mrn, Rule: where.rule, Through: where.through}
		if slices.Contains(first, t.mrn) {
			byMRN[t.mrn] = shown
		} else {
			out = append(out, shown)
		}
	}
	for i := len(first) - 1; i >= 0; i-- {
		out = slices.Insert(out, 0, byMRN[first[i]])
	}
	if i := slices.IndexFunc(out, func(t Thing) bool { return t.ID == after }); i >= 0 {
		out = out[i+1:]
	} else if after != "" {
		out = nil
	}
	return append([]Thing{}, out[:min(len(out), limit)]...)
}
