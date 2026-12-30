package madetest

import (
	"slices"
	"strings"
)

// truth is what is true of one question, in sets of MRNs.
type truth struct {
	outcome  Outcome
	about    set
	families []set
	lists    map[string]set
	partly   map[string][2]int
	mustSay  set
	maySay   set
	// more are the lists cut by the steps of a walk
	more        set
	known, late set
}

type set map[string]bool

func (s set) has(t *Thing) bool { return s[t.MRN] }

// walker works the truth out in the plainest way there is: it goes through all links again and again until nothing changes. It takes nothing from the service, and goes by what each link was made to mean.
type walker struct {
	c     *Catalogue
	hides set // also what nobody sees
	links []Link
	// holds are the parts directly in each thing
	holds map[string][]string
}

func (c *Catalogue) seenBy(hidden []string) *walker {
	w := &walker{c: c, hides: set{}, holds: map[string][]string{}}
	for _, h := range hidden {
		w.hides[h] = true
	}
	for _, t := range c.Things {
		if t.Unseen {
			w.hides[t.MRN] = true
		}
	}
	for _, l := range c.Links {
		if w.hides.has(l.From) || w.hides.has(l.To) {
			continue
		}
		w.links = append(w.links, l)
		if l.means == unsaid {
			w.links = w.links[:len(w.links)-1]
		}
		if l.means == part {
			w.holds[l.From.MRN] = append(w.holds[l.From.MRN], l.To.MRN)
		}
	}
	return w
}

// inside is a set with all its parts at any depth.
func (w *walker) inside(of set) set {
	out := set{}
	at := make([]string, 0, len(of))
	for m := range of {
		at = append(at, m)
	}
	for len(at) > 0 {
		m := at[0]
		at = at[1:]
		if !out[m] {
			out[m] = true
			at = append(at, w.holds[m]...)
		}
	}
	return out
}

// around is all that a set is a part of, at any distance.
func (w *walker) around(of set) set {
	out := set{}
	for grew := true; grew; {
		grew = false
		for _, l := range w.links {
			if l.means == part && (of.has(l.To) || out.has(l.To)) && !out.has(l.From) {
				out[l.From.MRN], grew = true, true
			}
		}
	}
	return out
}

// families are the things of a name, those that belong together in one.
func (w *walker) families(name string) []set {
	for _, t := range w.c.Things {
		if t.Old != "" && t.Old == name {
			name = t.MRN
		}
	}
	var all []set
	for _, t := range w.c.Things {
		if w.hides.has(t) || t.Placeholder {
			continue
		}
		if t.MRN == name {
			return []set{{t.MRN: true}}
		}
		if called(t, name) {
			all = append(all, set{t.MRN: true})
		}
	}
	together := func(a, b set) bool {
		for m := range w.inside(a) {
			if b[m] {
				return true
			}
		}
		for m := range w.inside(b) {
			if a[m] {
				return true
			}
		}
		for _, l := range w.links {
			if (l.Relation == "EXPOSES" || l.Relation == "DEPLOYS") && (a.has(l.From) && b.has(l.To) || b.has(l.From) && a.has(l.To)) {
				return true
			}
		}
		return false
	}
	for again := true; again; {
		again = false
		for i := 0; i < len(all) && !again; i++ {
			for j := i + 1; j < len(all) && !again; j++ {
				if together(all[i], all[j]) {
					for m := range all[j] {
						all[i][m] = true
					}
					all, again = slices.Delete(all, j, j+1), true
				}
			}
		}
	}
	return all
}

// reach goes along links of one meaning from a set until nothing is new, up to the steps of a walk, and says whether there was more.
func (w *walker) reach(from set, next func(Link) (from, to *Thing, ok bool)) (found set, more bool) {
	found = set{}
	for step := 1; ; step++ {
		add := set{}
		for _, l := range w.links {
			if a, b, ok := next(l); ok && (from.has(a) || found.has(a)) && !from.has(b) && !found.has(b) {
				add[b.MRN] = true
			}
		}
		if len(add) == 0 {
			return found, false
		}
		if step > MaxSteps {
			return found, true
		}
		for m := range add {
			found[m] = true
		}
	}
}

// need gives who needs whom.
func need(l Link) (needed, needing *Thing, ok bool) {
	switch l.means {
	case needs:
		return l.From, l.To, true
	case needsBack:
		return l.To, l.From, true
	}
	return nil, nil, false
}

func (w *walker) stops(things, above set) (lost set, partly map[string][2]int, more bool) {
	lost = set{}
	gone := func(m string) bool { return things[m] || lost[m] }
	share := func(whole string) (n int) {
		for _, p := range w.holds[whole] {
			if gone(p) {
				n++
			}
		}
		return n
	}
	for step := 1; ; step++ {
		add := set{}
		for _, l := range w.links {
			if from, to, ok := need(l); ok && gone(from.MRN) && !gone(to.MRN) && !above.has(to) {
				add[to.MRN] = true
			}
		}
		if len(add) == 0 {
			break
		}
		if step > MaxSteps {
			more = true
			break
		}
		for m := range add {
			lost[m] = true
		}
		for grew := true; grew; {
			grew = false
			for whole, parts := range w.holds {
				if !gone(whole) && !above[whole] && share(whole) == len(parts) {
					lost[whole], grew = true, true
				}
			}
		}
	}
	partly = map[string][2]int{}
	for whole, parts := range w.holds {
		if n := share(whole); n > 0 && !gone(whole) && !above[whole] {
			partly[whole] = [2]int{n, len(parts)}
		}
	}
	return lost, partly, more
}

func only(list string, more bool) set {
	if more {
		return set{list: true}
	}
	return set{}
}

// relation is how a relation may be named.
func relation(name string) string {
	if name == "" || strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") != "" {
		return OtherRelation
	}
	return name
}

// truth is what is true of a question.
func (c *Catalogue) truth(ask Ask) truth {
	w := c.seenBy(ask.Hidden)
	t := truth{lists: map[string]set{}, partly: map[string][2]int{}, more: set{}, mustSay: set{}, maySay: set{}, known: set{}, late: set{}, families: w.families(ask.Name)}
	switch len(t.families) {
	case 0:
		t.outcome = Unknown
		return t
	case 1:
		t.outcome, t.about = Answered, t.families[0]
	default:
		t.outcome = Which
		return t
	}
	things, above := w.inside(t.about), w.around(t.about)
	for _, l := range Lists[ask.Question] {
		t.lists[l] = set{}
	}
	put := func(list string, x *Thing) {
		if !things.has(x) && (list == ListPartOf || !above.has(x)) {
			t.lists[list][x.MRN] = true
		}
	}
	switch ask.Question {
	case Stops:
		var more bool
		t.lists[ListStops], t.partly, more = w.stops(things, above)
		t.more = only(ListStops, more)
	case Waits:
		after, later := w.reach(things, func(l Link) (*Thing, *Thing, bool) { return l.From, l.To, l.means == order })
		before, earlier := w.reach(things, func(l Link) (*Thing, *Thing, bool) { return l.To, l.From, l.means == order })
		t.lists[ListAfter], t.lists[ListBefore], t.more = after, before, only(ListAfter, later)
		if earlier {
			t.more[ListBefore] = true
		}
	case What:
		for _, l := range w.links {
			if l.means == part && t.about.has(l.From) && !t.about.has(l.To) {
				t.lists[ListParts][l.To.MRN] = true
			}
			if l.means == part && t.about.has(l.To) && !t.about.has(l.From) {
				put(ListPartOf, l.From)
			}
			if from, to, ok := need(l); ok && things.has(from) {
				put(ListNeededBy, to)
			} else if ok && things.has(to) {
				put(ListNeeds, from)
			}
		}
	case Changed:
		news := func(x *Thing) bool { return x.New && !slices.Contains(c.Fresh, x.Provider) }
		for _, x := range c.Things {
			if things.has(x) && !t.about.has(x) && news(x) {
				t.lists[ListNewParts][x.MRN] = true
			}
		}
		for _, l := range w.links {
			if !l.New || l.means == part || l.means == unheard || slices.Contains(c.Fresh, l.From.Provider) || slices.Contains(c.Fresh, l.To.Provider) {
				continue
			}
			if things.has(l.From) {
				put(ListNewLinks, l.To)
			} else if things.has(l.To) {
				put(ListNewLinks, l.From)
			}
		}
	}

	// What an answer speaks of
	spoken := set{}
	for m := range things {
		spoken[m] = true
	}
	for _, l := range t.lists {
		for m := range l {
			spoken[m] = true
		}
	}
	for m := range t.partly {
		spoken[m] = true
	}
	for _, l := range w.links {
		if !spoken.has(l.From) && !spoken.has(l.To) {
			continue
		}
		t.maySay[relation(l.Relation)] = true
		if l.means == unheard && (ask.Question == Stops || ask.Question == What) {
			t.mustSay[relation(l.Relation)] = true
		}
	}
	for m := range spoken {
		p := c.byMRN[m].Provider
		t.known[p] = true
		if slices.ContainsFunc(c.Late, func(l string) bool { return strings.EqualFold(l, p) }) {
			t.late[p] = true
		}
	}
	return t
}
