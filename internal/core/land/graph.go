package land

import (
	"cmp"
	"slices"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// item is an asset with what decides where it lies. Those a thing only points at are things too, with less read of them.
type item struct {
	id, name, mrn, kind string
	stub                bool

	// parents contain it, children are some of what it contains, installed what it installs and named what it names.
	parents, children, installed, named []*item
	// namers is how many things name it.
	namers int
	// products are the data products it is in.
	products []string

	seat  seat
	inner seat
	// was is its row of land_members, if it has one.
	was *row
	// inHand says that where it lies is worked out in this pass, and linked that what it names has been read. One that waited may lie only in a place that is born in this pass.
	inHand, linked, waited bool

	// n is how many things it stands for, where it is several that lie alike, and first and second are then the first words of theirs that say something.
	n             int
	first, second *word

	settled  bool
	lies     standing
	chasing  bool
	fromPath *path
}

// row is a row of land_members.
type row struct {
	place, inner, rule, innerRule, through, innerThrough, lies, word string
	products, waits                                                  []string
}

// word is the first word of its name but for one that is passed over.
func (t *item) word(skip string) word {
	switch {
	case t.first == nil:
		return firstWord(t.path().own, skip)
	case skip != "" && t.first.stem == skip && t.second != nil:
		return *t.second
	}
	return *t.first
}

func (t *item) firstWord() string { return t.word("").stem }

// count is how many things it stands for.
func (t *item) count() int {
	if t.first == nil {
		return 1
	}
	return t.n
}

func countAll(things []*item) int {
	n := 0
	for _, t := range things {
		n += t.count()
	}
	return n
}

// asItWas says whether what its place was worked out from is what it was.
func (t *item) asItWas() bool {
	return t.was != nil && t.was.lies == t.lies.deepest() && t.was.word == t.firstWord() && slices.Equal(t.was.products, t.products)
}

// seat is where a thing lies in one scope: in the land, or in one of its places.
type seat struct {
	in *place
	// rule is why it is there, and through the thing that it named when it was put there, when that is why.
	rule    string
	through string
	// waits are the groups it would be one of, were they larger.
	waits []string
}

// standing is what a thing itself says of where it lies.
type standing struct {
	// part says that it is part of another thing, and holds that it is a container.
	part, holds bool
	// chain are the containers around it from its source inwards, itself included when it is one.
	chain []string
	// moved says that these are the containers of what it installs.
	moved bool
}

func (l standing) deepest() string {
	if len(l.chain) == 0 {
		return ""
	}
	return l.chain[len(l.chain)-1]
}

// path is a thing's name in its source, taken apart.
type path struct {
	source string
	// levels are the containers that its name or MRN says it is in, written how the name has them.
	levels []string
	own    string
	// key is what a container is known by: its MRN without type and zone, so that one schema in two zones is one place.
	key string
}

// clean writes a level the way an MRN has it.
func clean(s string) string { return mrn.Asset("", "", s).Name }

// fromMarmot says that Marmot wrote the asset itself, such as a knowledge entry or an agent.
func fromMarmot(m string) bool { return sourceOf(m) == "marmot" }

// sourceOf is the provider in an MRN, without its zone.
func sourceOf(m string) string {
	provider, _ := splitMRN(m)
	return provider
}

func splitMRN(m string) (provider, name string) {
	rest := strings.TrimPrefix(m, "mrn://asset/")
	_, rest, _ = strings.Cut(rest, "/")
	provider, name, _ = strings.Cut(rest, "/")
	provider, _, _ = strings.Cut(provider, "@")
	return provider, name
}

// ground says that a source listed it.
func (t *item) ground() bool { return !t.stub && !fromMarmot(t.mrn) }

// path takes the name apart. Plugins write the containers of a thing in its MRN, as in shop.public.orders, where PostgreSQL links a table to its database alone and says the schema nowhere else that every plugin shares. Those whose names hold a path, as in cluster/namespace/name, have it as one part of the MRN. A name that is all of the MRN may hold dots of its own, as a topic's does, and says nothing.
func (t *item) path() path {
	if t.fromPath != nil {
		return *t.fromPath
	}
	source, full := splitMRN(t.mrn)
	p := path{source: source, own: t.name, key: source + "/" + full}
	name := clean(t.name)
	switch {
	case name == full && strings.Contains(t.name, "/"):
		parts := slices.DeleteFunc(strings.Split(t.name, "/"), func(s string) bool { return strings.TrimSpace(s) == "" })
		if len(parts) > 1 {
			p.levels, p.own = parts[:len(parts)-1], parts[len(parts)-1]
			p.key = keyOf(source, parts)
		}
	case name != full && strings.Contains(full, "."):
		parts := mrn.SplitPath(full)
		p.levels, p.key = parts[:len(parts)-1], keyOf(source, parts)
	}
	if len(p.levels) == 0 {
		if c := t.container(); c != nil {
			for _, sep := range []string{".", "/"} {
				if own, ok := strings.CutPrefix(t.name, c.name+sep); ok && own != "" {
					p.own = own
				}
			}
		}
	}
	t.fromPath = &p
	return p
}

func keyOf(source string, levels []string) string {
	cleaned := make([]string, len(levels))
	for i, l := range levels {
		cleaned[i] = clean(l)
	}
	return source + "/" + mrn.JoinPath(cleaned...)
}

// chains keeps one copy of each chain, as thousands of things share theirs.
type chains map[string][]string

func (c chains) with(above []string, key string) []string {
	if kept, ok := c[key]; ok && len(kept) == len(above)+1 {
		return kept
	}
	made := append(slices.Clip(slices.Clone(above)), key)
	c[key] = made
	return made
}

// around returns the containers around a thing: those its own name says, else those of the container that is linked to it.
func (c chains) around(t *item) []string {
	p := t.path()
	chain := c.with(nil, p.source)
	if len(p.levels) > 0 {
		for i := range p.levels {
			chain = c.with(chain, keyOf(p.source, p.levels[:i+1]))
		}
		return chain
	}
	if t.chasing {
		return chain
	}
	t.chasing = true
	defer func() { t.chasing = false }()
	up := t.container()
	if up == nil {
		return chain
	}
	chain = c.around(up)
	if isNesting(up.kind) {
		return chain
	}
	return c.with(chain, up.path().key)
}

// container is the linked thing that this one lies in. Of several it is the one whose MRN comes first, so that it is the same each time.
func (t *item) container() *item {
	var found *item
	for _, p := range t.parents {
		if p == t || isWhole(p.kind) || fromMarmot(p.mrn) {
			continue
		}
		if found == nil || p.mrn < found.mrn {
			found = p
		}
	}
	return found
}

// isPart says whether a thing is part of another.
func (t *item) isPart() bool { return t.whole() != nil }

// whole is what a thing is part of, or nil.
func (t *item) whole() *item {
	var found *item
	for _, p := range t.parents {
		if p != t && !p.stub && isWhole(p.kind) && (found == nil || p.mrn < found.mrn) {
			found = p
		}
	}
	return found
}

// isContainer says whether things lie in it. What only owns another, as an operator's resource owns what it runs, does not contain it: the names of both say that they lie in one namespace.
func (t *item) isContainer() bool {
	if isWhole(t.kind) || isNesting(t.kind) {
		return false
	}
	key := t.path().key
	return slices.ContainsFunc(t.children, func(c *item) bool {
		if p := c.path(); len(p.levels) > 0 {
			for i := range p.levels {
				if keyOf(p.source, p.levels[:i+1]) == key {
					return true
				}
			}
			return false
		}
		return c.container() == t
	})
}

// own is where a thing lies by itself.
func (c chains) own(t *item) standing {
	l := standing{part: t.isPart(), holds: t.isContainer(), chain: c.around(t)}
	if l.holds {
		l.chain = c.with(l.chain, t.path().key)
	}
	return l
}

// of works out where a thing lies. An installer lies where all that it installs lies by itself.
func (c chains) of(t *item) standing {
	if t.settled {
		return t.lies
	}
	t.settled, t.lies = true, c.own(t)
	if t.lies.part || t.lies.holds {
		return t.lies
	}
	var there []string
	for _, i := range t.installed {
		if i == t || !i.ground() || i.isPart() {
			continue
		}
		at := c.own(i).chain
		if there != nil && there[len(there)-1] != at[len(at)-1] {
			return t.lies
		}
		there = at
	}
	if there != nil && there[len(there)-1] != t.lies.deepest() {
		t.lies.chain, t.lies.moved = there, true
	}
	return t.lies
}

func byMRN(a, b *item) int { return cmp.Compare(a.mrn, b.mrn) }
