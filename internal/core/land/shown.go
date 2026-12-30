package land

import (
	"cmp"
	"math"
	"slices"
)

func (p *place) shownAs(part bool) Place {
	v := Place{ID: p.id, Name: p.name, NamedBy: p.namedBy, Rule: p.rung, Things: p.things, Places: []Place{}}
	if p.marks == nil || p.things == 0 {
		return v
	}
	// What was placed since the marks were worked out counts as understood until they are again
	unclear := min(p.marks.Unclear, p.things)
	known, fog := p.things-unclear, math.Round(100*float64(unclear)/float64(p.things))/100
	v.Known, v.Fog = &known, &fog
	for r, n := range p.marks.Why {
		if n > 0 {
			v.Unclear = append(v.Unclear, Unclear{Reason: Reasons[r], Things: min(n, p.things)})
		}
	}
	slices.SortStableFunc(v.Unclear, func(a, b Unclear) int { return cmp.Compare(b.Things, a.Things) })
	r := p.marks.Rests
	if r == nil {
		return v
	}
	if !part {
		v.Resting = resting(r.Out+r.In, r)
		return v
	}
	v.Resting = resting(r.Out, nil)
	in, low := r.In, relief(r.In)
	v.Inside, v.Relief = &in, &low
	return v
}

// resting says how many things rest on something, and more of them when r counts just those.
func resting(n int, r *rests) Resting {
	high := height(n)
	v := Resting{Depend: &n, Height: &high}
	if r != nil {
		v.DependSteps, v.DependUsed = r.Steps, &r.Used
	}
	return v
}

// tell adds to the things of a place what is known of those told of by themselves.
func (p *place) tell(things []Thing) {
	if p.named == nil {
		return
	}
	for i := range things {
		t := &things[i]
		at := slices.IndexFunc(p.named.Things, func(m mark) bool { return m.MRN == t.MRN })
		if at < 0 {
			continue
		}
		m := p.named.Things[at]
		fog := min(1, int(m.Lacks))
		t.Fog = &fog
		for r, name := range Reasons {
			if m.Lacks&(1<<r) != 0 {
				t.Lacks = append(t.Lacks, name)
			}
		}
		if m.Rests != nil {
			t.Resting = resting(m.Rests.Out, m.Rests)
		}
	}
}

// level is what is known of p beside its places.
func (p *place) level() Level {
	var l Level
	if p.marks == nil {
		return l
	}
	shown, ids := map[string]*place{}, map[string]string{}
	for _, k := range p.living() {
		if k.shown {
			shown[k.id], ids[k.id] = k, k.id
		}
	}
	l.Reads.Need = p.marks.Told || p.marks.Rests != nil
	l.Ties = nearness(p.marks.Ties, ids)
	for id, k := range shown {
		if k.marks == nil || k.marks.Rests == nil {
			continue
		}
		for _, lot := range k.marks.Rests.By {
			at, in := lot.Top, lot.Inner
			if p.rung == rungLand {
				if shown[at] == nil {
					continue
				}
				if in != "" {
					at += "/" + in
				}
			} else if at != p.id {
				if l.Out == nil {
					l.Out = map[string][][]any{}
				}
				l.Out[id] = append(l.Out[id], []any{at, lot.N})
				continue
			} else if at = in; shown[at] == nil {
				continue
			}
			if l.Reach == nil {
				l.Reach = map[string][][]any{}
			}
			l.Reach[id] = append(l.Reach[id], []any{at, lot.N})
		}
	}
	return l
}

// nearness says how near things belong that are linked: the links between two against all that each has, so that a link more between two others changes it little.
func nearness(ties []tie, ids map[string]string) [][]any {
	all := map[string]int{}
	for _, t := range ties {
		all[t.A] += t.N
		all[t.B] += t.N
	}
	var out [][]any
	for _, t := range ties {
		if ids[t.A] == "" || ids[t.B] == "" {
			continue
		}
		near := math.Sqrt(float64(t.N) / math.Sqrt(float64(all[t.A])*float64(all[t.B])))
		v := []any{ids[t.A], ids[t.B], math.Round(100*near) / 100, min(4, 1+int(math.Log10(float64(t.N))))}
		if t.Installs {
			v = append(v, "install")
		}
		out = append(out, v)
	}
	return out
}
