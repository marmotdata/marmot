package land

import (
	"math/bits"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/marmotdata/marmot/internal/fault"
)

const (
	// mostSteps is how far what rests on something is followed.
	mostSteps = 8
	// together is how many places or things are followed at a time, each as a bit of a number.
	together = 64
	// walkers is how many of those are followed at the same time.
	walkers = 3
)

// walker counts what stops when some things stop, as an answer to "what breaks if" does. It follows many in one go over the web, since what rests on them is largely the same.
type walker struct {
	*web
	notes            []note
	lost, lostBehind losing
	at, next         front
}

// note is what a walk notes of a thing, all in one so that it is fetched from memory once.
type note struct {
	// seen, own, around and told are for whom it was met, was one of those that stop first or a part of one, was around those, and was counted.
	seen, own, around, told uint64
	// who are those to go on from it for, now and in the step after.
	who [2]uint64
	// lost and lostBehind are where the counts of what stopped in and behind it are, from 1.
	lost, lostBehind uint32
}

// front is the things to go on from, and which of their two notes says for whom.
type front struct {
	who    int
	things []uint32
}

func (k *walker) add(f *front, n uint32, who uint64) {
	w := &k.notes[n].who[f.who]
	if *w == 0 {
		f.things = append(f.things, n)
	}
	*w |= who
}

func (k *walker) take(f *front, i int) (n uint32, who uint64) {
	n = f.things[i]
	w := &k.notes[n].who[f.who]
	who, *w = *w, 0
	return n, who
}

// losing counts for whom how many of the things in or behind others have stopped.
type losing [][together]uint32

// one counts one more of a thing whose counts are at the given place and returns for whom that makes all of them.
func (l *losing) one(at *uint32, who uint64, all uint32) (stops uint64) {
	if all == 1 {
		return who
	}
	if *at == 0 {
		*l = append(*l, [together]uint32{})
		*at = uint32(len(*l)) //nolint:gosec // G115: no more than there are things
	}
	c := &(*l)[*at-1]
	for ; who != 0; who &= who - 1 {
		b := bits.TrailingZeros64(who)
		if c[b]++; c[b] == all {
			stops |= 1 << b
		}
	}
	return stops
}

func newWalker(w *web) *walker {
	return &walker{web: w, notes: make([]note, len(w.mrns)), next: front{who: 1}}
}

// from follows what stops with each of the given lots of things, at most as many as go together. It calls tell once for each other thing and those it stops for first, as bits, with the number of steps it is away.
func (k *walker) from(lots [][]uint32, tell func(thing uint32, who uint64, step int)) {
	for i := range k.notes {
		k.notes[i] = note{}
	}
	k.lost, k.lostBehind, k.at.things, k.next.things = k.lost[:0], k.lostBehind[:0], k.at.things[:0], k.next.things[:0]
	for i, things := range lots {
		for _, t := range things {
			k.notes[t].own |= 1 << i
			k.notes[t].told |= 1 << i
			k.add(&k.next, t, 1<<i)
		}
	}
	// What they are in is not told of: that is known of who asks
	for i := 0; i < len(k.next.things); i++ {
		n := k.next.things[i]
		k.add(&k.at, n, k.notes[n].who[k.next.who])
	}
	for i := 0; i < len(k.at.things); i++ {
		n, who := k.take(&k.at, i)
		for _, arc := range k.links(n) {
			if m := arc >> howBits; arc&howMask == outward {
				if fresh := who &^ k.notes[m].around; fresh != 0 {
					k.notes[m].around |= fresh
					k.add(&k.at, m, fresh)
				}
			}
		}
	}
	k.at.things = k.at.things[:0]
	// What is in them stops with them
	for i := 0; i < len(k.next.things); i++ {
		n, who := k.take(&k.next, i)
		for _, arc := range k.links(n) {
			if m := arc >> howBits; arc&howMask == inward {
				if fresh := who &^ k.notes[m].own; fresh != 0 {
					if fresh &^= k.shownElsewhere(m); fresh != 0 {
						k.notes[m].own |= fresh
						k.add(&k.next, m, fresh)
					}
				}
			}
		}
	}
	for _, n := range k.next.things {
		k.notes[n].seen = k.notes[n].own
		k.add(&k.at, n, k.notes[n].own)
	}
	k.next.things = k.next.things[:0]
	for step := 1; step <= mostSteps && len(k.at.things) > 0; step++ {
		hit := func(m uint32, who uint64) {
			note := &k.notes[m]
			if who &^= note.seen; who == 0 {
				return
			}
			note.seen |= who
			k.add(&k.next, m, who)
			k.things(m, func(t uint32) {
				if fresh := who &^ k.notes[t].told; fresh != 0 {
					k.notes[t].told |= fresh
					tell(t, fresh, step)
				}
			})
		}
		for i := range k.at.things {
			n, who := k.take(&k.at, i)
			for _, arc := range k.links(n) {
				m := arc >> howBits
				switch arc & howMask {
				case passes:
					hit(m, who)
				case passesAll:
					hit(m, k.lostBehind.one(&k.notes[m].lostBehind, who, k.behind[m]))
				case inward:
					// A board that loses something it reads loses only the parts that read it
					if !k.classes[k.class[n]].showsParts {
						hit(m, who)
					}
				case outward:
					if lose := who &^ k.notes[m].around; lose != 0 {
						hit(m, k.lost.one(&k.notes[m].lost, lose, k.parts[m]))
					}
				}
			}
		}
		k.at.things = k.at.things[:0]
		k.at, k.next = k.next, k.at
	}
}

// shownElsewhere says for whom a part goes on because a board shows it that isn't one of those that stop first.
func (k *walker) shownElsewhere(part uint32) (who uint64) {
	if len(k.also[part]) == 0 {
		return 0
	}
	for _, arc := range k.links(part) {
		if m := arc >> howBits; arc&howMask == outward && k.classes[k.class[m]].showsParts {
			who |= ^k.notes[m].own
		}
	}
	return who
}

// follow shares lots of as many as go together among a few walkers.
func follow[T any](w *web, all []T, walk func(k *walker, some []T)) {
	lots := slices.Collect(slices.Chunk(all, together))
	var next atomic.Int64
	var done sync.WaitGroup
	var broke atomic.Bool
	for i := range min(walkers, len(lots), runtime.GOMAXPROCS(0)) {
		if i == len(w.walkers) {
			w.walkers = append(w.walkers, newWalker(w))
		}
		k := w.walkers[i]
		done.Go(func() {
			defer fault.Caught(nil, "Counting what stops with a part of the catalog failed", func() { broke.Store(true) })
			for i := next.Add(1) - 1; int(i) < len(lots); i = next.Add(1) - 1 {
				walk(k, lots[i])
			}
		})
	}
	done.Wait()
	// Counts with a part missing would be wrong, so the caller gets none
	if broke.Load() {
		panic("not all of the catalog could be counted")
	}
}

// rests counts what stops with the things of each of the given places.
func (w *web) rests(places []int32) {
	follow(w, places, func(k *walker, some []int32) {
		lots := make([][]uint32, len(some))
		// in is the place around each, and by how many of what stops lie in each place
		in, by := make([]int32, len(some)), make([][]int, len(some))
		for i, at := range some {
			p := k.places[at]
			p.marks.Rests = &rests{}
			lots[i], in[i], by[i] = k.members[at], nowhere, make([]int, len(k.places))
			if p.parent.parent != nil {
				in[i] = k.number[p.parent]
			}
		}
		k.from(lots, func(t uint32, who uint64, step int) {
			top, inner := k.top[t], k.inner[t]
			for ; who != 0; who &= who - 1 {
				i := bits.TrailingZeros64(who)
				r := k.places[some[i]].marks.Rests
				r.Steps = step
				if k.used[t] {
					r.Used++
				}
				if in[i] != nowhere && top == in[i] {
					r.In++
				} else {
					r.Out++
				}
				if top != nowhere {
					// From inside a place the others are seen as one each
					if inner != nowhere && (in[i] == nowhere || top == in[i]) {
						by[i][inner]++
					} else {
						by[i][top]++
					}
				}
			}
		})
		for i, at := range some {
			k.places[at].marks.Rests.By = k.lots(by[i])
		}
	})
}

// lots lists the places in which anything lies, the largest first, and sums those after the first many by the place they are in.
func (k *walker) lots(by []int) []lot {
	n := map[lot]int{}
	for at, count := range by {
		if count == 0 {
			continue
		}
		p := k.places[at]
		if p.parent.parent != nil {
			n[lot{Top: p.parent.id, Inner: p.id}] = count
		} else {
			n[lot{Top: p.id}] = count
		}
	}
	all := lots(n)
	if len(all) > lotsApart {
		rest := map[lot]int{}
		for _, l := range all[lotsApart:] {
			rest[lot{Top: l.Top}] += l.N
		}
		all = append(all[:lotsApart:lotsApart], lots(rest)...)
	}
	return all
}

// restsOn counts what stops with each of the marked things by itself.
func (w *web) restsOn(all []*mark) {
	follow(w, all, func(k *walker, some []*mark) {
		lots := make([][]uint32, len(some))
		for i, m := range some {
			m.Rests = &rests{}
			lots[i] = []uint32{m.at}
		}
		k.from(lots, func(t uint32, who uint64, step int) {
			used := k.used[t]
			for ; who != 0; who &= who - 1 {
				r := some[bits.TrailingZeros64(who)].Rests
				r.Out++
				r.Steps = step
				if used {
					r.Used++
				}
			}
		})
	})
}
