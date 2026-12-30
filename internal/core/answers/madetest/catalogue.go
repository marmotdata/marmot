package madetest

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// meaning is what a link was made to mean. The truth goes by it, so it needs no table of relations.
type meaning int

const (
	needs meaning = iota // the target needs the source
	needsBack
	part
	order
	apart
	unheard // no table has the relation
	unsaid  // what Marmot saw somebody do
)

// Thing is one asset.
type Thing struct {
	MRN, Name, Type, Provider string
	New, Placeholder          bool
	// Alike is one of many made the same way, of which Asks takes the first few
	Alike bool
	// Unseen is an agent's own asset or an unconfirmed fact
	Unseen bool
	// Address is a repository's, and Shown what may be told of it. An empty one says that it may be left out.
	Address string
	Shown   []string
	// Meta is what else its metadata says, and Never what of that and of its address belongs in no answer
	Meta  map[string]any
	Never []string
	// Old is an MRN it had before
	Old string
}

// Link is one link between two assets.
type Link struct {
	From, To *Thing
	Relation string
	New      bool
	means    meaning
}

// Catalogue is a made catalogue.
type Catalogue struct {
	Name   string
	Things []*Thing
	Links  []Link
	// Since is the day between the first runs and the second ones, and Now the day of those
	Since, Now time.Time
	// Late are the sources whose second run never came, and Fresh those whose first run was on Now
	Late, Fresh []string
	// Missing are names that nothing has
	Missing []string
	// Hidden are what a second person may not see
	Hidden []string
	// Rude are the names, types, sources and pipeline names that a sender filled with something else
	Rude []string
	// Pipelines are the names of those whose name isn't made up here, by source
	Pipelines map[string]string
	byMRN     map[string]*Thing
	linked    map[[2]*Thing]bool
}

func newCatalogue(name string, now time.Time) *Catalogue {
	return &Catalogue{Name: name, Now: now, Since: now.AddDate(0, 0, -3), byMRN: map[string]*Thing{}, linked: map[[2]*Thing]bool{}}
}

// Pipeline is the name of the pipeline that reads a source.
func (c *Catalogue) Pipeline(provider string) string {
	if name := c.Pipelines[provider]; name != "" {
		return name
	}
	return "sweep-" + strings.ToLower(strings.ReplaceAll(provider, " ", "-"))
}

// FirstRead is when a source's first run was.
func (c *Catalogue) FirstRead(provider string) time.Time {
	if slices.Contains(c.Fresh, provider) {
		return c.Now
	}
	return c.Now.AddDate(0, 0, -30)
}

// LastRead is when a source was last read.
func (c *Catalogue) LastRead(provider string) time.Time {
	if slices.Contains(c.Late, provider) {
		return c.FirstRead(provider)
	}
	return c.Now
}

func (c *Catalogue) thing(provider, typ, name string) *Thing {
	t := &Thing{MRN: strings.ToLower(fmt.Sprintf("mrn://asset/%s/%s/%s", typ, strings.ReplaceAll(provider, " ", "-"), strings.NewReplacer("/", ".", " ", "-").Replace(name))), Name: name, Type: typ, Provider: provider}
	return c.add(t)
}

func (c *Catalogue) add(t *Thing) *Thing {
	if c.byMRN[t.MRN] != nil {
		panic("made twice: " + t.MRN)
	}
	c.byMRN[t.MRN] = t
	c.Things = append(c.Things, t)
	return t
}

func (c *Catalogue) link(from, to *Thing, relation string, means meaning) {
	// The catalogue holds one declared link from a thing to another, so a second would take the first one's place
	if means != unsaid && c.linked[[2]*Thing{from, to}] {
		panic("linked twice: " + from.MRN + " and " + to.MRN)
	}
	c.linked[[2]*Thing{from, to}] = means != unsaid
	c.Links = append(c.Links, Link{From: from, To: to, Relation: relation, means: means})
}

// in makes a thing that is a part of another.
func (c *Catalogue) in(whole *Thing, typ, name string) *Thing {
	t := c.thing(whole.Provider, typ, name)
	c.link(whole, t, "CONTAINS", part)
	return t
}

func (c *Catalogue) feeds(from *Thing, to ...*Thing) {
	for _, t := range to {
		c.link(from, t, "FEEDS", needs)
	}
}

// fresh marks what was made since the call before as found by the second run.
func (c *Catalogue) fresh(make func()) {
	things, links := len(c.Things), len(c.Links)
	make()
	for _, t := range c.Things[things:] {
		t.New = true
	}
	for i := range c.Links[links:] {
		c.Links[links+i].New = true
	}
}

func (c *Catalogue) hide(things ...*Thing) {
	for _, t := range things {
		c.Hidden = append(c.Hidden, t.MRN)
	}
}

// Twin is the catalogue as if what is hidden from a viewer had never been. Whoever may not see it gets the same answers from both.
func (c *Catalogue) Twin(v Viewer) *Catalogue {
	twin := *c
	twin.Name, twin.Things, twin.Links, twin.Hidden, twin.byMRN = c.Name+" twin", nil, nil, nil, map[string]*Thing{}
	for _, t := range c.Things {
		if !t.unseenBy(v) && !slices.Contains(c.Hidden, t.MRN) {
			twin.Things = append(twin.Things, t)
			twin.byMRN[t.MRN] = t
		}
	}
	for _, l := range c.Links {
		if twin.byMRN[l.From.MRN] != nil && twin.byMRN[l.To.MRN] != nil {
			twin.Links = append(twin.Links, l)
		}
	}
	return &twin
}

// unseenBy says whether an agent's own asset or a suggested fact is kept from a viewer.
func (t *Thing) unseenBy(v Viewer) bool {
	return t.Unseen && (t.Type != "Agent" || !v.seesAgents())
}

func (v Viewer) seesAgents() bool { return v == Member || v == Visitor || v == Admin }

func (v Viewer) seesPipelines() bool { return v == Member || v == Admin }

// last is the last part of a name.
func last(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name[strings.LastIndex(name, ".")+1:]
}

func called(t *Thing, name string) bool {
	return strings.EqualFold(t.Name, name) || strings.EqualFold(last(t.Name), name)
}

// Asks are all four questions of a viewer about every name but those of things made alike, every last part of one, every MRN and every missing name, and again for one of them who may not see all.
func (c *Catalogue) Asks(v Viewer) []Ask {
	names := map[string]bool{}
	for _, t := range c.Things {
		if !t.Placeholder && !t.Alike {
			names[t.Name], names[last(t.Name)], names[strings.ToUpper(last(t.Name))], names[t.MRN] = true, true, true, true
			if t.Old != "" {
				names[t.Old] = true
			}
		}
	}
	for _, n := range c.Missing {
		names[n] = true
	}
	// A name that only a placeholder has isn't asked for, since what it's worth isn't settled
	for _, t := range c.Things {
		if t.Placeholder {
			for n := range names {
				if called(t, n) {
					delete(names, n)
				}
			}
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	slices.Sort(sorted)
	var out []Ask
	for _, hidden := range [][]string{nil, c.Hidden} {
		if hidden == nil && len(out) > 0 {
			break
		}
		for _, n := range sorted {
			for _, q := range Questions {
				out = append(out, Ask{Question: q, Name: n, Viewer: v, Hidden: hidden})
			}
		}
	}
	return out
}
