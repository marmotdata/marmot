package sqlwitness

import (
	"cmp"
	"hash/fnv"
	"slices"
	"time"
)

const (
	// maxCounted is how many different things a Tally keeps. Past it only what it has already is counted on.
	maxCounted = 50_000
	// maxPrints is how many different statements and writers are told apart for one thing, and maxPlaces how many places are named.
	maxPrints = 1_000
	maxPlaces = 3
)

// Bar is how much must agree before something counts as said.
type Bar struct {
	// Statements and Writers are the fewest different statements that say it and the fewest that wrote them.
	Statements, Writers int
	// Share is the least part of the statements which read a table that must have a condition or a period of it.
	Share float64
}

// DefaultBar keeps out one person's odd query, however often it runs.
var DefaultBar = Bar{Statements: 3, Writers: 2, Share: 0.2}

// Witnesses is something said with how many say it.
type Witnesses[T any] struct {
	Said T
	// Statements are the different ones that say it, not counting those that differ in values alone, and Writers how many wrote them. Both stop at 1,000.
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
	said            T
	prints, writers map[uint64]bool
	first, last     time.Time
	places          []Place
}

// Tally counts what many statements say. It is not safe for use by several at once.
type Tally struct {
	joins      map[string]*count[Join]
	conditions map[string]*count[Condition]
	days       map[string]*count[Day]
	figures    map[string]*count[Figure]
	reads      map[string]map[uint64]bool
}

func NewTally() *Tally {
	return &Tally{joins: map[string]*count[Join]{}, conditions: map[string]*count[Condition]{}, days: map[string]*count[Day]{}, figures: map[string]*count[Figure]{}, reads: map[string]map[uint64]bool{}}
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
			see(t.joins, j.String(), j, s)
		}
		for _, c := range s.Conditions {
			see(t.conditions, c.Table+" "+c.String(), c, s)
		}
		for _, d := range s.Days {
			see(t.days, d.Table+" "+d.String(), d, s)
		}
		for _, f := range s.Figures {
			see(t.figures, f.String(), f, s)
		}
	}
}

func mark(set map[uint64]bool, v uint64) {
	if len(set) < maxPrints {
		set[v] = true
	}
}

func see[T any](all map[string]*count[T], key string, said T, s Said) {
	c := all[key]
	if c == nil {
		if len(all) >= maxCounted {
			return
		}
		c = &count[T]{said: said, prints: map[uint64]bool{}, writers: map[uint64]bool{}, first: s.At, last: s.At}
		all[key] = c
	}
	h := fnv.New64a()
	h.Write([]byte(s.Writer))
	mark(c.prints, s.Print)
	// Statements by nobody known are all by one
	mark(c.writers, h.Sum64())
	if s.At.Before(c.first) {
		c.first = s.At
	}
	if s.At.After(c.last) {
		c.last = s.At
	}
	c.places = append(c.places, s.Place)
	slices.SortStableFunc(c.places, func(a, b Place) int {
		return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Line, b.Line))
	})
	c.places = c.places[:min(len(c.places), maxPlaces)]
}

func agreed[T any](all map[string]*count[T], b Bar, share bool, of func(T) int) []Witnesses[T] {
	var out []Witnesses[T]
	for _, key := range sortedKeys(all) {
		c := all[key]
		w := Witnesses[T]{Said: c.said, Statements: len(c.prints), Writers: len(c.writers), Of: of(c.said), First: c.first, Last: c.last, Places: c.places}
		if w.Statements < b.Statements || w.Writers < b.Writers || share && float64(w.Statements) < b.Share*float64(w.Of) {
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
		Joins:      agreed(t.joins, b, false, func(j Join) int { return min(reads(j.Left.Table), reads(j.Right.Table)) }),
		Conditions: agreed(t.conditions, b, true, func(c Condition) int { return reads(c.Table) }),
		Days:       agreed(t.days, b, true, func(d Day) int { return reads(d.Table) }),
		Figures: agreed(t.figures, b, false, func(f Figure) int {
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
