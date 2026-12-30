package land

import "slices"

// mostSteps is how far what rests on something is followed.
const mostSteps = 8

// walker counts what stops when some things stop, as an answer to "what breaks if" does. It goes over the same web many times, so what it noted of a thing in an earlier round is told by the number of that round rather than cleared.
type walker struct {
	*web
	round uint32
	// seen, own, around and told are the rounds in which a thing was met, was one of those that stop first or a part of one, was around those, and was counted.
	seen, own, around, told []uint32
	lost, lostBehind        []losing
	at, next                []uint32
}

// losing is how many of the things in or behind another have stopped.
type losing struct{ round, n uint32 }

func newWalker(w *web) *walker {
	n := len(w.mrns)
	return &walker{web: w, seen: make([]uint32, n), own: make([]uint32, n), around: make([]uint32, n), told: make([]uint32, n), lost: make([]losing, n), lostBehind: make([]losing, n)}
}

func (l *losing) one(round uint32) uint32 {
	if l.round != round {
		*l = losing{round: round}
	}
	l.n++
	return l.n
}

// from calls tell once for each other thing that stops with the given ones, with the number of steps it is away.
func (k *walker) from(things []uint32, tell func(thing uint32, step int)) {
	k.round++
	k.at, k.next = k.at[:0], k.next[:0]
	for _, t := range things {
		k.at = append(k.at, t)
		k.seen[t], k.own[t], k.told[t] = k.round, k.round, k.round
	}
	// What is in them stops with them, and what they are in is not told of: that is known of who asks
	for i := 0; i < len(k.at); i++ {
		for _, arc := range k.links(k.at[i]) {
			if m := arc >> howBits; arc&howMask == inward && k.own[m] != k.round && !k.shownElsewhere(m) {
				k.seen[m], k.own[m] = k.round, k.round
				k.at = append(k.at, m)
			}
		}
	}
	up := slices.Clone(things)
	for i := 0; i < len(up); i++ {
		for _, arc := range k.links(up[i]) {
			if m := arc >> howBits; arc&howMask == outward && k.around[m] != k.round {
				k.around[m] = k.round
				up = append(up, m)
			}
		}
	}
	for step := 1; step <= mostSteps && len(k.at) > 0; step++ {
		hit := func(m uint32) {
			if k.seen[m] == k.round {
				return
			}
			k.seen[m] = k.round
			k.next = append(k.next, m)
			k.things(m, func(t uint32) {
				if k.told[t] != k.round {
					k.told[t] = k.round
					tell(t, step)
				}
			})
		}
		for _, n := range k.at {
			for _, arc := range k.links(n) {
				m := arc >> howBits
				switch arc & howMask {
				case passes:
					hit(m)
				case passesAll:
					if k.lostBehind[m].one(k.round) == k.behind[m] {
						hit(m)
					}
				case inward:
					// A board that loses something it reads loses only the parts that read it
					if !k.classes[k.class[n]].showsParts {
						hit(m)
					}
				case outward:
					if k.around[m] != k.round && k.lost[m].one(k.round) == k.parts[m] {
						hit(m)
					}
				}
			}
		}
		k.at, k.next = k.next, k.at[:0]
	}
}

// shownElsewhere says whether a part goes on because a board shows it that isn't one of those that stop first.
func (k *walker) shownElsewhere(part uint32) bool {
	return len(k.also[part]) > 0 && slices.ContainsFunc(k.links(part), func(arc uint32) bool {
		m := arc >> howBits
		return arc&howMask == outward && k.own[m] != k.round && k.classes[k.class[m]].showsParts
	})
}
