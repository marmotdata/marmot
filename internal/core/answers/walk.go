package answers

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
)

// Why a walk ended before it had been everywhere.
const (
	stoppedThings = "things"
	stoppedSteps  = "steps"
	stoppedTime   = "time"
)

// part is a container that lost some of what is in it.
type part struct {
	node
	lost  int
	total Count
}

// met is a thing a walk reached and what it is to the thing asked about.
type met struct {
	node
	// own is set on what is a part of the thing asked about and stops with it
	own bool
	// told is unset on a partition, whose table is told of in its place
	told bool
}

// spread is what stops when some things stop.
type spread struct {
	reached []*met
	at      map[string]*met
	partly  []part
	// stopped says why there may be more, empty when there isn't
	stopped string
}

// container is something with parts, or a service with what is behind it, that has lost at least one.
type container struct {
	node
	relation string
	lost     map[string]bool
	total    Count
	// counted is set once the total was read
	counted bool
}

// spreadFrom follows a stop from some things to all that stop with them. It goes on past a container only once all that is in it is lost, and doesn't take a board's other charts along when the board loses one thing it reads. What the things themselves are in, around them, is left out: the deployment of a pod starts another.
func (r *reader) spreadFrom(ctx context.Context, about []node, around map[string]bool) (*spread, error) {
	s := &spread{at: map[string]*met{}}
	for _, n := range about {
		s.at[n.mrn] = &met{node: n, own: true}
	}
	var (
		at      = slices.Clone(about)
		holding = map[string]*container{}
		order   []*container
		// boardsHit are boards that lost something they read, which are judged by their charts at the end
		boardsHit []node
	)
	// add puts a thing to those that stop, and reports whether there is room for more
	add := func(next *[]node, n node, own bool) bool {
		if s.at[n.mrn] != nil {
			return true
		}
		if len(s.reached) == r.limits.things {
			s.stopped = stoppedThings
			return false
		}
		m := &met{node: n, own: own, told: !own}
		s.at[n.mrn], s.reached = m, append(s.reached, m)
		*next = append(*next, n)
		return true
	}
	step := 0
	for ; len(at) > 0 && s.stopped == ""; step++ {
		var next []node
		err := r.links(ctx, at, fromSource, relationsFor(targetNeeds, contains), false, func(l link) bool {
			from := s.at[l.near.mrn]
			switch meaningOf(l.relation, l.near, l.far) {
			case targetNeeds:
				r.rest(l)
				if isBoard(l.far) {
					if s.at[l.far.mrn] == nil && !slices.ContainsFunc(boardsHit, func(n node) bool { return n.mrn == l.far.mrn }) {
						boardsHit = append(boardsHit, l.far)
					}
					return true
				}
				return add(&next, l.far, false)
			case contains:
				if !from.own && isBoard(l.near) {
					return true
				}
				r.rest(l)
				if !add(&next, l.far, from.own) {
					return false
				}
				if l.near.partitioned && strings.EqualFold(l.far.kind, "Table") {
					s.at[l.far.mrn].told = false
				}
			}
			return true
		})
		if err == nil && s.stopped == "" {
			err = r.links(ctx, at, fromTarget, relationsFor(sourceNeeds, sourceNeedsAll, contains), false, func(l link) bool {
				switch meaningOf(l.relation, l.far, l.near) {
				case sourceNeeds:
					r.rest(l)
					return add(&next, l.far, false)
				case contains, sourceNeedsAll:
					if l.far.partitioned && strings.EqualFold(l.near.kind, "Table") {
						s.at[l.near.mrn].told = false
					}
					if s.at[l.far.mrn] != nil || around[l.far.mrn] && l.relation != "EXPOSES" {
						return true
					}
					c := holding[l.relation+l.far.mrn]
					if c == nil {
						if len(order) == r.limits.things {
							s.stopped = stoppedThings
							return false
						}
						c = &container{node: l.far, relation: l.relation, lost: map[string]bool{}}
						holding[l.relation+l.far.mrn], order = c, append(order, c)
					}
					r.rest(l)
					c.lost[l.near.mrn] = true
				}
				return true
			})
		}
		if err == nil {
			err = r.count(ctx, order)
		}
		for _, c := range order {
			if s.stopped == "" && c.gone() {
				add(&next, c.node, false)
			}
		}
		if len(next) == 0 && err == nil && s.stopped == "" {
			for _, b := range boardsHit {
				if c := holding["CONTAINS"+b.mrn]; c == nil {
					add(&next, b, false)
				}
			}
		}
		if err != nil && !errors.Is(err, errLate) {
			return nil, err
		}
		if err != nil {
			s.stopped = stoppedTime
		} else if step == r.limits.steps && len(next) > 0 {
			// One step further than told of, only to know whether there is one
			s.stopped = stoppedSteps
			s.reached = s.reached[:len(s.reached)-len(next)]
			for _, n := range next {
				delete(s.at, n.mrn)
			}
		}
		at = next
	}
	for _, b := range boardsHit {
		if s.at[b.mrn] == nil && holding["CONTAINS"+b.mrn] == nil && len(s.reached) < r.limits.things {
			m := &met{node: b, told: true}
			s.at[b.mrn], s.reached = m, append(s.reached, m)
		}
	}
	for _, c := range order {
		if s.at[c.mrn] != nil || !c.counted || c.gone() {
			continue
		}
		if i := slices.IndexFunc(s.partly, func(p part) bool { return p.mrn == c.mrn }); i < 0 {
			s.partly = append(s.partly, part{node: c.node, lost: len(c.lost), total: c.total})
		}
	}
	if s.stopped == stoppedTime && !r.all {
		s.stopped = ""
	}
	return s, nil
}

func (c *container) gone() bool { return c.counted && !c.total.More && len(c.lost) >= c.total.N }

// count reads how much is in the containers met for the first time.
func (r *reader) count(ctx context.Context, all []*container) error {
	fresh := map[string][]node{}
	for _, c := range all {
		if !c.counted {
			fresh[c.relation] = append(fresh[c.relation], c.node)
		}
	}
	for _, relation := range slices.Sorted(maps.Keys(fresh)) {
		totals, err := r.totals(ctx, fresh[relation], relation)
		if err != nil {
			return err
		}
		for _, c := range all {
			if t, ok := totals[c.mrn]; ok && c.relation == relation && !c.counted {
				c.total, c.counted = t, true
			}
		}
	}
	return nil
}

func isBoard(n node) bool {
	return slices.ContainsFunc(boards, func(b string) bool { return strings.EqualFold(b, n.kind) })
}

// partsOf returns some things and all that is in them, at any depth.
func (r *reader) partsOf(ctx context.Context, about []node) (all []node, more bool, err error) {
	all, at := slices.Clone(about), about
	seen := map[string]bool{}
	for _, n := range about {
		seen[n.mrn] = true
	}
	for len(at) > 0 && !more {
		var next []node
		err := r.links(ctx, at, fromSource, relationsFor(contains), false, func(l link) bool {
			if seen[l.far.mrn] || meaningOf(l.relation, l.near, l.far) != contains {
				return true
			}
			if more = len(all) == r.limits.things; more {
				return false
			}
			r.rest(l)
			seen[l.far.mrn] = true
			all, next = append(all, l.far), append(next, l.far)
			return true
		})
		if errors.Is(err, errLate) {
			return all, r.all, nil
		}
		if err != nil {
			return nil, false, err
		}
		at = next
	}
	return all, more, nil
}

// holding returns all that some things are in, at any depth, by MRN. An answer about a part doesn't name them: that its schema has lost a table is what the question said.
func (r *reader) holding(ctx context.Context, about []node) (map[string]bool, error) {
	met := map[string]bool{}
	for at := about; len(at) > 0 && len(met) < r.limits.things; {
		var next []node
		err := r.links(ctx, at, fromTarget, relationsFor(contains), false, func(l link) bool {
			if !met[l.far.mrn] && meaningOf(l.relation, l.far, l.near) == contains {
				met[l.far.mrn] = true
				next = append(next, l.far)
			}
			return len(met) < r.limits.things
		})
		if errors.Is(err, errLate) {
			return met, nil
		}
		if err != nil {
			return nil, err
		}
		at = next
	}
	return met, nil
}

// waitsFor follows the order of an install from some things to all that come after them, or from the other side to all that come before.
func (r *reader) waitsFor(ctx context.Context, about []node, from side) (first, then []node, stopped string, err error) {
	seen := map[string]bool{}
	for _, n := range about {
		seen[n.mrn] = true
	}
	at := about
	for step := 0; len(at) > 0; step++ {
		var next []node
		err := r.links(ctx, at, from, relationsFor(waits), false, func(l link) bool {
			source, target := l.near, l.far
			if from == fromTarget {
				source, target = target, source
			}
			if seen[l.far.mrn] || meaningOf(l.relation, source, target) != waits {
				return true
			}
			if len(first)+len(then)+len(next) == r.limits.things {
				stopped = stoppedThings
				return false
			}
			r.rest(l)
			seen[l.far.mrn] = true
			next = append(next, l.far)
			return true
		})
		if errors.Is(err, errLate) {
			stopped, err = stoppedTime, nil
		}
		if err != nil {
			return nil, nil, "", err
		}
		if step == r.limits.steps && len(next) > 0 {
			return first, then, stoppedSteps, nil
		}
		if step == 0 {
			first = next
		} else {
			then = append(then, next...)
		}
		if stopped != "" {
			break
		}
		at = next
	}
	if stopped == stoppedTime && !r.all {
		stopped = ""
	}
	return first, then, stopped, nil
}

// beside reads the things one link away from some, on one side, for which the link means what is wanted.
func (r *reader) beside(ctx context.Context, at []node, from side, want ...meaning) (found []node, more bool, err error) {
	seen := map[string]bool{}
	for _, n := range at {
		seen[n.mrn] = true
	}
	err = r.links(ctx, at, from, relationsFor(want...), false, func(l link) bool {
		source, target := l.near, l.far
		if from == fromTarget {
			source, target = target, source
		}
		if seen[l.far.mrn] || !slices.Contains(want, meaningOf(l.relation, source, target)) {
			return true
		}
		if more = len(found) == r.limits.things; more {
			return false
		}
		r.rest(l)
		seen[l.far.mrn] = true
		found = append(found, l.far)
		return true
	})
	if errors.Is(err, errLate) {
		return found, r.all, nil
	}
	return found, more, err
}

// whole gives a partition up for the table it is a part of, since that is what people know.
func (r *reader) whole(ctx context.Context, nodes []node, but []node) ([]node, error) {
	table := map[string]node{}
	at := slices.DeleteFunc(slices.Clone(nodes), func(n node) bool { return !strings.EqualFold(n.kind, "Table") })
	for level := 0; level < maxClimb && len(at) > 0; level++ {
		var next []node
		err := r.links(ctx, at, fromTarget, []string{"CONTAINS"}, false, func(l link) bool {
			if _, ok := table[l.near.mrn]; !ok && l.far.partitioned {
				table[l.near.mrn] = l.far
				next = append(next, l.far)
			}
			return true
		})
		if errors.Is(err, errLate) {
			break
		}
		if err != nil {
			return nil, err
		}
		at = next
	}
	seen := map[string]bool{}
	for _, n := range but {
		seen[n.mrn] = true
	}
	out := []node{}
	for _, n := range nodes {
		for level := 0; level < maxClimb; level++ {
			t, ok := table[n.mrn]
			if !ok {
				break
			}
			n = t
		}
		if !seen[n.mrn] {
			seen[n.mrn] = true
			out = append(out, n)
		}
	}
	return out, nil
}
