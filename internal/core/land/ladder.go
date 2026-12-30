// Package land gives every thing in the catalog a place and says why it lies there. A place is a data product, a container of a source or a word that the names of things begin with. Places are worked out by rule alone and kept: what is placed stays where it is until something about the thing itself changes.
package land

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/plugin-sdk/mrn"
)

const (
	// born is how many things make a place, and lasting how many keep one, so that a place doesn't come and go with a single thing.
	born    = 3
	lasting = 2
	// large is how many things a place holds before it is divided into places of its own.
	large = 60
	// clear is how many things one container has to hold for those beside it to be places as well: six folders of five dashboards are one place, and namespaces of which one holds ten are places.
	clear = 10
	// enough is how many places divide things well.
	enough = 4
	// most is how many places are shown of one level.
	most = 18
	// deepest is how many containers inside each other are looked at.
	deepest = 8
	// common is the share of all things, one in so many, that may name a thing for it to say something of those that do.
	common = 20
)

// The rungs a place comes from.
const (
	rungLand      = "land"
	rungProduct   = "product"
	rungContainer = "container"
	rungWord      = "word"
)

// The rules that put a thing in a place.
const (
	ruleProduct   = "product"
	ruleContainer = "container"
	ruleInstalls  = "installs"
	ruleWord      = "word"
	ruleNames     = "names"
	// ruleWrites and ruleReads are of jobs, after every other rule.
	ruleWrites = "writes"
	ruleReads  = "reads"
	// ruleHolds is of a container: it is around things and lies nowhere itself.
	ruleHolds = "holds"
)

// Who gave a place its name. Only a person's is a title, every other is a quotation.
const (
	byPerson = "person"
	bySource = "source"
)

// The states of a place.
const (
	live = "live"
	// gone is a place that fell apart. Its row goes, and one born there later has an id of its own.
	gone = "gone"
	// open is a place while the whole land is worked out anew, which keeps its id if it comes out again.
	open = "open"
	// divided is a container whose things lie by the words of their names, so that nothing lies in it.
	divided = "divided"
)

// place is a row of land_places. The land itself is the one without a parent.
type place struct {
	id        string
	parent    *place
	rung, key string
	name      string
	namedBy   string
	state     string
	things    int
	shown     bool
	// split is how deep in the containers its own places are, or nil while it has none.
	split *int
	// splitWith is how many things it held when that was decided.
	splitWith int
	// chain are the containers down to this one, when it is one.
	chain []string

	kids map[string]*place
	// quotes are the names of its places that no person gave, and tools the containers by their own names.
	quotes map[string]*place
	tools  map[string][]*place
	// inside are the containers that have places further in.
	inside map[string]bool
	// fold keeps a container whole that isn't large and in which no other is clear. It is off only where the land would have too few places with it.
	fold bool
	// opened are the containers that held more than half of everything, so that those in them lie beside them, and worded those whose things lie by the words of their names where they can.
	opened, worded map[string]bool
	// sources are those of all things.
	sources []string
	touched bool
	added   bool

	marks *marks
	named *singles
}

func (p *place) kid(rung, key string) *place { return p.kids[rung+":"+key] }

func (p *place) liveKid(rung, key string) *place {
	if k := p.kid(rung, key); k != nil && k.state == live {
		return k
	}
	return nil
}

// adopt takes a place in as one of p's.
func (p *place) adopt(k *place) {
	k.parent = p
	if p.kids == nil {
		p.kids, p.quotes, p.tools = map[string]*place{}, map[string]*place{}, map[string][]*place{}
	}
	p.kids[k.rung+":"+k.key] = k
	if k.name != "" {
		p.quotes[k.name] = k
	}
	if k.rung == rungContainer && (k.state == live || k.state == divided) {
		p.goesInside(k.chain)
		if own := ownName(k.key); own != "" && k.state == live && !slices.Contains(p.tools[own], k) {
			p.tools[own] = append(p.tools[own], k)
		}
	}
}

// ownName is the last part of the key of a container, without those it is in, or nothing for a source itself.
func ownName(key string) string {
	_, path, _ := strings.Cut(key, "/")
	parts := mrn.SplitPath(path)
	return parts[len(parts)-1]
}

// container returns the place for a container: its own, or that of one with the same name in another tool, as a namespace and a schema called orders are about one thing.
func (p *place) container(key string) *place {
	if k := p.liveKid(rungContainer, key); k != nil {
		return k
	}
	var found *place
	source, _, _ := strings.Cut(key, "/")
	for _, k := range p.tools[ownName(key)] {
		if other, _, _ := strings.Cut(k.key, "/"); k.state == live && other != source && (found == nil || k.key < found.key) {
			found = k
		}
	}
	return found
}

// call names a place that no person named. Where another has the name, it is told with the containers it is in, and else numbered.
func (p *place) call(k *place, name string) {
	taken := func(name string) bool {
		o := p.quotes[name]
		return o != nil && o != k && o.name == name && o.state == live
	}
	free := name
	if _, path, _ := strings.Cut(k.key, "/"); taken(free) && k.rung == rungContainer {
		free = shownName(path)
	}
	for n := 2; taken(free); n++ {
		number := fmt.Sprintf(" (%d)", n)
		free = strings.TrimSpace(string([]rune(name)[:min(utf8.RuneCountInString(name), maxName-len(number))])) + number
	}
	if k.name != free {
		k.name, k.touched = free, true
	}
	p.quotes[free] = k
}

func (p *place) goesInside(chain []string) {
	if p.inside == nil {
		p.inside = map[string]bool{}
	}
	for _, key := range chain[:max(len(chain)-1, 0)] {
		p.inside[key] = true
	}
}

// below returns the containers of a thing that lie further in than p.
func (p *place) below(t *item) []string {
	chain := t.lies.chain
	if p.rung == rungContainer {
		at := slices.Index(chain, p.key)
		if at < 0 {
			return nil
		}
		chain = chain[at+1:]
	}
	if p.split != nil {
		deep := min(len(chain), *p.split+1)
		for deep > 0 && deep < len(chain) && p.opened[chain[deep-1]] {
			deep++
		}
		chain = chain[:deep]
	}
	return chain
}

// skip is the word that names in p begin with anyway.
func (p *place) skip() string {
	if p.rung == rungWord {
		return p.key
	}
	return ""
}

// names is what the ladder has to be told of places it makes.
type names interface {
	// product returns the name of a data product and how many things of the ground are in it.
	product(id string) (name string, things int)
	// spell returns how a source writes the last container of the chain that the thing is in.
	spell(ctx context.Context, key string, of *item) (string, error)
	// links fills in what things name.
	links(ctx context.Context, things []*item) error
	// id is the id of a new place.
	id(p *place) string
}

// ladder puts things in places.
type ladder struct {
	names
	chains chains
	// all is how many things there are.
	all int
	// inner says that things are put in the places of a place.
	inner bool
	// gathered is set when the items are kins of things, and found are those that byNamed made of some.
	gathered *gathering
	found    []*item
}

func (l *ladder) seatOf(t *item) *seat {
	if l.inner {
		return &t.inner
	}
	return &t.seat
}

// aims are the containers a thing may lie in, the nearest first, and whether it goes by its words instead, or before when there are both.
func (p *place) aims(t *item, held holdings) (keys []string, byWord bool) {
	chain := p.below(t)
	if len(chain) == 0 {
		return nil, true
	}
	for i, key := range chain {
		if k := p.kid(rungContainer, key); k != nil && k.state == divided {
			return nil, true
		}
		if i == len(chain)-1 {
			keys = append(keys, key)
			break
		}
		if !p.opened[key] && !p.inside[key] && (p.container(key) != nil || p.fold && held.all[key] <= large && held.fullest[key] < clear) {
			keys = append(keys, key)
			break
		}
		keys = append(keys, key)
	}
	slices.Reverse(keys)
	return keys, p.worded[keys[0]]
}

// holdings are how many things each container holds, and how many the fullest of the containers in it does.
type holdings struct{ all, fullest map[string]int }

func (p *place) held(things []*item) holdings {
	h, last := holdings{map[string]int{}, map[string]int{}}, map[string][]string{}
	for _, t := range things {
		chain := p.below(t)
		for _, key := range chain {
			h.all[key] += t.count()
		}
		if len(chain) > 0 {
			last[chain[len(chain)-1]] = chain[:len(chain)-1]
		}
	}
	for key, around := range last {
		for _, k := range around {
			h.fullest[k] = max(h.fullest[k], h.all[key])
		}
	}
	return h
}

// divide decides how the things of p are told apart: at the first level of the containers that gives enough places which hold half of them, better so that none holds more than half. Where no level does, the containers that hold too much are divided by words.
func (l *ladder) divide(p *place, things []*item) {
	all := countAll(things)
	p.touched, p.splitWith = true, all
	depth := 0
	for _, t := range things {
		depth = max(depth, len(p.below(t)))
	}
	depth = min(depth, deepest)
	groups := func() map[string]int {
		held, sizes := p.held(things), map[string]int{}
		for _, t := range things {
			if keys, words := p.aims(t, held); len(keys) > 0 && !words {
				sizes[keys[0]] += t.count()
			}
		}
		maps.DeleteFunc(sizes, func(_ string, n int) bool { return n < born })
		return sizes
	}
	for _, even := range []bool{true, false} {
		for _, fold := range []bool{true, false} {
			p.fold = fold
			for d := range depth {
				p.split = &d
				sizes, sum, largest := groups(), 0, 0
				for _, n := range sizes {
					sum, largest = sum+n, max(largest, n)
				}
				if len(sizes) >= enough && sum*2 >= all && (!even || largest*2 <= all) {
					if p.rung == rungLand {
						l.open(p, things, groups)
					}
					return
				}
			}
		}
	}
	last := max(depth-1, 0)
	p.fold, p.split = true, &last
	sizes := groups()
	chains := map[string][]string{}
	for _, t := range things {
		chain := p.below(t)
		for i, key := range chain {
			if sizes[key] > 0 && chains[key] == nil {
				chains[key] = chain[:i+1]
			}
		}
	}
	for key, n := range sizes {
		// A few things in one container say more by it than by their words.
		if n >= enough*born && n*2 > all || len(sizes) < enough && n > large {
			l.give(p, rungContainer, key, chains[key]).state = divided
		}
	}
}

// open has what is in a container that holds more than half of everything lie beside it, again until none does or it can't be told apart. What is left keeps its name.
func (l *ladder) open(p *place, things []*item, groups func() map[string]int) {
	p.opened, p.worded = map[string]bool{}, map[string]bool{}
	// renamed are those opened for one container that holds as good as all, which is worth it only when that one is opened too
	var renamed []string
	for {
		sizes, key := groups(), ""
		for k, n := range sizes {
			if n*2 > l.all {
				key = k
			}
		}
		if key == "" {
			return
		}
		if !p.opened[key] {
			p.opened[key] = true
			if after := groups(); after[key] < sizes[key] {
				fresh, biggest := 0, 0
				for k, n := range after {
					if _, ok := sizes[k]; !ok {
						fresh, biggest = fresh+1, max(biggest, n)
					}
				}
				switch {
				case fresh == 1 && biggest*2 > l.all:
					renamed = append(renamed, key)
				case fresh > 0:
					renamed = nil
				}
				if fresh > 0 {
					continue
				}
			}
			delete(p.opened, key)
		}
		held, stems, words := p.held(things), map[string]int{}, 0
		for _, t := range things {
			if keys, byWord := p.aims(t, held); !byWord && len(keys) > 0 && keys[0] == key {
				stems[t.firstWord()] += t.count()
			}
		}
		for stem, n := range stems {
			if stem != "" && n >= born {
				words++
			}
		}
		if words >= enough {
			p.worded[key] = true
			return
		}
		for _, k := range renamed {
			delete(p.opened, k)
		}
		return
	}
}

// overfull says whether a container holds more than half of everything.
func (p *place) overfull() bool {
	for _, k := range p.kids {
		if k.state == live && k.rung == rungContainer && k.things*2 > p.things {
			return true
		}
	}
	return false
}

// put gives things that lie nowhere in p a place there, and says of those that find none what they wait for.
func (l *ladder) put(ctx context.Context, p *place, things []*item) error {
	var left []*item
	for _, t := range things {
		if id := l.smallest(t); id != "" && p.rung == rungLand {
			l.sit(t, l.give(p, rungProduct, id, nil), ruleProduct)
			continue
		}
		// What the places are in is no thing in them, unless a person said so
		if !t.lies.holds {
			left = append(left, t)
		}
	}
	held := p.held(left)
	aims := make(map[*item][]string, len(left))
	var inContainers, byWord, after []*item
	for _, t := range left {
		keys, words := p.aims(t, held)
		aims[t] = keys
		if !words {
			inContainers = append(inContainers, t)
			continue
		}
		byWord = append(byWord, t)
		if len(keys) > 0 {
			after = append(after, t)
		}
	}
	if err := l.byContainers(ctx, p, inContainers, aims); err != nil {
		return err
	}
	if err := l.byWords(ctx, p, byWord); err != nil {
		return err
	}
	return l.byContainers(ctx, p, slices.DeleteFunc(after, func(t *item) bool { return l.seatOf(t).in != nil || t.count() == 0 }), aims)
}

// byContainers places things in the nearest container that enough of them lie in.
func (l *ladder) byContainers(ctx context.Context, p *place, inContainers []*item, aims map[*item][]string) error {
	for step := 0; len(inContainers) > 0; step++ {
		groups := map[string][]*item{}
		for _, t := range inContainers {
			if step < len(aims[t]) {
				groups[aims[t][step]] = append(groups[aims[t][step]], t)
			}
		}
		inContainers = nil
		for _, key := range slices.Sorted(maps.Keys(groups)) {
			group := groups[key]
			at := p.container(key)
			if at == nil && countAll(group) >= born {
				chain := group[0].lies.chain
				at = l.give(p, rungContainer, key, chain[:slices.Index(chain, key)+1])
				name, err := l.spell(ctx, key, group[0])
				if err != nil {
					return err
				}
				p.call(at, name)
			}
			for _, t := range group {
				if at == nil {
					l.waitFor(t, p, rungContainer, key)
					inContainers = append(inContainers, t)
					continue
				}
				rule := ruleContainer
				if t.lies.moved {
					rule = ruleInstalls
				}
				// What lies in a container around its own goes on waiting for its own
				waits := l.seatOf(t).waits
				l.sit(t, at, rule)
				l.seatOf(t).waits = waits
			}
		}
	}
	return nil
}

// byWords places things by the first word of their names. The words that most begin with come first, as many as are shown, and those that begin with another lie with the most particular thing they name there, before any more words make places.
func (l *ladder) byWords(ctx context.Context, p *place, things []*item) error {
	groups, sizes := map[string][]*item{}, map[string]int{}
	room := most
	for _, k := range p.kids {
		if k.rung == rungWord && k.state == live {
			room--
		}
	}
	for _, t := range things {
		stem := t.word(p.skip()).stem
		groups[stem] = append(groups[stem], t)
		sizes[stem] += t.count()
	}
	bySize := slices.SortedFunc(maps.Keys(groups), func(a, b string) int {
		return cmp.Or(cmp.Compare(sizes[b], sizes[a]), cmp.Compare(a, b))
	})
	var left []*item
	for _, stem := range bySize {
		at := p.liveKid(rungWord, stem)
		if at == nil && stem != "" && sizes[stem] >= born && room > 0 {
			at = l.word(p, stem, groups[stem])
			room--
		}
		if at == nil {
			left = append(left, groups[stem]...)
			continue
		}
		for _, t := range groups[stem] {
			l.sit(t, at, ruleWord)
		}
	}
	if len(left) == 0 {
		return nil
	}
	if err := l.byNamed(ctx, p, left); err != nil {
		return err
	}
	for _, stem := range bySize {
		rest := slices.DeleteFunc(groups[stem], func(t *item) bool { return l.seatOf(t).in != nil || t.count() == 0 })
		if stem == "" || len(rest) == 0 {
			continue
		}
		var at *place
		if countAll(rest) >= born {
			at = l.word(p, stem, rest)
		}
		for _, t := range rest {
			if at != nil {
				l.sit(t, at, ruleWord)
			} else {
				l.waitFor(t, p, rungWord, stem)
			}
		}
	}
	return nil
}

// word makes a place of a word, called what most of the things begin with.
func (l *ladder) word(p *place, stem string, things []*item) *place {
	written := map[string]int{}
	for _, t := range things {
		written[t.word(p.skip()).written] += t.count()
	}
	at := l.give(p, rungWord, stem, nil)
	p.call(at, shownName(slices.SortedFunc(maps.Keys(written), func(a, b string) int {
		return cmp.Or(cmp.Compare(written[b], written[a]), cmp.Compare(a, b))
	})[0]))
	return at
}

// byNamed puts things with the most particular of the things they name that lie in a place of a word.
func (l *ladder) byNamed(ctx context.Context, p *place, things []*item) error {
	if !slices.ContainsFunc(slices.Collect(maps.Values(p.kids)), func(k *place) bool { return k.rung == rungWord && k.state == live }) {
		return nil
	}
	if l.gathered != nil {
		found, err := l.gathered.byNamed(ctx, l, p, things)
		l.found = append(l.found, found...)
		return err
	}
	things = slices.DeleteFunc(things, func(t *item) bool { return t.waited })
	slices.SortFunc(things, byMRN)
	if err := l.links(ctx, things); err != nil {
		return err
	}
	// The second time finds those that name something the first time placed.
	for range 2 {
		hubs := map[*item]*item{}
		for _, t := range things {
			if l.seatOf(t).in != nil {
				continue
			}
			if hub := l.hub(p, t); hub != nil {
				hubs[t] = hub
			}
		}
		for t, hub := range hubs {
			l.sit(t, l.seatOf(hub).in, ruleNames)
			l.seatOf(t).through = hub.id
		}
	}
	return nil
}

// hub returns the most particular of what a thing names that lies in a place of a word in p.
func (l *ladder) hub(p *place, t *item) *item {
	var hub *item
	for _, n := range t.named {
		at := l.seatOf(n).in
		// A job placed by its data came after all this, and would not be found if everything were placed anew
		if byData := l.seatOf(n).rule == ruleWrites || l.seatOf(n).rule == ruleReads; n == t || at == nil || byData || at.parent != p || at.rung != rungWord || at.state != live || n.namers*common > l.all {
			continue
		}
		if hub == nil || cmp.Or(cmp.Compare(n.namers, hub.namers), byMRN(n, hub)) < 0 {
			hub = n
		}
	}
	return hub
}

// smallest returns the data product a thing lies in: of several, the one with the fewest things.
func (l *ladder) smallest(t *item) string {
	best, bestName, bestSize := "", "", 0
	for _, id := range t.products {
		name, size := l.product(id)
		if best == "" || cmp.Or(cmp.Compare(size, bestSize), cmp.Compare(name, bestName), cmp.Compare(id, best)) < 0 {
			best, bestName, bestSize = id, name, size
		}
	}
	return best
}

// give returns the place of p with the key, which it makes when there is none.
func (l *ladder) give(p *place, rung, key string, chain []string) *place {
	k := p.kid(rung, key)
	if k != nil && k.state == live {
		return k
	}
	if k == nil || k.state == gone {
		k = &place{rung: rung, key: key, namedBy: bySource, added: true}
	}
	k.state, k.chain, k.touched = live, chain, true
	if rung == rungProduct {
		k.namedBy = byPerson
		k.name, _ = l.product(key)
	}
	p.adopt(k)
	if k.id == "" {
		k.id = l.id(k)
	}
	return k
}

func (l *ladder) sit(t *item, at *place, rule string) {
	*l.seatOf(t) = seat{in: at, rule: rule}
	at.things += t.count()
	at.touched = true
}

func (l *ladder) waitFor(t *item, p *place, rung, key string) {
	s := l.seatOf(t)
	s.waits = append(s.waits, waitKey(p, rung, key))
}

func waitKey(p *place, rung, key string) string {
	if p.rung == rungLand {
		return rung + ":" + key
	}
	return p.id + "/" + rung + ":" + key
}

// show decides which places of p are shown: as many as fit, the largest first. One that is shown gives way only to one half as large again, so that two of about a size don't take turns.
func (p *place) show() {
	var shown, hidden []*place
	for _, k := range p.living() {
		if k.shown {
			shown = append(shown, k)
		} else {
			hidden = append(hidden, k)
		}
	}
	for _, k := range hidden {
		if len(shown) >= most {
			last := shown[len(shown)-1]
			if k.things*2 <= last.things*3 {
				break
			}
			last.shown, last.touched = false, true
			shown = shown[:len(shown)-1]
		}
		k.shown, k.touched = true, true
		at, _ := slices.BinarySearchFunc(shown, k, func(a, b *place) int { return cmp.Compare(b.things, a.things) })
		shown = slices.Insert(shown, at, k)
	}
}

// living returns the places of p in the order they are shown in.
func (p *place) living() []*place {
	var out []*place
	for _, k := range p.kids {
		if k.state == live {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b *place) int {
		return cmp.Or(cmp.Compare(b.things, a.things), strings.Compare(a.name, b.name), strings.Compare(a.rung+a.key, b.rung+b.key))
	})
	return out
}
