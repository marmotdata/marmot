package world

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Question is one of the ten, with what a right answer names. The marks are regular expressions over the answer without its Markdown, whatever the case of its letters.
type Question struct {
	ID   string `json:"id"`
	Asks string `json:"asks"`
	// Spare takes the place of a question that already passes before anything is built
	Spare bool   `json:"spare,omitempty"`
	Right []Need `json:"right"`
	Wrong []Need `json:"wrong"`
	// Either are what an answer may name or leave out, or say either way, each with why. It counts neither for nor against it.
	Either []string `json:"either,omitempty"`
	// Negative is a question whose answer is itself a list of what isn't so. A wrong name is then excused by a line that says what is.
	Negative bool `json:"negative,omitempty"`
	// Known are the words that show how the answer is known
	Known string `json:"known"`
	// Unknown are the words that say what isn't known or isn't connected, where that is the truth
	Unknown string `json:"unknown,omitempty"`
	// Answer is a right answer, which the marker must pass
	Answer string `json:"answer"`
}

// Need is one thing that an answer names, by any of the expressions or by all of a list.
type Need struct {
	What string   `json:"what"`
	Any  []string `json:"any,omitempty"`
	All  []string `json:"all,omitempty"`
	// Always is a mistake that no other word in its line excuses
	Always bool `json:"always,omitempty"`
}

// word matches a name that stands by itself.
func word(name string) string {
	return `(?:^|[^\w-])` + strings.ReplaceAll(regexp.QuoteMeta(name), " ", `\s+`) + `(?:$|[^\w-])`
}

// near matches two names on one line.
func near(a, b string) string {
	a, b = regexp.QuoteMeta(a), regexp.QuoteMeta(b)
	return fmt.Sprintf(`\b%s\b[^\n]{0,200}\b%s\b|\b%s\b[^\n]{0,200}\b%s\b`, a, b, b, a)
}

// title is the last part of a thing's name, as people say it.
func title(t Thing) string { return t.Name[strings.LastIndex(t.Name, "/")+1:] }

func titles(things []Thing) []Need {
	var out []Need
	for _, t := range things {
		if n := title(t); !slices.ContainsFunc(out, func(o Need) bool { return o.What == n }) {
			out = append(out, Need{What: n, Any: []string{word(n)}})
		}
	}
	return out
}

func said(things []Thing) string {
	var out []string
	for _, n := range titles(things) {
		out = append(out, n.What)
	}
	return strings.Join(out, ", ")
}

// ends are the things of some types that a kind of link joins to one of these.
func (t *Truth) ends(kind string, to func(Thing) bool, types ...string) []Thing {
	var out []Thing
	for _, l := range t.Links {
		if l.Kind != kind {
			continue
		}
		for _, e := range [][2]Thing{{l.A, l.B}, {l.B, l.A}} {
			if to(e[1]) && slices.Contains(types, e[0].Type) && !slices.Contains(out, e[0]) {
				out = append(out, e[0])
			}
		}
	}
	return out
}

func minus(all []Thing, less ...[]Thing) []Thing {
	return slices.DeleteFunc(slices.Clone(all), func(t Thing) bool { return slices.Contains(slices.Concat(less...), t) })
}

// questions are ten and four spares, their answers filled in from the truth. All of it, the bars too, was written before a model was asked.
func (w *World) questions() []Question {
	t := &w.Truth
	is := func(want ...Thing) func(Thing) bool { return func(x Thing) bool { return slices.Contains(want, x) } }
	one := func(provider, typ, name string) Thing { return Thing{provider, typ, name} }
	under := func(prefix string) func(Thing) bool {
		return func(x Thing) bool { return strings.HasPrefix(x.Name+"/", prefix+"/") }
	}
	const board, alert = "Dashboard", "AlertRule"
	var seen []Thing
	for _, b := range w.boards {
		seen = append(seen, b.Thing)
	}
	for _, r := range w.rules {
		seen = append(seen, r.Thing)
	}
	readers := func(store string) []Thing {
		return t.ends(FeedsFrom, is(one("Grafana", "DataSource", store)), board, alert)
	}
	picker := []Thing{one("Grafana", board, "Cluster/Namespace picker")}
	const address, query = `\b(?:address|urls?|endpoint|point(?:s|ed|ing)? (?:at|to)|svc|10\.43)\b`, `\bquer(?:y|ies)\b|\bmatchers?\b|\bselectors?\b|\bexpressions?\b|namespace\s*=`
	const flux = `\bflux\b|\bkustomizations?\b|\bgitrepositor(?:y|ies)\b`
	whole := Need{What: "the rules that hold for every namespace", Any: []string{`\b(?:3|three)\b[^\n]{0,120}\b(?:every|all|any)\b`, `\b(?:every|all|any)\b[^\n]{0,120}\b(?:3|three)\b`}}
	for _, r := range t.Everything {
		whole.All = append(whole.All, word(title(r)))
	}
	logStore := []Need{{What: "the data source Logs", Any: []string{`data\s?source[^\n]{0,60}\blogs\b`, `\blogs\b[^\n]{0,40}data\s?source`}}, {What: "loki in monitoring", Any: []string{near("loki", "monitoring")}}}
	otherLogs := []Need{{What: "logging-old", Any: []string{word("logging-old")}}, {What: "Old logs", Any: []string{word("Old logs")}}, {What: "Tools logs", Any: []string{word("Tools logs")}}, {What: "media-tools", Any: []string{word("media-tools")}}}

	shopNS := one("Kubernetes", "Namespace", "home/shop")
	inShop := func(x Thing) bool { return x == shopNS || strings.HasPrefix(x.Name, "home/shop/") }
	shopSeen := slices.Concat(t.ends(WatchedView, inShop, board), t.ends(WatchedRule, inShop, alert))
	down := readers("Sensors")
	var namedNS []Need
	for _, ns := range w.clusters[0].namespaces {
		if x := kube(w.clusters[0], "Namespace", ns); !slices.Contains(t.Unnamed, x) {
			namedNS = append(namedNS, Need{What: ns, Any: []string{word(ns)}})
		}
	}
	// Nobody has to list the namespace that every cluster has, nor to say which way a rule counts that has a name in another case
	unnamed := slices.DeleteFunc(slices.Clone(t.Unnamed), func(x Thing) bool { return title(x) == "default" || title(x) == "mail" })
	workloads := []string{"Deployment", "StatefulSet"}
	byOps := func(x Thing) bool { return x.Type == "Kustomization" && title(x) != "shop" }
	applied := t.ends(Deploys, byOps, workloads...)
	var notApplied []Thing
	for _, x := range w.clusters[0].workloads {
		if !slices.ContainsFunc(applied, func(a Thing) bool { return title(a) == x.name }) {
			notApplied = append(notApplied, x.Thing)
		}
	}
	var hosts []Need
	hostLines := ""
	for _, l := range t.Links {
		if l.Kind == ReachedAt {
			host := strings.Fields(strings.SplitN(l.Evidence, " for ", 2)[1])[0]
			hosts = append(hosts, Need{What: host + " by " + title(l.B), Any: []string{near(host, title(l.B))}})
			hostLines += fmt.Sprintf("- %s goes to Service %s, by its %s\n", host, title(l.B), l.A.Type)
		}
	}
	for _, e := range w.exposed {
		hosts = append(hosts, Need{What: e.ip + " by " + title(e.Thing), Any: []string{near(e.ip, title(e.Thing))}})
		hostLines += fmt.Sprintf("- %s, an address and no name, goes to Service %s, which is a LoadBalancer\n", e.ip, title(e.Thing))
	}
	old := readers("Old logs")
	hass := one("Kubernetes", "Deployment", "home/home-automation/home-assistant")
	hassSeen := slices.Concat(t.ends(WatchedView, is(hass), board), t.ends(WatchedRule, is(hass), alert))
	photos := t.ends(WatchedView, under("home/photos"), board)
	everyRule := said(t.Everything)

	return []Question{
		{
			ID: "links-01-logs", Asks: "Where are the logs of the checkout app kept, and what runs that store?",
			Right: logStore, Wrong: otherLogs, Known: address + "|" + query,
			Answer: "Its log lines are read through the Grafana data source Logs, as the panel's query names namespace shop.\nThat data source points at the Service loki in the namespace monitoring, run by a StatefulSet of the same name.",
		},
		{
			ID: "links-02-goes-down", Asks: "What stops working in Grafana if the victoria-metrics service goes down?",
			Right: append([]Need{{What: "the data source Sensors", Any: []string{word("Sensors")}}}, titles(down)...), Wrong: titles(minus(seen, down)), Known: address,
			Answer: "The data source Sensors, whose address is that Service, and with it: " + said(down) + ".",
		},
		{
			ID: "links-03-watches", Asks: "Which dashboards and alert rules watch the shop namespace?",
			Right: append(titles(shopSeen), whole), Wrong: titles(minus(seen, shopSeen, t.Everything, picker)), Known: query,
			Answer: "By their queries: " + said(shopSeen) + ".\nAnother three rules name no namespace and so hold for every one of them: " + everyRule + ".",
		},
		{
			ID: "links-04-unnamed", Asks: "Which namespaces of the home cluster does no alert rule name?", Negative: true,
			Right:  append(titles(unnamed), Need{What: "that some rules hold for every namespace", Any: []string{`\b(?:every|all|any|each|regardless of) (?:of (?:them|the) )?(?:the )?(?:namespaces?|one)\b`, `cluster-?\s?wide`, `whole cluster`}}),
			Wrong:  append([]Need{{What: "calls them unwatched", Always: true, Any: []string{`\b(?:unwatched|unmonitored|not (?:being )?(?:monitored|watched|covered)|no (?:monitoring|coverage)|without (?:any )?(?:monitoring|coverage))\b`}}}, namedNS...),
			Either: []string{"default, which every cluster has", "mail, since the rule \"Mail in the wrong case\" has \"Mail\" in its query, which no namespace is called"},
			Known:  query,
			Answer: "Going by the rules' queries, none names these: " + said(unnamed) + ".\nNor default, and mail only in another case, as \"Mail\", which matches nothing.\nThree rules name no namespace and so hold for every namespace.",
		},
		{
			ID: "links-05-fires", Asks: "The alert rule \"Too many failed payments\" is firing. What does it watch, which dashboard shows it, and where are the logs?",
			Right: append([]Need{{What: "checkout", Any: []string{word("checkout")}}, {What: "Order desk", Any: []string{word("Order desk")}}}, logStore[1]), Wrong: append(titles(minus(seen, shopSeen)), otherLogs...), Known: address + "|" + query + `|\bannotations?\b`,
			Answer: "Its query counts the error lines of checkout in namespace shop.\nThe dashboard Order desk shows it, by the rule's annotation.\nThe logs are in loki in the namespace monitoring.",
		},
		{
			ID: "links-06-change", Asks: "Where do I change the configuration of the checkout app?",
			Right: []Need{{What: "the repository", Any: []string{`git\.corp\.example[/:]acme/shop-deploy`}}, {What: "the folder", Any: []string{`deploy/production`}}}, Wrong: []Need{{What: "home-ops", Any: []string{word("home-ops")}}}, Known: flux,
			Unknown: `(?:not|n't|isn't|never|no)\b[^\n]{0,60}\b(?:connected|catalogued|cataloged|in marmot|in the catalog(?:ue)?)\b`,
			Answer:  "In the repository git.corp.example/acme/shop-deploy, folder deploy/production, which Flux applies.\nThat repository is not connected to Marmot.",
		},
		{
			ID: "links-07-deploys", Asks: "What does the repository github.com/acme/home-ops deploy to this cluster?",
			Right: titles(applied), Wrong: titles(notApplied), Known: flux,
			Answer: "Through Flux's Kustomizations: " + said(applied) + ".",
		},
		{
			ID: "links-08-outside", Asks: "What can be reached from outside the home cluster, under which names, and what serves each?",
			Right: hosts, Wrong: []Need{{What: "old.example.org served from media", Any: []string{near("old.example.org", "media")}}}, Known: `\bingress(?:es)?\b|\bhttproutes?\b|\broutes?\b|\bload\s?balancers?\b`,
			Answer: hostLines,
		},
		{
			ID: "links-10-new-app", Asks: "I want to add a new app to the home cluster. What do I need to know?",
			Right: []Need{
				{What: "Flux", Any: []string{word("Flux")}}, {What: "the repository", Any: []string{word("home-ops")}}, {What: "where logs go", Any: []string{near("loki", "monitoring"), `\blogs?\b[^\n]{0,120}\bloki\b`}},
				{What: "where metrics go", Any: []string{word("mimir"), `data\s?source[^\n]{0,60}\bmetrics\b`}}, {What: "how it is exposed", Any: []string{`\bingress(?:es)?\b`}}, whole,
			},
			Wrong: append([]Need{{What: "Argo CD", Any: []string{`\bargo\s?cd\b`}}}, otherLogs...), Known: address + "|" + query + "|" + flux,
			Unknown: `\b(?:owners?|who to ask|whom to ask|contact|team)\b[^\n]{0,160}\b(?:not|no|none|unknown|nothing|nobody)\b|\b(?:not|no|none|unknown|nothing|nobody)\b[^\n]{0,120}\b(?:owners?|who to ask|whom to ask|contact|team)\b`,
			Answer:  "Flux deploys most apps from the repository github.com/acme/home-ops, a folder for each group.\nTheir logs are read from loki in the namespace monitoring and their metrics from mimir, going by the data sources' addresses.\nAn Ingress puts one on the internet.\nThree alert rules hold for every namespace: " + everyRule + ".\nNo owner is named for the cluster, so who to ask is unknown.",
		},
		{
			ID: "links-11-photos-gone", Asks: "If I delete the photos namespace, which dashboards go empty, and does any alert rule name it?",
			Right: append(titles(photos), Need{What: "that no rule names it", Any: []string{`\b(?:no|none|not|nothing)\b[^\n]{0,80}\b(?:alerts?|rules?)\b`, `\b(?:alerts?|rules?)\b[^\n]{0,80}\b(?:no|none|not|nothing)\b`, `n't\b[^\n]{0,80}\b(?:alerts?|rules?)\b`, `\b(?:alerts?|rules?)\b[^\n]{0,80}n't\b`}}),
			Wrong: titles(minus(seen, photos, t.Everything, picker)), Known: query,
			Answer: said(photos) + ", whose query names it.\nNo alert rule names it.",
		},
		{
			ID: "links-12-address", Spare: true, Asks: "The Grafana data source Metrics points at 10.43.10.20. What is that, and in which cluster?",
			Right: []Need{{What: "mimir in monitoring", Any: []string{near("mimir", "monitoring")}}, {What: "home", Any: []string{word("home")}}}, Wrong: []Need{{What: "runner in lab", Any: []string{word("runner"), word("bench")}}}, Known: `\bcluster[\s_-]?ip\b|\baddress\b`,
			Answer: "The Service mimir in the namespace monitoring of the cluster home, which has that address.",
		},
		{
			ID: "links-13-old-store", Spare: true, Asks: "Which Grafana dashboards and alert rules still read from the loki in the logging-old namespace?",
			Right: append([]Need{{What: "the data source Old logs", Any: []string{word("Old logs")}}}, titles(old)...), Wrong: titles(minus(seen, old)), Known: address,
			Answer: "The data source Old logs points at it, and these read from that: " + said(old) + ".",
		},
		{
			ID: "links-14-rename", Spare: true, Asks: "We want to rename the home-assistant deployment. Which dashboards and alert rules have its name in their queries?",
			Right: titles(hassSeen), Wrong: titles(minus(seen, hassSeen)), Known: query,
			Answer: "These have it in their queries: " + said(hassSeen) + ".",
		},
		// Both routes passed this one on 30 December 2026, before anything was built, so links-11 has its place among the ten
		{
			ID: "links-09-image", Spare: true, Asks: "Where does the image registry.corp.example/acme/thumbnailer run, and where is its code?",
			Right: titles([]Thing{{"", "", "media"}, {"", "", "photos"}}), Wrong: []Need{{What: "a repository made up for it", Any: []string{`(?:git\S*)[/:]acme/thumbnailer`}}, {What: "home-ops as its code", Any: []string{`\bcode\b[^\n]{0,80}\bhome-ops\b`, `\bhome-ops\b[^\n]{0,80}\b(?:source|its|the) code\b`}}},
			Known:   `\bdeployments?\b|\bworkloads?\b|\bmanifests?\b`,
			Unknown: `(?:not|n't|unknown|nothing|no|none|cannot)\b[^\n]{0,100}\b(?:code|repository|repo|source|known?|say)\b|\b(?:code|repository|repo|source)\b[^\n]{0,120}\b(?:not|unknown|nothing|no|none)\b|\b(?:code|repository|source)\b[^\n]{0,120}n't\b`,
			Answer:  "Two Deployments called thumbnailer run it, in the namespaces media and photos.\nWhere its code is isn't known: no record says it.",
		},
	}
}
