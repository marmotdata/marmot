package sqlwitness

import (
	"cmp"
	"hash/fnv"
	"slices"
	"strings"
	"time"
)

const (
	// maxCounted is how many different things a Tally keeps. Past it only what it has already is counted on.
	maxCounted = 50_000
	// maxPrints is how many different statements are told apart for one thing or one table, and maxPlaces how many places are named.
	maxPrints = 100_000
	maxPlaces = 3
)

// Bar is how much must agree before something counts as said.
type Bar struct {
	// Statements is the fewest different statements that say it, and Writers the fewest who wrote one of them.
	Statements, Writers int
	// Share is the least part of the statements which read a table that must have a condition or a period of it.
	Share float64
}

// DefaultBar keeps out one person's odd query, however often it runs.
var DefaultBar = Bar{Statements: 3, Writers: 2, Share: 0.2}

// Witnesses is something said with how many say it.
type Witnesses[T any] struct {
	Said T
	// Statements are the different ones that say it, not counting those that differ in values alone, and Writers how many wrote one of them, which is whoever it was first seen of: to run what another wrote is no second opinion.
	Statements, Writers int
	// Of is how many different statements read the table at all, for a join the one of its two that fewer read.
	Of int
	// First and Last are the oldest and the newest, and Places a few of the newest.
	First, Last time.Time
	Places      []Place
}

// Agreed is what enough statements and writers say, that which most say first.
type Agreed struct {
	Joins      []Witnesses[Join]
	Conditions []Witnesses[Condition]
	Days       []Witnesses[Day]
	Figures    []Witnesses[Figure]
}

type count[T any] struct {
	said T
	// prints are the statements, each with who wrote it.
	prints      map[uint64]author
	first, last time.Time
	places      []Place
	// choice is what the statement may ask with another value, see varied.
	choice string
}

// author is who a statement was first seen of, and when. Whoever ran it later did not write it.
type author struct {
	name string
	at   time.Time
}

type choice struct {
	print uint64
	of    string
}

// Tally counts what many statements say. It is not safe for use by several at once.
type Tally struct {
	joins      map[string]*count[Join]
	conditions map[string]*count[Condition]
	days       map[string]*count[Day]
	figures    map[string]*count[Figure]
	reads      map[string]map[uint64]bool
	// asked is the value that a statement asks for in one place, and varied those places where it asks for another at times, as behind a drop-down. That one was picked and says nothing of the table.
	asked  map[choice]uint64
	varied map[choice]bool
}

func NewTally() *Tally {
	return &Tally{joins: map[string]*count[Join]{}, conditions: map[string]*count[Condition]{}, days: map[string]*count[Day]{}, figures: map[string]*count[Figure]{}, reads: map[string]map[uint64]bool{}, asked: map[choice]uint64{}, varied: map[choice]bool{}}
}

// Add counts what a text says.
func (t *Tally) Add(r Reading) {
	for _, s := range r.Said {
		for _, id := range s.Tables {
			if t.reads[id] == nil {
				t.reads[id] = map[uint64]bool{}
			}
			mark(t.reads[id], s.Print)
		}
		for _, j := range s.Joins {
			see(t.joins, j.String(), "", j, s)
		}
		// All that one statement says of a column at once is one choice
		asks := map[string]string{}
		for _, c := range s.Conditions {
			asks[c.Table+" "+c.Column] += c.String() + "\n"
		}
		for _, c := range s.Conditions {
			of := c.Table + " " + c.Column
			t.choose(s.Print, of, asks[of])
			see(t.conditions, c.Table+" "+c.String(), of, c, s)
		}
		for _, d := range s.Days {
			see(t.days, d.Table+" "+d.String(), "", d, s)
		}
		for _, f := range s.Figures {
			asks["= "+f.Name] += f.String() + "\n"
		}
		for _, f := range s.Figures {
			t.choose(s.Print, "= "+f.Name, asks["= "+f.Name])
			see(t.figures, strings.Join(f.Tables, " ")+" "+f.String(), "= "+f.Name, f, s)
		}
	}
}

func mark(set map[uint64]bool, v uint64) {
	if len(set) < maxPrints {
		set[v] = true
	}
}

// choose notes what a statement asks for in one place, by a hash since it can be long.
func (t *Tally) choose(print uint64, of, asked string) {
	h := fnv.New64a()
	h.Write([]byte(asked))
	at := choice{print, of}
	if before, ok := t.asked[at]; ok && before != h.Sum64() {
		t.varied[at] = true
	} else if len(t.asked) < maxPrints {
		t.asked[at] = h.Sum64()
	}
}

func see[T any](all map[string]*count[T], key, of string, said T, s Said) {
	c := all[key]
	if c == nil {
		if len(all) >= maxCounted {
			return
		}
		c = &count[T]{said: said, prints: map[uint64]author{}, choice: of}
		all[key] = c
	}
	by, known := c.prints[s.Print]
	if !known && len(c.prints) < maxPrints || known && !s.At.IsZero() && (by.at.IsZero() || s.At.Before(by.at)) {
		c.prints[s.Print] = author{strings.ToLower(strings.TrimSpace(s.Writer)), s.At}
	}
	if !s.At.IsZero() {
		if c.first.IsZero() || s.At.Before(c.first) {
			c.first = s.At
		}
		if s.At.After(c.last) {
			c.last = s.At
		}
	}
	c.places = append(c.places, s.Place)
	slices.SortStableFunc(c.places, func(a, b Place) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Line, b.Line))
	})
	c.places = slices.Compact(c.places)
	c.places = c.places[:min(len(c.places), maxPlaces)]
}

// counted is how many different statements say a thing and how many people or tools wrote them. One that nobody is known to have written counts for nobody.
func counted[T any](t *Tally, c *count[T]) (statements, writers int) {
	names := map[string]bool{}
	for p, by := range c.prints {
		if c.choice != "" && t.varied[choice{p, c.choice}] {
			continue
		}
		statements++
		if by.name != "" {
			names[by.name] = true
		}
	}
	return statements, len(names)
}

func agreed[T any](t *Tally, all map[string]*count[T], b Bar, share bool, of func(T) int) []Witnesses[T] {
	var out []Witnesses[T]
	for _, key := range sortedKeys(all) {
		c := all[key]
		w := Witnesses[T]{Said: c.said, Of: of(c.said), First: c.first, Last: c.last, Places: c.places}
		w.Statements, w.Writers = counted(t, c)
		if w.Statements == 0 || w.Statements < b.Statements || w.Writers < b.Writers || share && float64(w.Statements) < b.Share*float64(w.Of) {
			continue
		}
		out = append(out, w)
	}
	slices.SortStableFunc(out, func(a, b Witnesses[T]) int {
		return cmp.Or(cmp.Compare(b.Statements, a.Statements), cmp.Compare(b.Writers, a.Writers))
	})
	return out
}

// Agreed is what passes the bar. A Bar of nothing gives all that was said.
func (t *Tally) Agreed(b Bar) Agreed {
	reads := func(id string) int { return len(t.reads[id]) }
	return Agreed{
		Joins:      agreed(t, t.joins, b, false, func(j Join) int { return min(reads(j.Left.Table), reads(j.Right.Table)) }),
		Conditions: agreed(t, t.conditions, b, true, func(c Condition) int { return reads(c.Table) }),
		Days:       agreed(t, t.days, b, true, func(d Day) int { return reads(d.Table) }),
		Figures: agreed(t, t.figures, b, false, func(f Figure) int {
			if len(f.Tables) == 0 {
				return 0
			}
			least := reads(f.Tables[0])
			for _, id := range f.Tables {
				least = min(least, reads(id))
			}
			return least
		}),
	}
}
