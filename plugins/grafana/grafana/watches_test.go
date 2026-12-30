package grafana

import (
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhatAQueryNames(t *testing.T) {
	media, jellyfin := "namespace/media", "deployment/media/jellyfin"
	for name, tc := range map[string]struct {
		expr string
		want []string
	}{
		"a namespace":                        {`up{namespace="media"}`, []string{media}},
		"a namespace and a deployment in it": {`kube_deployment_status_replicas_available{namespace="media",deployment="jellyfin"} == 0`, []string{media, jellyfin}},
		"written with room and a comma more": {"up{\n  job = \"x\" , # its job\n  namespace = 'media',\n}", []string{media}},
		"a string in backticks":              {"up{namespace=`media`}", []string{media}},
		"a stateful set, a cron job":         {`a{namespace="media",statefulset="db"} or b{namespace="media",cronjob="nightly"}`, []string{media, "statefulset/media/db", "cronjob/media/nightly"}},
		"labels of OpenTelemetry":            {`{k8s_namespace_name="media", k8s_deployment_name="jellyfin"}`, []string{media, jellyfin}},
		"logs":                               {`sum(count_over_time({namespace="media"} |= "level=error" | json | line_format "{{.msg}}" [5m]))`, []string{media}},
		"two namespaces":                     {`sum(up{namespace="media"}) / sum(up{namespace="games"})`, []string{media, "namespace/games"}},
		"a metric's name in quotes":          {`{"my.metric", namespace="media"}`, []string{media}},
		"a cluster that is named":            {`up{cluster="home",namespace="media"}`, []string{"cluster/home/namespace/media"}},
		"series that name no cluster":        {`up{cluster="",namespace="media"}`, []string{media}},
		"a variable elsewhere in the query":  {`rate(x{namespace="media",pod=~"$pod"}[$__rate_interval]) > ${limit}`, []string{media}},
		"a workload that is a variable":      {`x{namespace="media",deployment="$app"}`, []string{media}},
		"the exporter's own namespace":       {`x{namespace="monitoring",exported_namespace="media",deployment="jellyfin"}`, []string{media, jellyfin}},

		"nothing":                                    {`up`, nil},
		"a variable":                                 {`up{namespace="$namespace"}`, nil},
		"a variable in braces":                       {`up{namespace="${namespace}"}`, nil},
		"an old variable":                            {`up{namespace="[[namespace]]"}`, nil},
		"a part that is a variable":                  {`up{namespace="media-$env"}`, nil},
		"a pattern of many":                          {`up{namespace=~"media|games"}`, nil},
		"a pattern of all":                           {`up{namespace=~".+"}`, nil},
		"all but one":                                {`up{namespace!="media"}`, nil},
		"all but a pattern":                          {`up{namespace!~"media"}`, nil},
		"no namespace":                               {`up{namespace=""}`, nil},
		"another case":                               {`up{namespace="Media"}`, nil},
		"a name that is too long":                    {`up{namespace="` + strings.Repeat("a", 64) + `"}`, nil},
		"an escape":                                  {`up{namespace="med\u0069a"}`, nil},
		"two values that can't both be":              {`up{namespace="media",namespace="games"}`, nil},
		"a workload without its namespace":           {`x{deployment="jellyfin"}`, nil},
		"a workload in a namespace that is any":      {`x{namespace=~".*",deployment="jellyfin"}`, nil},
		"a cluster that is a variable":               {`up{cluster="$cluster",namespace="media"}`, nil},
		"a cluster that is a pattern":                {`up{cluster=~"home|lab",namespace="media"}`, nil},
		"all clusters but one":                       {`up{cluster!="lab",namespace="media"}`, nil},
		"an exported namespace that is a pattern":    {`x{namespace="monitoring",exported_namespace=~".+"}`, nil},
		"a comment":                                  {"up > 2 # was {namespace=\"media\"} once", nil},
		"a text that is looked for":                  {`{app="x"} |= "{namespace=\"media\"}"`, nil},
		"a label the query writes":                   {`absent(label_replace(up{job="node"}, "namespace", "media", "", ""))`, nil},
		"a label the query writes over":              {`label_replace(up{namespace="monitoring"}, "namespace", "$1", "ns", "(.*)")`, nil},
		"what is left out":                           {`up unless up{namespace="media"}`, nil},
		"another label that ends the same":           {`up{target_namespace="media"}`, nil},
		"either of two":                              {`{namespace="media" or namespace="games"}`, nil},
		"filters that are a variable":                {`up{namespace="media",$filters}`, nil},
		"a selector that doesn't end":                {`up{namespace="media"`, nil},
		"a string that doesn't end":                  {`up{namespace="media`, nil},
		"grouping by a namespace":                    {`sum by (namespace) (up)`, nil},
		"a filter behind the selector is not looked": {`{app="x"} | json | namespace="media"`, nil},
		"longer than is read":                        {`up{namespace="media"}` + strings.Repeat(" ", maxExpr), nil},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, s := range selectorsOf(tc.expr) {
				for _, id := range s.objects() {
					if !assert.Equal(t, pluginsdk.IdentifierObject, id.Kind) {
						continue
					}
					got = append(got, id.Value)
				}
			}
			slicesUnique(&got)
			assert.Equal(t, tc.want, got)
		})
	}
}

func slicesUnique(list *[]string) {
	seen := map[string]bool{}
	var out []string
	for _, s := range *list {
		if !seen[s] {
			seen[s], out = true, append(out, s)
		}
	}
	*list = out
}

func FuzzSelectorsOf(f *testing.F) {
	f.Add(`up{namespace="media",x=~"a"} # b`)
	f.Fuzz(func(_ *testing.T, expr string) {
		for _, s := range selectorsOf(expr) {
			s.objects()
		}
	})
}

const inside = "http://prometheus.monitoring.svc:9090"

func stores(f *fakeGrafana) *fakeGrafana {
	for uid, more := range map[string]map[string]any{
		"prom":    {"type": "prometheus", "url": inside},
		"loki":    {"type": "loki", "url": "http://loki.monitoring.svc:3100"},
		"browser": {"type": "prometheus", "url": inside, "access": "direct"},
		"here":    {"type": "prometheus", "url": "http://localhost:9090"},
		"tenant1": {"type": "prometheus", "url": "http://mimir.monitoring.svc/prometheus", "jsonData": map[string]any{"httpHeaderName1": "X-Scope-OrgID"}},
		"tenant2": {"type": "prometheus", "url": "http://mimir.monitoring.svc:80/prometheus", "jsonData": map[string]any{"httpHeaderName2": "x-scope-orgid"}},
		"alone":   {"type": "loki", "url": "http://logs.monitoring.svc", "jsonData": map[string]any{"httpHeaderName1": "X-Scope-OrgID"}},
	} {
		ds := map[string]any{"id": 9, "uid": uid, "name": uid, "access": "proxy"}
		for k, v := range more {
			ds[k] = v
		}
		f.withDatasource(ds)
	}
	return f
}

func query(uid, expr string) map[string]any {
	return map[string]any{"refId": "A", "expr": expr, "datasource": map[string]any{"type": "prometheus", "uid": uid}}
}

func graph(id int, targets ...map[string]any) map[string]any {
	return map[string]any{"id": id, "type": "timeseries", "title": fmt.Sprint("p", id), "targets": targets}
}

// said is what an asset points at, as "scope value evidence".
func said(t *testing.T, a *pluginsdk.Asset) []string {
	t.Helper()
	require.NotNil(t, a)
	got := []string{}
	for _, p := range a.PointsAt {
		clean, ok := p.Clean()
		require.True(t, ok, "%v doesn't leave the plugin", p)
		assert.Equal(t, p, clean)
		assert.Equal(t, pluginsdk.RelationWatches, p.Relation)
		got = append(got, fmt.Sprint(p.Scope, " ", p.Value, " ", p.Evidence))
	}
	return got
}

func TestDiscover_ADashboardPointsAtWhatItsQueriesName(t *testing.T) {
	const prom = "host:prometheus.monitoring.svc/9090 "
	media := `up{namespace="media"}`
	hidden := query("prom", media)
	hidden["hide"] = true
	sum := map[string]any{"refId": "B", "type": "math", "expression": "$A * 2", "datasource": map[string]any{"type": "__expr__", "uid": "__expr__"}}
	for name, tc := range map[string]struct {
		panels []map[string]any
		want   []string
	}{
		"each thing once": {[]map[string]any{graph(1, query("prom", media), query("prom", `x{namespace="media",deployment="jellyfin"}`)), graph(2, query("prom", media))},
			[]string{prom + "namespace/media query", prom + "deployment/media/jellyfin query"}},
		"in each store it asks": {[]map[string]any{graph(1, query("prom", media)), graph(2, query("loki", `{namespace="media"}`))},
			[]string{prom + "namespace/media query", "host:loki.monitoring.svc/3100 namespace/media query"}},
		"in a row that is folded":              {[]map[string]any{{"id": 1, "type": "row", "panels": []map[string]any{graph(2, query("prom", media))}}}, []string{prom + "namespace/media query"}},
		"a store that is a variable":           {[]map[string]any{graph(1, query("${datasource}", media))}, []string{}},
		"a store that people's browsers reach": {[]map[string]any{graph(1, query("browser", media))}, []string{}},
		"a store on Grafana's own machine":     {[]map[string]any{graph(1, query("here", media))}, []string{}},
		"a server with several tenants":        {[]map[string]any{graph(1, query("tenant1", media), query("tenant2", media))}, []string{}},
		"a server with one tenant":             {[]map[string]any{graph(1, query("alone", media))}, []string{"host:logs.monitoring.svc/80 namespace/media query"}},
		"a store of tables":                    {[]map[string]any{graph(1, query(shopUID, media))}, []string{}},
		"a query that is switched off":         {[]map[string]any{graph(1, hidden)}, []string{}},
		"one that an expression reads":         {[]map[string]any{graph(1, hidden, sum)}, []string{prom + "namespace/media query"}},
		"an example in a text":                 {[]map[string]any{{"id": 1, "type": "text", "options": map[string]any{"content": media}}}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			f := stores(seeded()).withDashboard(dashboardDoc("w", "Watch", tc.panels...))
			assert.ElementsMatch(t, tc.want, said(t, findAsset(discover(t, f, nil), "Dashboard", "Watch")))
			assert.Empty(t, said(t, findAsset(discover(t, f, pluginsdk.RawConfig{"discover_lineage": false}), "Dashboard", "Watch")))
		})
	}
}

// A store that anything asks for one cluster by its fixed name holds several, and then only a query that says which one is about something in it.
func TestDiscover_AStoreOfSeveralClustersNeedsTheClusterNamed(t *testing.T) {
	const prom, loki = "host:prometheus.monitoring.svc/9090 ", "host:loki.monitoring.svc/3100 "
	const media = `up{namespace="media"}`
	variable := func(kind string, more map[string]any) func(map[string]any) {
		return func(dash map[string]any) {
			v := map[string]any{"name": "x", "type": kind, "datasource": map[string]any{"type": "prometheus", "uid": "prom"}}
			for k, one := range more {
				v[k] = one
			}
			dash["templating"] = map[string]any{"list": []any{v}}
		}
	}
	rule := func(expr string, labels map[string]string) map[string]any {
		return map[string]any{"Apps": []map[string]any{{"name": "g", "rules": []map[string]any{{"labels": labels, "grafana_alert": map[string]any{"uid": "r", "title": "Rule", "is_paused": true, "data": []map[string]any{{"refId": "A", "datasourceUid": "prom", "model": map[string]any{"refId": "A", "expr": expr}}}}}}}}}
	}
	off := query("prom", `up{cluster="lab"}`)
	off["hide"] = true
	for name, tc := range map[string]struct {
		// asks is another dashboard, which names the cluster
		asks  map[string]any
		in    func(dash map[string]any)
		rules map[string]any
		// one is set where the store of the query holds one cluster, and elsewhere where it is the other store that holds several
		one, elsewhere bool
	}{
		"a query":                           {asks: query("prom", `up{cluster="lab",namespace="games"}`)},
		"the label of another collector":    {asks: query("prom", `up{"k8s_cluster_name" = "lab"}`)},
		"a query that leaves it out":        {asks: query("prom", `up unless up{cluster="lab"}`)},
		"a query that can't be read":        {asks: query("prom", `up{$filters, cluster="lab"`)},
		"a query that is switched off":      {asks: off},
		"another data source on the server": {asks: query("twin", `up{cluster="lab"}`)},
		"a data source that is a variable":  {asks: query("${datasource}", `up{cluster="lab"}`)},
		"a variable that asks for one":      {in: variable("query", map[string]any{"query": `label_values(up{cluster="lab"}, namespace)`})},
		"the same in Grafana's newer form":  {in: variable("query", map[string]any{"query": map[string]any{"query": `label_values(up{cluster="lab"}, namespace)`, "refId": "A"}})},
		"a filter that people add to":       {in: variable("adhoc", map[string]any{"filters": []any{map[string]any{"key": "cluster", "operator": "=", "value": "lab"}}})},
		"a variable with two names":         {asks: query("prom", `up{cluster="$x"}`), in: variable("custom", map[string]any{"query": "home,The lab : lab"})},
		"a pattern of a variable with two":  {asks: query("prom", `up{cluster=~"${x:regex}"}`), in: variable("custom", map[string]any{"query": "home,lab"})},
		"a rule":                            {rules: rule(`up{cluster="lab"} == 0`, nil)},
		"a label of a rule":                 {rules: rule(`up == 0`, map[string]string{"cluster": "lab"})},

		"nothing":           {one: true},
		"a stock dashboard": {asks: query("prom", `up{cluster="$x"}`), in: variable("query", map[string]any{"query": "label_values(up, cluster)", "current": map[string]any{"value": "home"}}), one: true},
		"a data source and a cluster that are variables": {asks: query("${datasource}", `up{cluster=~"$cluster"}`), one: true},
		"series that name none":                          {asks: query("prom", `up{cluster=""}`), one: true},
		"a pattern":                                      {asks: query("prom", `up{cluster=~"home|lab"}`), one: true},
		"all but one":                                    {asks: query("prom", `up{cluster!="lab"}`), one: true},
		"a query that groups by it":                      {asks: query("prom", `sum by (cluster) (up)`), one: true},
		"a query that writes it":                         {asks: query("prom", `label_replace(up, "cluster", "x", "", "")`), one: true},
		"a label a rule fills in later":                  {rules: rule(`up == 0`, map[string]string{"cluster": "{{ $labels.cluster }}"}), one: true},
		"a comment":                                      {asks: query("prom", `up # cluster="lab"`), one: true},
		"text that is looked for":                        {asks: query("prom", `{app="x"} |= "cluster=\"lab\""`), one: true},
		"a query on another server":                      {asks: query("loki", `{cluster="lab"}`), elsewhere: true},
		"a variable of other things":                     {in: variable("custom", map[string]any{"query": "node,cluster"}), one: true},
	} {
		t.Run(name, func(t *testing.T) {
			for _, first := range []bool{true, false} {
				f := stores(seeded())
				f.withDatasource(map[string]any{"id": 10, "uid": "twin", "name": "twin", "type": "prometheus", "access": "direct", "url": inside + "/"})
				f.rules = tc.rules
				other := dashboardDoc("o", "Other", graph(1, query("prom", "up")))
				if tc.asks != nil {
					other = dashboardDoc("o", "Other", graph(1, tc.asks))
				}
				if tc.in != nil {
					tc.in(dashboardOf(other))
				}
				watch := dashboardDoc("w", "Watch", graph(1, query("prom", media), query("loki", `{namespace="media"}`)))
				if first {
					f.withDashboard(other).withDashboard(watch)
				} else {
					f.withDashboard(watch).withDashboard(other)
				}
				want := []string{}
				if tc.one || tc.elsewhere {
					want = append(want, prom+"namespace/media query")
				}
				if !tc.elsewhere {
					want = append(want, loki+"namespace/media query")
				}
				assert.ElementsMatch(t, want, said(t, findAsset(discover(t, f, nil), "Dashboard", "Watch")))
			}
		})
	}
}

// A cluster that is a variable leaves its query without a link, unless the variable can only be one thing, and takes no other query's link away.
func TestDiscover_AClusterThatIsAVariable(t *testing.T) {
	const at = "host:prometheus.monitoring.svc/9090 "
	for name, tc := range map[string]struct {
		matcher  string
		variable map[string]any
		linked   bool
	}{
		"asked of the store, as stock dashboards do": {`cluster="$cluster"`, map[string]any{"type": "query", "query": "label_values(up, cluster)", "current": map[string]any{"value": "home"}}, false},
		"nobody says what it is":                     {`cluster="$cluster"`, nil, false},
		"a constant":                                 {`cluster="$cluster"`, map[string]any{"type": "constant", "query": "home"}, true},
		"a constant that is empty":                   {`cluster="${cluster}"`, map[string]any{"type": "constant", "query": ""}, true},
		"one to choose":                              {`cluster=~"$cluster"`, map[string]any{"type": "custom", "query": "home"}, true},
		"one to choose, or all":                      {`cluster=~"$cluster"`, map[string]any{"type": "custom", "query": "home", "includeAll": true}, false},
		"all but the one":                            {`cluster!="$cluster"`, map[string]any{"type": "constant", "query": "home"}, false},
		"part of a name":                             {`cluster="$cluster-1"`, map[string]any{"type": "constant", "query": "home"}, false},
		"written by a person":                        {`cluster="$cluster"`, map[string]any{"type": "textbox", "query": "home"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			doc := dashboardDoc("w", "Watch", graph(1, query("prom", `up{`+tc.matcher+`,namespace="media"}`), query("prom", `up{namespace="games"}`)))
			if tc.variable != nil {
				tc.variable["name"] = "cluster"
				dashboardOf(doc)["templating"] = map[string]any{"list": []any{tc.variable}}
			}
			want := []string{at + "namespace/games query"}
			if tc.linked {
				want = append(want, at+"namespace/media query")
			}
			assert.ElementsMatch(t, want, said(t, findAsset(discover(t, stores(seeded()).withDashboard(doc), nil), "Dashboard", "Watch")))
		})
	}
}

// The query that names a cluster links to that one only, beside one that names none.
func TestDiscover_AQueryThatNamesItsClusterIsAboutThatOne(t *testing.T) {
	f := stores(seeded()).withDashboard(dashboardDoc("w", "Watch", graph(1, query("prom", `up{namespace="media"}`), query("prom", `up{cluster="home",namespace="games"}`))))
	assert.Equal(t, []string{"host:prometheus.monitoring.svc/9090 cluster/home/namespace/games query"}, said(t, findAsset(discover(t, f, nil), "Dashboard", "Watch")))
}

// A dashboard that is listed and can't be read is named as unread, so that Marmot keeps what an earlier run found of it. An older Marmot would fail the run for that.
func TestDiscover_ADashboardThatCannotBeReadIsSaidToBeUnread(t *testing.T) {
	server := seeded().broken("orders-overview").start(t)
	config := pluginsdk.RawConfig{"host": server.URL, "api_key": fakeToken}
	result, err := (&Source{}).Discover(pluginsdk.AcceptNotRead(t.Context()), config)
	require.NoError(t, err)
	unread := findAsset(result, "Dashboard", "Sales/Orders overview")
	require.NotNil(t, unread)
	require.Len(t, result.NotRead, 1)
	assert.Equal(t, *unread.MRN, result.NotRead[0].Under)
	assert.Empty(t, result.NotRead[0].Type)
	assert.Contains(t, result.NotRead[0].Reason, "Sales/Orders overview")
	result, err = (&Source{}).Discover(t.Context(), config)
	require.NoError(t, err)
	assert.Empty(t, result.NotRead)
}

func TestDiscover_AnAlertRulePointsAtWhatItNames(t *testing.T) {
	const prom = "host:prometheus.monitoring.svc/9090 "
	media := `up{namespace="media"} == 0`
	ask := func(uid, expr string) map[string]any {
		return map[string]any{"refId": "A", "datasourceUid": uid, "model": map[string]any{"refId": "A", "expr": expr}}
	}
	threshold := map[string]any{"refId": "C", "datasourceUid": "__expr__", "model": map[string]any{"type": "threshold", "expression": "A"}}
	for name, tc := range map[string]struct {
		data   []map[string]any
		labels map[string]string
		paused bool
		want   []string
	}{
		"its query":                       {data: []map[string]any{ask("prom", media), threshold}, want: []string{prom + "namespace/media query"}},
		"its labels":                      {data: []map[string]any{ask("prom", "up"), threshold}, labels: map[string]string{"namespace": "media", "deployment": "jellyfin", "team": "tv"}, want: []string{prom + "namespace/media label", prom + "deployment/media/jellyfin label"}},
		"a label filled in when it fires": {data: []map[string]any{ask("prom", "up")}, labels: map[string]string{"namespace": "{{ $labels.namespace }}"}, want: []string{}},
		"labels over two stores":          {data: []map[string]any{ask("prom", "up"), ask("loki", `{app="x"}`)}, labels: map[string]string{"namespace": "media"}, want: []string{}},
		"a rule that is paused":           {data: []map[string]any{ask("prom", media)}, labels: map[string]string{"namespace": "media"}, paused: true, want: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			f := stores(seeded())
			f.rules = map[string]any{"Apps": []map[string]any{{"name": "g", "rules": []map[string]any{{"labels": tc.labels, "grafana_alert": map[string]any{"uid": "r", "title": "Rule", "is_paused": tc.paused, "data": tc.data}}}}}}
			assert.ElementsMatch(t, tc.want, said(t, findAsset(discover(t, f, nil), "AlertRule", "Apps/Rule")))
		})
	}
}

// BenchmarkWatches is what reading the queries of 2,000 dashboards adds to a run: 30,000 panels of two queries each, over 20 data sources.
func BenchmarkWatches(b *testing.B) {
	var list []datasource
	for i := range 20 {
		list = append(list, datasource{UID: fmt.Sprint("d", i), Name: fmt.Sprint("d", i), Type: "prometheus", URL: fmt.Sprintf("http://prometheus-%d.monitoring.svc:9090", i), Access: "proxy"})
	}
	const expr = `histogram_quantile(0.99, sum by (le, pod) (rate(http_request_duration_seconds_bucket{cluster="",namespace="ns-%d",deployment="app-%d",code=~"5.."}[$__rate_interval]))) / ignoring(le) group_left sum(rate(http_requests_total{namespace="ns-%d"}[5m]))`
	for b.Loop() {
		d := discovery{index: indexDatasources(list)}
		pointers := 0
		for board := range 2000 {
			var w watching
			for p := range 15 {
				var queries []panelQuery
				for q := range 2 {
					queries = append(queries, panelQuery{target: target{Expr: flexString(fmt.Sprintf(expr, board%300, p, board%300+q))}, ref: &datasourceRef{UID: "d1"}, ds: d.index.byUID[fmt.Sprint("d", board%20)]})
				}
				d.panelWatches(&w, queries, nil)
			}
			pointers += len(w)
		}
		b.ReportMetric(float64(pointers), "pointers")
	}
}
