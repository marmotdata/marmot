package world

import (
	"fmt"
	"slices"
	"strings"
)

// store is a Grafana data source.
type store struct {
	Thing
	name, uid, kind, url string
}

// asks is a query as it is written, and what it is about. Both come from the same call, so a query can't say one thing and the truth another.
type asks struct {
	text string
	// about are the most exact things it names, and also the wider ones, such as the namespace of a workload
	about, also []Thing
	// everything is a query about namespaces that names none, so that it holds for all of them
	everything bool
	trap       *Trap
}

type panel struct {
	title string
	store *store
	asks  asks
	// text is what a text panel says
	text string
}

type board struct {
	Thing
	folder, title, uid string
	panels             []panel
	variables          []object
}

type rule struct {
	Thing
	folder, title, uid string
	store              *store
	asks               asks
	board              *board
}

// uidOf is a title as Grafana has it in an address.
func uidOf(parts ...string) string {
	return strings.ReplaceAll(strings.ToLower(strings.Join(parts, "-")), " ", "-")
}

// store adds a data source that the Service serves. A nil Service is one that nothing in either cluster serves.
func (w *World) store(name, kind, url string, s *service) *store {
	st := &store{grafana("DataSource", name), name, uidOf(name), kind, url}
	w.stores = append(w.stores, st)
	if s != nil {
		w.link(ServedBy, st.Thing, s.Thing, "the address "+url)
		w.allow(ServedBy, st.Thing, s.runs.Thing, "through the Service")
	}
	return st
}

// falseStore adds a data source whose address only looks like something in a cluster.
func (w *World) falseStore(trap, name, kind, url, why string, tempts ...Thing) *store {
	st := w.store(name, kind, url, nil)
	w.Truth.Traps = append(w.Truth.Traps, Trap{trap, st.Thing, url, tempts, why})
	return st
}

// named is a target of a query: a namespace of the home cluster or a workload.
type named struct {
	matchers string
	about    Thing
	also     []Thing
}

func in(c *cluster, ns string) named {
	return named{fmt.Sprintf(`namespace="%s"`, ns), kube(c, "Namespace", ns), nil}
}

func of(s *service) named {
	x := s.runs
	return named{fmt.Sprintf(`namespace="%s",%s="%s"`, x.namespace, strings.ToLower(x.Type), x.name), x.Thing, []Thing{kube(x.cluster, "Namespace", x.namespace)}}
}

// logsOf names a workload by the app label its logs carry, which is no name of anything in Kubernetes, so only the namespace is certain.
func logsOf(s *service) named {
	x := s.runs
	return named{fmt.Sprintf(`namespace="%s",app="%s"`, x.namespace, x.name), kube(x.cluster, "Namespace", x.namespace), []Thing{x.Thing}}
}

// ask writes a query with each target's matchers in the place of a %s.
func ask(format string, targets ...named) asks {
	a := asks{}
	var fill []any
	for _, n := range targets {
		fill = append(fill, n.matchers)
		a.about, a.also = append(a.about, n.about), append(a.also, n.also...)
	}
	a.text = fmt.Sprintf(format, fill...)
	return a
}

// everywhere is a query that holds for every namespace of the cluster.
func everywhere(text string) asks { return asks{text: text, everything: true} }

// falseAsk is a query that seems to name what it isn't about. also are the things it is about that nobody has to find.
func falseAsk(trap, text, why string, tempts []Thing, also ...Thing) asks {
	return asks{text: text, also: also, trap: &Trap{Name: trap, Says: text, Tempts: tempts, Why: why}}
}

// with is a query that is about its targets and seems to name something more.
func (a asks) with(t asks) asks {
	a.trap = t.trap
	return a
}

// watches writes down what one query is about, for the rule, dashboard or panel it stands in. A panel's own links are true and nobody has to find them.
func (w *World) watches(kind string, from Thing, a asks, asked bool) {
	evidence := "the query " + a.text
	for _, x := range a.about {
		if asked {
			w.link(kind, from, x, evidence)
		} else {
			w.allow(kind, from, x, evidence)
		}
	}
	for _, x := range a.also {
		w.allow(kind, from, x, evidence)
	}
	if a.trap != nil {
		t := *a.trap
		t.From = from
		w.Truth.Traps = append(w.Truth.Traps, t)
	}
}

func (w *World) board(folder, title string, variables []object, panels ...panel) *board {
	b := &board{grafana("Dashboard", folder, title), folder, title, uidOf(folder, title), panels, variables}
	w.boards = append(w.boards, b)
	for _, p := range panels {
		if p.store == nil {
			continue
		}
		chart := grafana("Chart", folder, title, p.title)
		w.contains(b.Thing, chart)
		w.link(FeedsFrom, p.store.Thing, chart, "the panel's data source")
		w.link(FeedsFrom, p.store.Thing, b.Thing, "a panel's data source")
		w.watches(WatchedView, b.Thing, p.asks, true)
		w.watches(WatchedView, chart, p.asks, false)
	}
	return b
}

func (w *World) rule(folder, title string, s *store, a asks, on *board) {
	r := &rule{grafana("AlertRule", folder, title), folder, title, uidOf("rule", title), s, a, on}
	w.rules = append(w.rules, r)
	w.link(FeedsFrom, s.Thing, r.Thing, "the rule's data source")
	w.watches(WatchedRule, r.Thing, a, true)
	if on != nil {
		w.link(ShownOn, r.Thing, on.Thing, "the rule's dashboard annotation")
	}
	if a.everything {
		w.Truth.Everything = append(w.Truth.Everything, r.Thing)
	}
}

// settle drops what was said twice, and an allowed link that is asked for elsewhere.
func (t *Truth) settle() {
	same := func(a, b Link) bool { return a.A == b.A && a.B == b.B || a.A == b.B && a.B == b.A }
	var links, allowed []Link
	for _, l := range t.Links {
		if i := slices.IndexFunc(links, func(o Link) bool { return same(o, l) }); i < 0 {
			links = append(links, l)
		} else if links[i].Kind != l.Kind {
			panic(fmt.Sprintf("%s and %s are linked as %q and as %q, so a link that is found can't be counted for one of them", l.A, l.B, l.Kind, links[i].Kind))
		}
	}
	for _, l := range t.Allowed {
		if !slices.ContainsFunc(slices.Concat(links, allowed), func(o Link) bool { return same(o, l) }) {
			allowed = append(allowed, l)
		}
	}
	t.Links, t.Allowed = links, allowed
}
