package grafana

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// maxExpr is the longest query that is read for what it names.
const maxExpr = 64 << 10

// The labels that name what a query is about, from the exporters and collectors in common use. A list of namespaces is by precedence: Prometheus renames a metric's own namespace to exported_namespace where the scrape sets one, which is then the exporter's.
var (
	namespaceLabels = [][]string{{"exported_namespace"}, {"namespace", "k8s_namespace_name", "kubernetes_namespace"}}
	clusterLabels   = []string{"cluster", "cluster_name", "exported_cluster", "k8s_cluster", "k8s_cluster_name", "kubernetes_cluster"}
	workloadLabels  = map[string]string{
		"deployment": "deployment", "k8s_deployment_name": "deployment",
		"statefulset": "statefulset", "k8s_statefulset_name": "statefulset",
		"cronjob": "cronjob", "k8s_cronjob_name": "cronjob",
	}

	namespaceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	workloadName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$`)
	clusterName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,199}$`)
)

// isNaming reports whether a label is one of those above.
func isNaming(label string) bool {
	return workloadLabels[label] != "" || slices.Contains(clusterLabels, label) || slices.ContainsFunc(namespaceLabels, func(l []string) bool { return slices.Contains(l, label) })
}

// selector is what one selector of a query says of each label it names: the one value it has to have, or false for anything else, such as a pattern, a variable or two values.
type selector map[string]exact

type exact struct {
	value string
	is    bool
}

func (s selector) set(label, value string, is bool) {
	if was, twice := s[label]; twice {
		is = is && was == exact{value, true}
	}
	s[label] = exact{value, is}
}

// of returns the one value that some labels have, whether any of them is there at all, and whether it is exact and the same in each.
func (s selector) of(labels []string) (value string, there, is bool) {
	is = true
	for _, l := range labels {
		e, ok := s[l]
		if !ok {
			continue
		}
		is = is && e.is && (!there || e.value == value)
		value, there = e.value, true
	}
	return value, there, is
}

// objects are the things of a cluster that a selector names exactly: the namespace and the workload in it.
func (s selector) objects() []pluginsdk.Identifier {
	var within []string
	// Asking for an empty label asks for series that say no cluster.
	switch cluster, there, is := s.of(clusterLabels); {
	case there && (!is || cluster != "" && !clusterName.MatchString(cluster)):
		return nil
	case cluster != "":
		within = []string{"cluster", cluster}
	}
	namespace := ""
	for _, labels := range namespaceLabels {
		value, there, is := s.of(labels)
		if !there {
			continue
		}
		if !is || !namespaceName.MatchString(value) {
			return nil
		}
		namespace = value
		break
	}
	if namespace == "" {
		return nil
	}
	var named []pluginsdk.Identifier
	add := func(levels ...string) {
		if id, ok := pluginsdk.ObjectIdentifier(slices.Concat(within, levels)...); ok {
			named = append(named, id)
		}
	}
	add("namespace", namespace)
	kind, workload, several := "", "", false
	for label, k := range workloadLabels {
		e, there := s[label]
		if !there {
			continue
		}
		several = several || !e.is || kind != "" && (kind != k || workload != e.value)
		kind, workload = k, e.value
	}
	if kind != "" && !several && workloadName.MatchString(workload) {
		add(kind, namespace, workload)
	}
	return named
}

// selectorsOf reads the selectors of a PromQL or LogQL query. It returns none for a query it can't read to the end, one that leaves something out with unless, and one that writes a label it would go by, since what such a query names need not be what it is about.
func selectorsOf(expr string) []selector {
	if len(expr) > maxExpr {
		return nil
	}
	var found []selector
	for i := 0; i < len(expr); {
		switch c := expr[i]; {
		case c == '#':
			i = lineEnd(expr, i)
		case c == '"' || c == '\'' || c == '`':
			text, _, end, ok := quoted(expr, i)
			if !ok || isNaming(text) {
				return nil
			}
			i = end
		case c == '$' && strings.HasPrefix(expr[i:], "${"):
			end := strings.IndexByte(expr[i:], '}')
			if end < 0 {
				return nil
			}
			i += end + 1
		case c == '{':
			s, end, ok := selectorAt(expr, i+1)
			if !ok {
				return nil
			}
			found, i = append(found, s), end
		case isWord(c):
			end := wordEnd(expr, i)
			if strings.EqualFold(expr[i:end], "unless") {
				return nil
			}
			i = end
		default:
			i++
		}
	}
	return found
}

// selectorAt reads the matchers up to the closing brace and returns where the query goes on.
func selectorAt(expr string, i int) (s selector, end int, ok bool) {
	s = selector{}
	for {
		if i = blankEnd(expr, i); i >= len(expr) {
			return nil, 0, false
		}
		if expr[i] == '}' {
			return s, i + 1, true
		}
		label := ""
		if expr[i] == '"' || expr[i] == '\'' || expr[i] == '`' {
			if label, _, i, ok = quoted(expr, i); !ok {
				return nil, 0, false
			}
		} else {
			start := i
			i = wordEnd(expr, i)
			if label = expr[start:i]; label == "" {
				return nil, 0, false
			}
		}
		i = blankEnd(expr, i)
		op := ""
		for _, o := range []string{"=~", "!~", "!=", "="} {
			if strings.HasPrefix(expr[i:], o) {
				op = o
				break
			}
		}
		if op != "" {
			value, plain, next, ok := quoted(expr, blankEnd(expr, i+len(op)))
			if !ok {
				return nil, 0, false
			}
			s.set(label, value, op == "=" && plain)
			i = blankEnd(expr, next)
		}
		// Without an operator it was the name of a metric in quotes.
		if i < len(expr) && expr[i] == ',' {
			i++
		} else if i >= len(expr) || expr[i] != '}' {
			return nil, 0, false
		}
	}
}

// quoted reads a string and returns where it ends. plain is false where an escape makes its value another than its text.
func quoted(expr string, i int) (text string, plain bool, end int, ok bool) {
	if i >= len(expr) || expr[i] != '"' && expr[i] != '\'' && expr[i] != '`' {
		return "", false, 0, false
	}
	quote, start := expr[i], i+1
	plain = true
	for i = start; i < len(expr); i++ {
		switch {
		case expr[i] == quote:
			return expr[start:i], plain, i + 1, true
		case expr[i] == '\\' && quote != '`':
			plain = false
			i++
		}
	}
	return "", false, 0, false
}

func isWord(c byte) bool {
	return c == '_' || c == ':' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func wordEnd(expr string, i int) int {
	for i < len(expr) && isWord(expr[i]) {
		i++
	}
	return i
}

func lineEnd(expr string, i int) int {
	if end := strings.IndexByte(expr[i:], '\n'); end >= 0 {
		return i + end + 1
	}
	return len(expr)
}

// blankEnd skips white space and comments.
func blankEnd(expr string, i int) int {
	for i < len(expr) {
		switch expr[i] {
		case ' ', '\t', '\r', '\n':
			i++
		case '#':
			i = lineEnd(expr, i)
		default:
			return i
		}
	}
	return i
}

// place is the scope of what a query on a data source names: wherever the address of the data source is answered. It is empty where that doesn't tell which cluster the data is from.
func (ix *datasourceIndex) place(ds *datasource) string {
	if ds == nil {
		return ""
	}
	at, known := ix.places[ds.UID]
	if !known {
		at = ix.findPlace(ds)
		ix.places[ds.UID] = at
	}
	return at
}

func (ix *datasourceIndex) findPlace(ds *datasource) string {
	if ds.Access == "direct" || exprLanguage(ds.Type) == "" {
		return ""
	}
	server, ok := pluginsdk.HostIdentifier(ds.URL)
	if !ok {
		return ""
	}
	// One server can keep the data of several clusters apart by tenant, and which tenant is which cluster's nobody says.
	for _, other := range ix.byUID {
		if other.UID == ds.UID || exprLanguage(other.Type) == "" || !ds.hasTenant() && !other.hasTenant() {
			continue
		}
		if at, ok := pluginsdk.HostIdentifier(other.URL); ok && at.Value == server.Value {
			return ""
		}
	}
	return scopeBeside(server)
}

func (d *datasource) hasTenant() bool {
	j := d.JSONData
	return slices.ContainsFunc([]string{j.Header1, j.Header2, j.Header3, j.Header4}, func(h string) bool { return strings.EqualFold(h, "X-Scope-OrgID") })
}

// watching collects what the queries and labels of one dashboard or rule name.
type watching []watched

type watched struct {
	pluginsdk.Pointer
	// anyCluster is set where the query doesn't say which cluster it means.
	anyCluster bool
}

func (w *watching) add(s selector, place string, evidence pluginsdk.Evidence) {
	cluster, _, _ := s.of(clusterLabels)
	for _, id := range s.objects() {
		if p := id.In(place).As(pluginsdk.RelationWatches, evidence); !slices.ContainsFunc(*w, func(o watched) bool { return o.Identifier == p.Identifier }) {
			*w = append(*w, watched{p, cluster == ""})
		}
	}
}

func (d *discovery) addQueries(w *watching, queries []panelQuery) {
	for _, q := range queries {
		expr := string(q.target.Expr)
		if namesCluster(expr) {
			d.index.holdsSeveral(q.ref, q.ds)
		}
		place := d.index.place(q.ds)
		if place == "" {
			continue
		}
		for _, s := range selectorsOf(expr) {
			w.add(s, place, pluginsdk.EvidenceQuery)
		}
	}
}

// panelWatches adds what a panel's queries name. One that is switched off isn't run, unless an expression of the panel reads it, and still says what its data source holds.
func (d *discovery) panelWatches(w *watching, queries []panelQuery) {
	computed := slices.ContainsFunc(queries, func(q panelQuery) bool { return q.ref != nil && isExpression(q.ref.UID) && q.ref.UID != "" })
	for _, q := range queries {
		into := w
		if q.target.Hide == true && !computed {
			into = &watching{}
		}
		d.addQueries(into, []panelQuery{q})
	}
}

// ruleWatches is what the queries and the labels of a rule name. Its labels only count where all its queries ask one data source. A rule that is paused watches nothing.
func (d *discovery) ruleWatches(rule rulerRule, queries []panelQuery) watching {
	var w watching
	d.addQueries(&w, queries)
	labels := selector{}
	for name, value := range rule.Labels {
		labels.set(name, value, true)
	}
	if _, named, _ := labels.of(clusterLabels); named {
		for _, q := range queries {
			d.index.holdsSeveral(q.ref, q.ds)
		}
	}
	if rule.GrafanaAlert.IsPaused || len(queries) == 0 {
		return nil
	}
	if place := d.index.place(queries[0].ds); place != "" && !slices.ContainsFunc(queries, func(q panelQuery) bool { return q.ds != queries[0].ds }) {
		w.add(labels, place, pluginsdk.EvidenceLabel)
	}
	return w
}

// pointAt gives the dashboards and rules what they watch, once all of them were read: on a data source that holds several clusters, a query that names none could mean any of them.
func (d *discovery) pointAt() {
	for at, w := range d.watches {
		for _, p := range w {
			if !p.anyCluster || !d.index.several[p.Scope] {
				d.assets[at].PointsAt = append(d.assets[at].PointsAt, p.Pointer)
			}
		}
	}
}

// holdsSeveral notes that something names a cluster on a data source, which nobody does where there is only one. A reference that is a variable can be any data source of its type.
func (ix *datasourceIndex) holdsSeveral(ref *datasourceRef, ds *datasource) {
	note := func(ds *datasource) {
		if server, ok := pluginsdk.HostIdentifier(ds.URL); ok {
			ix.several[scopeBeside(server)] = true
		}
	}
	if ds != nil {
		note(ds)
		return
	}
	if ref == nil || !strings.Contains(ref.UID, "$") && !strings.Contains(ref.UID, "[[") {
		return
	}
	for _, one := range ix.byUID {
		if ref.Type == "" || exprLanguage(ref.Type) == exprLanguage(one.Type) {
			note(one)
		}
	}
}

func scopeBeside(server pluginsdk.Identifier) string {
	return "host:" + strings.ReplaceAll(server.Value, ":", "/")
}

// namesCluster reports whether a query, or part of one, has a cluster label anywhere, whatever it asks of it.
func namesCluster(text string) bool {
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == '#':
			i = lineEnd(text, i)
		case c == '"' || c == '\'' || c == '`':
			inside, _, end, ok := quoted(text, i)
			if ok && slices.Contains(clusterLabels, inside) {
				return true
			}
			if !ok {
				end = i + 1
			}
			i = end
		case isWord(c):
			end := wordEnd(text, i)
			if slices.Contains(clusterLabels, text[i:end]) {
				return true
			}
			i = end
		default:
			i++
		}
	}
	return false
}

// readVariables notes the data sources that a variable or an annotation of a dashboard asks about clusters.
func (d *discovery) readVariables(dash dashboard) {
	for _, raw := range []json.RawMessage{dash.Templating, dash.Annotations} {
		var in struct {
			List []map[string]json.RawMessage `json:"list"`
		}
		if json.Unmarshal(raw, &in) != nil {
			continue
		}
		for _, v := range in.List {
			var kind string
			_ = json.Unmarshal(v["type"], &kind)
			// The other kinds ask no data source
			if slices.Contains([]string{"custom", "constant", "datasource", "interval", "textbox", "switch"}, kind) {
				continue
			}
			for _, part := range []string{"query", "definition", "filters", "baseFilters", "expr", "target"} {
				var asked any
				if json.Unmarshal(v[part], &asked) != nil || !anyText(asked, namesCluster) {
					continue
				}
				var ref *datasourceRef
				_ = json.Unmarshal(v["datasource"], &ref)
				d.index.holdsSeveral(ref, d.index.resolve(ref))
			}
		}
	}
}

// anyText reports whether some text within a JSON value is one that is looked for.
func anyText(value any, is func(string) bool) bool {
	switch v := value.(type) {
	case string:
		return is(v)
	case []any:
		return slices.ContainsFunc(v, func(one any) bool { return anyText(one, is) })
	case map[string]any:
		for _, one := range v {
			if anyText(one, is) {
				return true
			}
		}
	}
	return false
}
