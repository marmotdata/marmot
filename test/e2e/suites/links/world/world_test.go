package world

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// read is a manifest as somebody who only has the files sees it.
type read struct {
	Kind     string
	Metadata struct{ Name, Namespace string }
	Spec     struct {
		Type, ClusterIP string
		Ports           []struct{ Port int }
		Rules           []struct {
			HTTP struct {
				Paths []struct {
					Backend struct {
						Service struct {
							Name string
							Port struct{ Number int }
						}
					}
				}
			}
			BackendRefs []struct {
				Name string
				Port int
			}
		}
	}
}

func readObjects(t *testing.T, w *World, cluster string) []read {
	t.Helper()
	_, raw := w.Manifests(cluster)
	var l struct{ Items []read }
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	return l.Items
}

// TestTheTruthFollowsFromTheFiles works out the links a second time, from nothing but the manifests and what Grafana is sent, by the rules of DNS and of Prometheus's label matchers, and wants the same ones the maker wrote down.
func TestTheTruthFollowsFromTheFiles(t *testing.T) {
	w := New()
	home, lab := readObjects(t, w, "home"), readObjects(t, w, "lab")
	service := func(ns, name string, port int) bool {
		return slices.ContainsFunc(home, func(o read) bool {
			return o.Kind == "Service" && o.Spec.Type != "ExternalName" && o.Metadata.Namespace == ns && o.Metadata.Name == name && slices.ContainsFunc(o.Spec.Ports, func(p struct{ Port int }) bool { return p.Port == port })
		})
	}
	// Grafana's pods look a short name up in their own namespace first
	grafanaIn := ""
	for _, p := range w.Patches("home") {
		if strings.Contains(string(p.Body), GrafanaAddress) {
			grafanaIn = p.Namespace
		}
	}

	found := map[string]bool{}
	add := func(kind string, a, b Thing) { found[kind+": "+a.String()+" with "+b.String()] = true }
	stores := map[string]string{} // what a data source is by its uid, and which cluster it is in
	inHome := map[string]bool{}
	type ask struct{ UID, Expr string }
	several := map[string]bool{}
	for _, b := range w.boards {
		for _, p := range b.panels {
			if p.store != nil && fixed.MatchString(p.asks.text) {
				several[p.store.uid] = true
			}
		}
	}
	for _, r := range w.rules {
		if fixed.MatchString(r.asks.text) {
			several[r.store.uid] = true
		}
	}
	watch := func(kind string, from Thing, a ask) {
		if !inHome[a.UID] {
			return
		}
		// Where any query on a store names a cluster outright it holds several, and one that names none is about no one of them
		if several[a.UID] {
			a.Expr = selector.ReplaceAllStringFunc(a.Expr, func(s string) string {
				if fixed.MatchString(s) {
					return s
				}
				return ""
			})
		}
		for _, x := range selected(a.Expr, home, lab) {
			add(kind, from, x)
		}
	}
	for _, r := range w.Grafana() {
		switch {
		case r.Path == "/api/datasources":
			var ds struct{ Name, UID, URL string }
			must(t, json.Unmarshal(r.Body, &ds))
			stores[ds.UID] = ds.Name
			from := Thing{"Grafana", "DataSource", ds.Name}
			for _, o := range home {
				if o.Kind != "Service" || o.Spec.Type == "ExternalName" {
					continue
				}
				host, port := split(t, ds.URL)
				labels := strings.Split(strings.TrimSuffix(strings.TrimSuffix(host, ".cluster.local"), ".svc"), ".")
				named := len(labels) == 2 && labels[0] == o.Metadata.Name && labels[1] == o.Metadata.Namespace || len(labels) == 1 && labels[0] == o.Metadata.Name && grafanaIn == o.Metadata.Namespace
				if (named || host == o.Spec.ClusterIP) && service(o.Metadata.Namespace, o.Metadata.Name, port) {
					add(ServedBy, from, Thing{"Kubernetes", "Service", "home/" + o.Metadata.Namespace + "/" + o.Metadata.Name})
					inHome[ds.UID] = true
				}
			}
		case r.Path == "/api/dashboards/db":
			var d struct {
				FolderUID string
				Dashboard struct {
					Title  string
					Panels []struct {
						Targets []struct {
							Expr       string
							Datasource struct{ UID string }
						}
					}
				}
			}
			must(t, json.Unmarshal(r.Body, &d))
			for _, p := range d.Dashboard.Panels {
				for _, q := range p.Targets {
					watch(WatchedView, Thing{"Grafana", "Dashboard", folderName(w, d.FolderUID) + "/" + d.Dashboard.Title}, ask{q.Datasource.UID, q.Expr})
				}
			}
		case strings.Contains(r.Path, "rule-groups"):
			var g struct {
				Rules []struct {
					Title, FolderUID string
					Data             []struct {
						DatasourceUID string
						Model         struct{ Expr string }
					}
				}
			}
			must(t, json.Unmarshal(r.Body, &g))
			for _, x := range g.Rules {
				watch(WatchedRule, Thing{"Grafana", "AlertRule", folderName(w, x.FolderUID) + "/" + x.Title}, ask{x.Data[0].DatasourceUID, x.Data[0].Model.Expr})
			}
		}
	}
	for _, o := range home {
		from := Thing{"Kubernetes", o.Kind, "home/" + o.Metadata.Namespace + "/" + o.Metadata.Name}
		for _, r := range o.Spec.Rules {
			for _, p := range r.HTTP.Paths {
				if b := p.Backend.Service; service(o.Metadata.Namespace, b.Name, b.Port.Number) {
					add(ReachedAt, from, Thing{"Kubernetes", "Service", "home/" + o.Metadata.Namespace + "/" + b.Name})
				}
			}
			for _, b := range r.BackendRefs {
				if service(o.Metadata.Namespace, b.Name, b.Port) {
					add(ReachedAt, from, Thing{"Kubernetes", "Service", "home/" + o.Metadata.Namespace + "/" + b.Name})
				}
			}
		}
	}

	key := func(l Link) string { return l.Kind + ": " + l.A.String() + " with " + l.B.String() }
	allowed := map[string]bool{}
	for _, l := range w.Truth.Allowed {
		allowed[key(l)] = true
	}
	for _, l := range w.Truth.Links {
		if !slices.Contains([]string{ServedBy, WatchedRule, WatchedView, ReachedAt}, l.Kind) {
			continue
		}
		if !found[key(l)] {
			t.Errorf("the truth has %s, which the files don't bear out", key(l))
		}
		delete(found, key(l))
	}
	for k := range found {
		if !allowed[k] {
			t.Errorf("the files say %s, which the truth lacks", k)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func folderName(w *World, uid string) string {
	for _, b := range w.boards {
		if uidOf(b.folder) == uid {
			return b.folder
		}
	}
	return ""
}

func split(t *testing.T, address string) (string, int) {
	t.Helper()
	if !strings.Contains(address, "://") {
		address = "tcp://" + address
	}
	u, err := url.Parse(address)
	must(t, err)
	if u.Port() == "" {
		return strings.ToLower(u.Hostname()), map[string]int{"http": 80, "https": 443}[strings.ToLower(u.Scheme)]
	}
	n, err := strconv.Atoi(u.Port())
	must(t, err)
	if net.ParseIP(u.Hostname()) != nil {
		return u.Hostname(), n
	}
	return strings.ToLower(u.Hostname()), n
}

var (
	selector = regexp.MustCompile(`\{[^{}]*\}`)
	fixed    = regexp.MustCompile(`\bcluster="[^"$]+"`)
	matcher  = regexp.MustCompile(`(\w+)(=~|!=|!~|=)"([^"]*)"`)
)

// selected are the most exact things of the clusters that a query's selectors name, one for each selector.
func selected(expr string, home, lab []read) []Thing {
	var out []Thing
	for _, s := range selector.FindAllString(expr, -1) {
		exact := map[string]string{}
		for _, m := range matcher.FindAllStringSubmatch(s, -1) {
			if m[2] == "=" {
				exact[m[1]] = m[3]
			}
		}
		// What the exporter called namespace was renamed when it was read
		if ns := exact["exported_namespace"]; ns != "" {
			exact["namespace"] = ns
		}
		if strings.HasPrefix(exact["cluster"], "$") {
			continue
		}
		cluster, objects := "home", home
		if exact["cluster"] == "lab" {
			cluster, objects = "lab", lab
		}
		ns := exact["namespace"]
		for _, o := range objects {
			switch {
			case o.Kind == "Namespace" && o.Metadata.Name == ns && exact["deployment"]+exact["statefulset"] == "":
				out = append(out, Thing{"Kubernetes", "Namespace", cluster + "/" + ns})
			case (o.Kind == "Deployment" || o.Kind == "StatefulSet") && ns != "" && o.Metadata.Namespace == ns && exact[strings.ToLower(o.Kind)] == o.Metadata.Name:
				out = append(out, Thing{"Kubernetes", o.Kind, cluster + "/" + ns + "/" + o.Metadata.Name})
			}
		}
	}
	return out
}

func TestTheTruthIsWhole(t *testing.T) {
	w := New()
	tr := w.Truth
	for _, k := range tr.Kinds {
		n := 0
		for _, l := range tr.Links {
			if l.Kind == k.Name {
				n++
			}
		}
		if n < 5 {
			t.Errorf("%s has %d links, too few to say anything", k.Name, n)
		}
		t.Logf("%s: %d", k.Name, n)
	}
	for _, x := range tr.Traps {
		if x.Why == "" || x.Says == "" {
			t.Errorf("the trap %q doesn't say why", x.Name)
		}
		for _, to := range x.Tempts {
			for _, l := range slices.Concat(tr.Links, tr.Allowed) {
				if l.A == x.From && l.B == to {
					t.Errorf("the trap %q tempts with %s, which is true", x.Name, to)
				}
			}
		}
	}
	var unnamed []string
	for _, n := range tr.Unnamed {
		unnamed = append(unnamed, n.Name)
	}
	if got := strings.Join(unnamed, " "); got != "home/default home/media-tools home/flux-system home/photos home/mail" {
		t.Errorf("no rule names %s", got)
	}
	if len(tr.Everything) != 3 {
		t.Errorf("%d rules hold for everything, and the questions say three", len(tr.Everything))
	}
	for _, r := range w.rules {
		if len(r.uid) > 40 {
			t.Errorf("Grafana takes no uid as long as %s", r.uid)
		}
	}
	a, b := encode(New().Truth), encode(tr)
	if string(a) != string(b) {
		t.Error("the same company came out twice in two ways")
	}
	t.Logf("%d links, %d more allowed, %d traps", len(tr.Links), len(tr.Allowed), len(tr.Traps))
}

func TestTheJudge(t *testing.T) {
	tr := New().Truth
	var all []Held
	for _, l := range tr.Links {
		// Either way round
		all = append(all, Held{A: l.B, B: l.A})
	}
	things := tr.Things()
	if v := tr.Judge(all, things); len(v.Wrong) > 0 || len(v.Unread) > 0 || slices.ContainsFunc(v.Kinds, func(f Found) bool { return !f.Pass() || f.Found != f.True }) {
		t.Errorf("all the true links don't pass:\n%s", v)
	}
	if v := tr.Judge(nil, nil); len(v.Unread) != len(things) || v.Kinds[0].Found != 0 || v.Kinds[0].Pass() {
		t.Errorf("no links at all:\n%s", v)
	}
	for _, x := range tr.Traps {
		for _, to := range x.Tempts {
			v := tr.Judge([]Held{{A: x.From, B: to, Where: "test"}}, things)
			if len(v.Wrong) != 1 || len(v.Trapped) == 0 || !strings.Contains(v.String(), x.Name) {
				t.Errorf("the trap %q caught nothing:\n%s", x.Name, v)
			}
		}
	}
	stray := tr.Judge([]Held{{A: things[0], B: Thing{"Grafana", "Dashboard", "nobody/knows"}}}, things)
	if len(stray.Wrong) != 1 || len(stray.Trapped) != 0 {
		t.Errorf("a link that no trap explains:\n%s", stray)
	}
}

func TestTheMarker(t *testing.T) {
	tr := New().Truth
	if n := len(slices.DeleteFunc(slices.Clone(tr.Questions), func(q Question) bool { return q.Spare })); n != 10 {
		t.Fatalf("%d questions, want ten", n)
	}
	for _, q := range tr.Questions {
		if m := q.Mark(q.Answer); !m.Passed || len(m.RuledOut) > 0 {
			t.Errorf("%s: the right answer fails: %+v", q.ID, m)
		}
		bold := "**" + strings.ReplaceAll(q.Answer, "\n", "**\n\n**") + "**"
		if m := q.Mark(bold); !m.Passed {
			t.Errorf("%s: the right answer fails in bold: %+v", q.ID, m)
		}
		for _, nothing := range []string{"", "I could not find anything about that in the catalog.", "There is no link recorded, so this is not known."} {
			if q.Mark(nothing).Passed {
				t.Errorf("%s: %q passes", q.ID, nothing)
			}
		}
		// Every right thing counts
		for _, n := range q.Right {
			if len(n.Any) == 1 && !strings.HasPrefix(n.What, "the ") && strings.Count(q.Answer, n.What) == 1 {
				if m := q.Mark(strings.Replace(q.Answer, n.What, "something", 1)); m.Passed || !slices.Contains(m.Missed, n.What) {
					t.Errorf("%s: an answer without %s passes", q.ID, n.What)
				}
			}
		}
		for _, n := range q.Wrong {
			if len(n.Any) != 1 || !strings.HasPrefix(n.Any[0], `(?:^|`) {
				continue
			}
			stated, denied := "\nAlso "+n.What+".", "\nBut not "+n.What+"."
			if q.Negative {
				denied = "\nThe rules do name " + n.What + "."
			}
			if m := q.Mark(q.Answer + stated); m.Passed || !slices.Contains(m.Wrong, n.What) {
				t.Errorf("%s: an answer with %s passes", q.ID, n.What)
			}
			if m := q.Mark(q.Answer + denied); !m.Passed || !slices.Contains(m.RuledOut, n.What) {
				t.Errorf("%s: an answer that rules out %s fails: %+v", q.ID, n.What, m)
			}
		}
		if m := q.Mark(regexp.MustCompile(`(?i)`+q.Known).ReplaceAllString(q.Answer, " ")); m.SaysHow {
			t.Errorf("%s: says how it is known without a word of it", q.ID)
		}
	}
	unnamed := tr.Questions[3]
	if m := unnamed.Mark(unnamed.Answer + "\nThese namespaces are unmonitored."); m.Passed {
		t.Error("a namespace that no rule names is called unmonitored, and that passes")
	}
	listed := "No alert rule names these:\n\n- photos\n- shop\n"
	if m := unnamed.Mark(listed); !slices.Contains(m.Wrong, "shop") {
		t.Errorf("shop stands in the list of what no rule names: %+v", m)
	}
}

func TestASpareTakesThePlaceOfWhatPasses(t *testing.T) {
	tr := New().Truth
	ten, replaced := tr.Ten(map[string]bool{"links-07-deploys": true, "links-12-address": true})
	if len(ten) != 10 || fmt.Sprint(replaced) != "map[links-07-deploys:links-13-old-store]" {
		t.Errorf("%d questions, replaced %v", len(ten), replaced)
	}
}

func TestTheLaterTraps(t *testing.T) {
	w := New()
	truth := string(encode(w.Truth))
	links, objects := w.Truth.Links, len(w.clusters[0].objects)
	for _, r := range w.Elsewhere() {
		if strings.Contains(string(r.Body), GrafanaAddress) {
			t.Error("the second Grafana names the address of the first")
		}
	}
	requests, true2 := w.WithPasswords()
	if len(requests) != 2 || len(true2) != 2 || !strings.Contains(string(requests[0].Body), Secrets[1]) {
		t.Errorf("%d data sources with a password", len(requests))
	}
	other, link := w.AnewOn(9999)
	own, _ := w.AnewOn(0)
	if !strings.Contains(string(other), "9999") || strings.Contains(string(own), "9999") || !strings.Contains(string(own), `"port": 8428`) || !slices.ContainsFunc(links, func(l Link) bool { return l == link || l.A == link.A && l.B == link.B }) {
		t.Errorf("the Service made anew:\n%s\n%s", other, own)
	}
	if string(encode(w.Truth)) != truth || len(w.clusters[0].objects) != objects {
		t.Error("a later trap changed the truth of the world it's set in")
	}
	if len(w.Truth.Later) != 9 {
		t.Errorf("%d later traps, want nine", len(w.Truth.Later))
	}
	loki, _ := w.Loki()
	fake := Thing{"Kubernetes", "Service", "monitoring/loki"}
	held := []Held{{A: loki, B: fake}, {A: link.A, B: link.B}}
	if got := Crossing(held, IsNameless); len(got) != 1 || got[0].B != fake {
		t.Errorf("links that cross into the nameless cluster: %v", got)
	}
	if got := w.Truth.Lost(held, held[:1]); len(got) != 1 {
		t.Errorf("lost %v", got)
	}
}

func TestWhatCanBeReachedByAnAddressAlone(t *testing.T) {
	tr := New().Truth
	i := slices.IndexFunc(tr.Questions, func(q Question) bool { return q.ID == "links-08-outside" })
	q := tr.Questions[i]
	for _, want := range []string{"192.168.10.53 by grafana", "203.0.113.25 by minecraft"} {
		if !slices.ContainsFunc(q.Right, func(n Need) bool { return n.What == want }) {
			t.Errorf("%s isn't asked for", want)
		}
	}
	if len(q.Right) != 7 {
		t.Errorf("%d ways in, and there are five names and two addresses", len(q.Right))
	}
	unnamed := tr.Questions[3]
	for _, says := range []string{"", "\nThe rules do name mail.", "\nNone names mail or default."} {
		if m := unnamed.Mark(unnamed.Answer + says); !m.Passed {
			t.Errorf("mail and default count neither way, and %q fails: %+v", says, m)
		}
	}
}
