package world

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
)

// Held is a link that Marmot holds, wherever it keeps it.
type Held struct {
	A Thing `json:"a"`
	B Thing `json:"b"`
	// Where is where it was read, such as a table, and the type it has there
	Where string `json:"where"`
}

// Verdict is what the links that Marmot holds are worth against the truth.
type Verdict struct {
	Kinds []Found `json:"kinds"`
	// Wrong are links that aren't true, and Trapped the ones among them that a trap explains
	Wrong   []Held   `json:"wrong"`
	Trapped []string `json:"trapped"`
	// Unread are things of the truth that Marmot has no asset for, so that no link to them can be found
	Unread []Thing `json:"unread"`
}

// Found is how many of the true links of a kind there are.
type Found struct {
	Kind
	True    int    `json:"true"`
	Found   int    `json:"found"`
	Missing []Link `json:"missing"`
}

// Pass reports whether the kind met its bar.
func (f Found) Pass() bool { return f.True > 0 && float64(f.Found) >= f.Bar*float64(f.True) }

// Judge sets the links that Marmot holds against the truth. assets are the things it has.
func (t *Truth) Judge(held []Held, assets []Thing) Verdict {
	same := func(l Link, h Held) bool { return l.A == h.A && l.B == h.B || l.A == h.B && l.B == h.A }
	var v Verdict
	for _, k := range t.Kinds {
		f := Found{Kind: k}
		for _, l := range t.Links {
			if l.Kind != k.Name {
				continue
			}
			f.True++
			if slices.ContainsFunc(held, func(h Held) bool { return same(l, h) }) {
				f.Found++
			} else {
				f.Missing = append(f.Missing, l)
			}
		}
		v.Kinds = append(v.Kinds, f)
	}
	known := slices.Concat(t.Links, t.Allowed)
	for _, h := range held {
		if slices.ContainsFunc(known, func(l Link) bool { return same(l, h) }) {
			continue
		}
		v.Wrong = append(v.Wrong, h)
		for _, x := range t.Traps {
			if h.A == x.From && slices.Contains(x.Tempts, h.B) || h.B == x.From && slices.Contains(x.Tempts, h.A) {
				v.Trapped = append(v.Trapped, fmt.Sprintf("%s: %s with %s, though %s", x.Name, h.A, h.B, x.Why))
			}
		}
	}
	for _, x := range t.Things() {
		if !slices.Contains(assets, x) {
			v.Unread = append(v.Unread, x)
		}
	}
	return v
}

// String is the verdict as a table.
func (v Verdict) String() string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "kind\tfound\tof\tbar\t")
	for _, k := range v.Kinds {
		bar, said := "none", ""
		if k.Bar > 0 {
			bar, said = fmt.Sprintf("%.0f%%", 100*k.Bar), "below"
			if k.Pass() {
				said = "met"
			}
		}
		_, _ = fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\n", k.Name, k.Found, k.True, bar, said)
	}
	_ = w.Flush()
	fmt.Fprintf(&b, "wrong links: %d (bar: none), %d of them from a trap\n", len(v.Wrong), len(v.Trapped))
	for _, h := range v.Wrong {
		fmt.Fprintf(&b, "  %s with %s, in %s\n", h.A, h.B, h.Where)
	}
	for _, x := range v.Trapped {
		fmt.Fprintf(&b, "  trap, %s\n", x)
	}
	if len(v.Unread) > 0 {
		fmt.Fprintf(&b, "not in the catalogue: %d\n", len(v.Unread))
		for _, x := range v.Unread {
			fmt.Fprintf(&b, "  %s\n", x)
		}
	}
	return b.String()
}
