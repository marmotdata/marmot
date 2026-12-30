package land

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// piece is how many things are read at a time while the whole land is worked out.
const piece = 5000

// gathering works out the land of a whole catalog without holding its things. Those that lie alike, with the same containers, data products and first word, are one item here, their kin, and the database keeps which kin each thing is of.
type gathering struct {
	*reader
	tx     pgx.Tx
	chains chains
	kins   []*item
	byKey  map[kinKey]int
	// words has a number for each second word, of which there may be as many as there are things.
	words   []word
	byWord  map[word]int
	numbers map[*item]int
}

type kinKey struct {
	lies         string
	depth        int
	moved, holds bool
	products     string
	written      string
}

// gather reads every thing in pieces and lists its kin.
func gather(ctx context.Context, tx pgx.Tx, r *reader, c chains) (*gathering, error) {
	g := &gathering{reader: r, tx: tx, chains: c, byKey: map[kinKey]int{}, words: []word{{}}, byWord: map[word]int{{}: 0}, numbers: map[*item]int{}}
	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE land_lying (asset_id VARCHAR(255) NOT NULL, kin INTEGER NOT NULL, word INTEGER NOT NULL, through_id VARCHAR(255), inner_through_id VARCHAR(255)) ON COMMIT DROP;
		CREATE TEMP TABLE land_named (asset_id VARCHAR(255) NOT NULL, kin INTEGER NOT NULL, through_id VARCHAR(255) NOT NULL) ON COMMIT DROP;
		CREATE TEMP TABLE land_kin (kin INTEGER NOT NULL, place_id UUID, inner_id UUID, rule TEXT NOT NULL, inner_rule TEXT NOT NULL, lies TEXT NOT NULL, word TEXT NOT NULL, products TEXT[], waits TEXT[]) ON COMMIT DROP`); err != nil {
		return nil, fmt.Errorf("making room to work the land out: %w", err)
	}
	for after := ""; ; {
		rows, err := tx.Query(ctx, `SELECT id FROM assets WHERE id > $1 ORDER BY id LIMIT $2`, after, piece)
		if err != nil {
			return nil, fmt.Errorf("reading things: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("reading things: %w", err)
		}
		if len(ids) == 0 {
			break
		}
		after = ids[len(ids)-1]
		if err := g.piece(ctx, ids); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `CREATE INDEX ON land_lying (kin, asset_id); CREATE INDEX ON land_lying (asset_id); ANALYZE land_lying`); err != nil {
		return nil, fmt.Errorf("making room to work the land out: %w", err)
	}
	return g, r.sizeProducts(ctx, g.kins)
}

func (g *gathering) piece(ctx context.Context, ids []string) error {
	g.forget()
	things, err := g.fetch(ctx, "id", ids)
	if err != nil {
		return err
	}
	if err := g.surround(ctx, things); err != nil {
		return err
	}
	var lying [][]any
	for _, t := range things {
		if !t.ground() || g.chains.of(t).part {
			continue
		}
		first := t.word("")
		kin := g.kin(t, first)
		second, ok := g.byWord[t.word(first.stem)]
		if !ok {
			second = len(g.words)
			g.words = append(g.words, t.word(first.stem))
			g.byWord[g.words[second]] = second
		}
		lying = append(lying, []any{t.id, kin, second})
	}
	if _, err := g.tx.CopyFrom(ctx, pgx.Identifier{"land_lying"}, []string{"asset_id", "kin", "word"}, pgx.CopyFromRows(lying)); err != nil {
		return fmt.Errorf("listing how things lie: %w", err)
	}
	return nil
}

// forget drops the things that were read.
func (r *reader) forget() { r.byMRN, r.byID = map[string]*item{}, map[string]*item{} }

// kin counts a thing with those that lie as it does and returns their number.
func (g *gathering) kin(t *item, first word) int {
	key := kinKey{t.lies.deepest(), len(t.lies.chain), t.lies.moved, t.lies.holds, strings.Join(t.products, " "), first.written}
	i, ok := g.byKey[key]
	if !ok {
		i = g.add(&item{id: strings.Clone(t.id), mrn: strings.Clone(t.mrn), lies: t.lies, products: t.products, settled: true, inHand: true, first: &word{strings.Clone(first.written), strings.Clone(first.stem)}})
		key.written = g.kins[i].first.written
		g.byKey[key] = i
	}
	k := g.kins[i]
	k.n++
	// The first of them by MRN stands for all where one has to be asked
	if t.mrn < k.mrn {
		k.id, k.mrn = strings.Clone(t.id), strings.Clone(t.mrn)
	}
	return i
}

func (g *gathering) add(k *item) int {
	g.kins, g.numbers[k] = append(g.kins, k), len(g.kins)
	return len(g.kins) - 1
}

// apart makes kin of some of a kin's things, which are no longer counted with it.
func (g *gathering) apart(k *item, n int) *item {
	c := *k
	c.n = n
	k.n -= n
	g.add(&c)
	return &c
}

func (g *gathering) spell(ctx context.Context, key string, of *item) (string, error) {
	g.forget()
	things, err := g.fetch(ctx, "id", []string{of.id})
	if err != nil {
		return "", err
	}
	if err := g.surround(ctx, things); err != nil {
		return "", err
	}
	g.chains.of(things[0])
	return g.reader.spell(ctx, key, things[0])
}

// tell parts the things of large places of a word by their second word, as all of them begin with the first.
func (g *gathering) tell(ctx context.Context, in map[*place][]*item) error {
	at := map[int]*place{}
	for p, things := range in {
		if p == nil || p.rung != rungWord || p.things <= large {
			continue
		}
		for _, k := range things {
			if k.first.stem == p.key {
				at[g.numbers[k]] = p
			}
		}
	}
	if len(at) == 0 {
		return nil
	}
	rows, err := g.tx.Query(ctx, `SELECT kin, word, count(*) FROM land_lying WHERE kin = ANY($1) GROUP BY 1, 2 ORDER BY 1, 2`, slices.Sorted(maps.Keys(at)))
	if err != nil {
		return fmt.Errorf("counting second words: %w", err)
	}
	var was, words, now []int
	var kin, second, n int
	if _, err := pgx.ForEachRow(rows, []any{&kin, &second, &n}, func() error {
		k := g.kins[kin]
		if k.n > n {
			k = g.apart(k, n)
			in[at[kin]] = append(in[at[kin]], k)
			was, words, now = append(was, kin), append(words, second), append(now, g.numbers[k])
		}
		k.second = &g.words[second]
		return nil
	}); err != nil {
		return fmt.Errorf("counting second words: %w", err)
	}
	if _, err := g.tx.Exec(ctx, `UPDATE land_lying l SET kin = m.now FROM unnest($1::int[], $2::int[], $3::int[]) m(was, word, now) WHERE l.kin = m.was AND l.word = m.word`, was, words, now); err != nil {
		return fmt.Errorf("telling things apart by their second word: %w", err)
	}
	return nil
}

// byNamed puts the things of kins with what they name, as the ladder does, and returns those that found a place as kins of their own.
func (g *gathering) byNamed(ctx context.Context, l *ladder, p *place, left []*item) ([]*item, error) {
	column := "through_id"
	if l.inner {
		column = "inner_through_id"
	}
	var found []*item
	for range 2 {
		var kins []int
		for _, k := range left {
			if k.n > 0 {
				kins = append(kins, g.numbers[k])
			}
		}
		if len(kins) == 0 {
			break
		}
		type move struct {
			from int
			to   *place
		}
		moved, counts := map[move]int{}, map[int]int{}
		for after := ""; ; {
			rows, err := g.tx.Query(ctx, `SELECT asset_id, kin FROM land_lying WHERE kin = ANY($1) AND asset_id > $2 ORDER BY asset_id LIMIT $3`, kins, after, piece)
			if err != nil {
				return nil, fmt.Errorf("reading what no word placed: %w", err)
			}
			kinOf, ids := map[string]int{}, []string{}
			var id string
			var kin int
			if _, err := pgx.ForEachRow(rows, []any{&id, &kin}, func() error {
				kinOf[id], ids = kin, append(ids, id)
				return nil
			}); err != nil {
				return nil, fmt.Errorf("reading what no word placed: %w", err)
			}
			if len(ids) == 0 {
				break
			}
			after = ids[len(ids)-1]
			hubs, err := g.hubs(ctx, l, p, ids)
			if err != nil {
				return nil, err
			}
			var named [][]any
			for _, id := range ids {
				hub, ok := hubs[id]
				if !ok {
					continue
				}
				m := move{kinOf[id], hub.at}
				if _, ok := moved[m]; !ok {
					k := g.kins[m.from]
					moved[m] = g.add(&item{id: k.id, mrn: k.mrn, lies: k.lies, products: k.products, settled: true, inHand: true, first: k.first, second: k.second, seat: k.seat, inner: k.inner})
				}
				counts[moved[m]]++
				named = append(named, []any{id, moved[m], hub.id})
			}
			if _, err := g.tx.CopyFrom(ctx, pgx.Identifier{"land_named"}, []string{"asset_id", "kin", "through_id"}, pgx.CopyFromRows(named)); err != nil {
				return nil, fmt.Errorf("listing what things name: %w", err)
			}
		}
		if len(moved) == 0 {
			break
		}
		if _, err := g.tx.Exec(ctx, `UPDATE land_lying l SET kin = n.kin, `+column+` = n.through_id FROM land_named n WHERE l.asset_id = n.asset_id`); err != nil {
			return nil, fmt.Errorf("placing things with what they name: %w", err)
		}
		if _, err := g.tx.Exec(ctx, `DELETE FROM land_named`); err != nil {
			return nil, fmt.Errorf("placing things with what they name: %w", err)
		}
		for m, i := range moved {
			k := g.kins[i]
			k.n = counts[i]
			g.kins[m.from].n -= k.n
			l.sit(k, m.to, ruleNames)
			found = append(found, k)
		}
	}
	slices.SortFunc(found, func(a, b *item) int { return cmp.Compare(g.numbers[a], g.numbers[b]) })
	return found, nil
}

type hub struct {
	id string
	at *place
}

// hubs finds for things, by id, the most particular of what each names that lies in a place of a word.
func (g *gathering) hubs(ctx context.Context, l *ladder, p *place, ids []string) (map[string]hub, error) {
	g.forget()
	things, err := g.fetch(ctx, "id", ids)
	if err != nil {
		return nil, err
	}
	if err := g.links(ctx, things); err != nil {
		return nil, err
	}
	for _, t := range g.byID {
		t.seat, t.inner = seat{}, seat{}
	}
	var named []string
	for _, t := range things {
		named = append(named, idsOf(t.named)...)
	}
	rows, err := g.tx.Query(ctx, `SELECT asset_id, kin FROM land_lying WHERE asset_id = ANY($1)`, named)
	if err != nil {
		return nil, fmt.Errorf("reading where what is named lies: %w", err)
	}
	var id string
	var kin int
	if _, err := pgx.ForEachRow(rows, []any{&id, &kin}, func() error {
		g.byID[id].seat, g.byID[id].inner = g.kins[kin].seat, g.kins[kin].inner
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading where what is named lies: %w", err)
	}
	out := map[string]hub{}
	for _, t := range things {
		if h := l.hub(p, t); h != nil {
			out[t.id] = hub{h.id, l.seatOf(h).in}
		}
	}
	return out, nil
}

// save writes where every thing lies.
func (g *gathering) save(ctx context.Context) error {
	if _, err := g.tx.CopyFrom(ctx, pgx.Identifier{"land_kin"}, []string{"kin", "place_id", "inner_id", "rule", "inner_rule", "lies", "word", "products", "waits"},
		pgx.CopyFromSlice(len(g.kins), func(i int) ([]any, error) {
			w := g.kins[i].row()
			return []any{i, orNull(w.place), orNull(w.inner), w.rule, w.innerRule, w.lies, w.word, w.products, w.waits}, nil
		})); err != nil {
		return fmt.Errorf("saving where things lie: %w", err)
	}
	if _, err := g.tx.Exec(ctx, `
		INSERT INTO land_members (asset_id, place_id, inner_id, rule, inner_rule, through_id, inner_through_id, lies, word, products, waits)
		SELECT l.asset_id, k.place_id, k.inner_id, k.rule, k.inner_rule, l.through_id, l.inner_through_id, k.lies, k.word, k.products, k.waits FROM land_lying l JOIN land_kin k USING (kin)`); err != nil {
		return fmt.Errorf("saving where things lie: %w", err)
	}
	return nil
}
