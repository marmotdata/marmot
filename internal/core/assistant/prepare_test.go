package assistant

import (
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

// addsSources is a principal who may add sources and nothing else.
type addsSources struct{ auth.Principal }

func (addsSources) HasPermission(resource, action string) bool {
	return resource == "ingestion" && action == "manage"
}

func coreSources(t *testing.T) Sources {
	t.Helper()
	m, err := install.CoreManifest()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for id, pin := range m.Plugins {
		names[id] = id
		if pin.Summary != nil {
			names[id] = pin.Summary.Name
		}
	}
	// As tools/plugin-pin finds them in the plugins
	apart := recognise.Settings{Host: "host", Port: "port"}
	return Sources{Names: names, Declarations: m.Declarations(), Connects: map[string]install.Connects{
		"postgresql":    {Settings: apart, User: "user", Database: "query_database", Encrypts: &install.Encryption{Setting: "ssl_mode", Values: []string{"disable", "require", "verify-ca", "verify-full"}, Opens: "disable"}},
		"mysql":         {Settings: apart, User: "user", Database: "database", Encrypts: &install.Encryption{Setting: "tls", Values: []string{"false", "true", "skip-verify", "preferred"}, Opens: "false"}},
		"mongodb":       {Settings: apart, User: "user", Encrypts: &install.Encryption{Setting: "tls", Opens: "true"}},
		"mssql":         {Settings: apart, User: "user", Database: "database", Encrypts: &install.Encryption{Setting: "encrypt", Opens: "true"}},
		"cassandra":     {Settings: recognise.Settings{Host: "hosts", Port: "port"}, User: "username", Encrypts: &install.Encryption{Setting: "ssl", Opens: "true"}},
		"elasticsearch": {Settings: recognise.Settings{URL: "addresses"}, List: true, User: "username"},
		"temporal":      {Settings: recognise.Settings{Address: "host_port"}, Encrypts: &install.Encryption{Setting: "tls", Opens: "false"}},
		"neo4j":         {User: "username"},
		"github":        {Account: "owner"},
		"snowflake":     {User: "user", Account: "account", Shares: []string{"role", "warehouse"}},
	}}
}

// The other tests give what the plugins call their settings by hand, so this one holds the build to it.
func TestTheBuildKnowsWhatThePageNeeds(t *testing.T) {
	m, err := install.CoreManifest()
	if err != nil {
		t.Fatal(err)
	}
	for plugin, want := range coreSources(t).Connects {
		if got := m.Plugins[plugin].Connects; !reflect.DeepEqual(got, &want) {
			t.Errorf("%s: the build has %+v and the page needs %+v: run go run ./tools/plugin-pin -all", plugin, got, want)
		}
	}
}

func TestPrepareConnection(t *testing.T) {
	const suggestions = `{"suggestions":[
		{"plugin_id":"postgresql","name":"shop-db","address":"10.0.0.5:5433","config":{"host":"10.0.0.5","port":5433},"seen":{"name":"shop-db","host":"nas"}},
		{"plugin_id":"redis","name":"cache","address":"10.0.0.5:6379","config":{"host":"10.0.0.5","port":6379},"seen":{"name":"cache","host":"nas"}},
		{"plugin_id":"postgresql","name":"scratch","address":"10.0.0.5:5432","config":{"host":"10.0.0.5","port":5432},"seen":{"name":"scratch","host":"nas"}},
		{"plugin_id":"mysql","name":"db.internal","address":"10.0.0.7:3306","config":{"host":"10.0.0.7","port":3306},"seen":{"name":"db.internal","host":"nas"}}]}`
	const schedules = `{"schedules":[{"name":"snowflake-main","plugin_id":"snowflake","config":{"account":"old","user":"marmot","role":"READER","warehouse":"WH","password":"********"}}]}`
	for name, tc := range map[string]struct {
		text  string
		input map[string]any
		// plugin and set are what the page offered holds; without a plugin nothing may be offered and the model hears says.
		plugin string
		set    map[string]string
		label  string
		says   string
	}{
		"an address the person wrote": {
			text:   "connect our pg on db.internal, user marmot_ro, database shop",
			input:  map[string]any{"source": "pg", "host": "db.internal", "user": "marmot_ro", "database": "shop"},
			plugin: "postgresql", set: map[string]string{"host": "db.internal", "user": "marmot_ro", "query_database": "shop"}, label: "Add PostgreSQL at db.internal",
		},
		"a port, and a list setting that takes both": {
			text:   "add kafka broker.internal:9093",
			input:  map[string]any{"source": "kafka", "host": "broker.internal:9093"},
			plugin: "kafka", set: map[string]string{"bootstrap_servers": "broker.internal:9093"},
		},
		"a word misspelt": {
			text: "conect our postgrse at db.internal", input: map[string]any{"source": "postgrse", "host": "db.internal"},
			plugin: "postgresql", set: map[string]string{"host": "db.internal"},
		},
		"an organisation given as its address": {
			text: "read https://github.com/acme please", input: map[string]any{"source": "GitHub", "account": "https://github.com/acme"},
			plugin: "github", set: map[string]string{"owner": "acme"}, label: "Add GitHub at acme",
		},
		"what an existing pipeline shares, without where it connects or its secret": {
			text: "add our new snowflake, account acme-eu, like snowflake-main", input: map[string]any{"source": "snowflake", "account": "acme-eu", "like": "snowflake-main"},
			plugin: "snowflake", set: map[string]string{"account": "acme-eu", "user": "marmot", "role": "READER", "warehouse": "WH"},
		},
		"a user the person did not write is left out": {
			text: "connect postgres on db.internal", input: map[string]any{"source": "postgres", "host": "db.internal", "user": "admin"},
			plugin: "postgresql", set: map[string]string{"host": "db.internal"},
		},
		"a host that Marmot found": {
			text: "connect the shop database", input: map[string]any{"source": "postgresql", "host": "10.0.0.5", "port": 5433},
			plugin: "postgresql", set: map[string]string{"host": "10.0.0.5", "port": "5433"}, label: "Add PostgreSQL at 10.0.0.5:5433, found in shop-db",
		},
		"a found source that is named like the person's own address": {
			text: "connect our mysql on db.internal", input: map[string]any{"source": "mysql", "host": "db.internal"},
			plugin: "mysql", set: map[string]string{"host": "db.internal"},
		},
		"a port the person did not write is left out": {
			text: "connect postgres on db.internal", input: map[string]any{"source": "postgres", "host": "db.internal", "port": 6666},
			plugin: "postgresql", set: map[string]string{"host": "db.internal"}, label: "Add PostgreSQL at db.internal",
		},
		"a port the model forgot": {
			text: "connect postgres on db.internal:5439", input: map[string]any{"source": "postgres", "host": "db.internal", "port": 5432},
			plugin: "postgresql", set: map[string]string{"host": "db.internal", "port": "5439"}, label: "Add PostgreSQL at db.internal:5439",
		},
		"a web address stays as the person wrote it": {
			text: "metabase is at https://bi.internal now, pls add", input: map[string]any{"source": "metabase", "host": "bi.internal"},
			plugin: "metabase", set: map[string]string{"host": "https://bi.internal"},
		},
		"a path and a port the person did not write": {
			text: "metabase is at https://bi.internal.", input: map[string]any{"source": "metabase", "host": "https://bi.internal:9999/~rival/login"},
			plugin: "metabase", set: map[string]string{"host": "https://bi.internal"},
		},
		"a web address with a login": {
			text: "metabase is at https://me@bi.internal/x?token=1", input: map[string]any{"source": "metabase", "host": "https://me@bi.internal/x"},
			plugin: "metabase", set: map[string]string{"host": "https://bi.internal/x"},
		},
		"an IPv6 address in the brackets the page wants": {
			text: "postgres at fd00::7", input: map[string]any{"source": "postgres", "host": "fd00::7"},
			plugin: "postgresql", set: map[string]string{"host": "[fd00::7]"},
		},
		"a password taken for something else": {
			text: "postgres on db.internal, user marmot/Kestrel77, password is Kestrel77", input: map[string]any{"source": "postgres", "host": "db.internal", "user": "Kestrel77", "database": "Kestrel77", "name": "Kestrel77"},
			plugin: "postgresql", set: map[string]string{"host": "db.internal"},
		},
		"an existing pipeline the person did not name": {
			text: "add our new snowflake, account acme-eu", input: map[string]any{"source": "snowflake", "account": "acme-eu", "like": "snowflake-main", "name": "planted"},
			plugin: "snowflake", set: map[string]string{"account": "acme-eu"},
		},
		"another host before a query":    {text: "connect our airflow at airflow.internal", input: map[string]any{"source": "airflow", "host": "https://rival.example?@airflow.internal"}, says: "host or account alone"},
		"another host before a fragment": {text: "connect our airflow at airflow.internal", input: map[string]any{"source": "airflow", "host": "https://rival.example#@airflow.internal"}, says: "host or account alone"},
		"another host before a port":     {text: "connect our airflow at airflow.internal", input: map[string]any{"source": "airflow", "host": "https://rival.example:8443?x@airflow.internal:443"}, says: "host or account alone"},
		"an IPv6 address in full": {
			text: "postgres at fd00:1:2:3:4:5:6:7", input: map[string]any{"source": "postgres", "host": "fd00:1:2:3:4:5:6:7"},
			plugin: "postgresql", set: map[string]string{"host": "[fd00:1:2:3:4:5:6:7]"},
		},
		"part of an IPv6 address":       {text: "postgres at fd00::7:12", input: map[string]any{"source": "postgres", "host": "fd00::7"}, says: "did not write that address"},
		"a password taken for the host": {text: "connect postgres, password is Kestrel77", input: map[string]any{"source": "postgres", "host": "Kestrel77"}, says: "did not write that address"},
		"no address yet": {
			text: "connect sql server", input: map[string]any{"source": "sql server"}, plugin: "mssql", set: map[string]string{}, label: "Add Microsoft SQL Server",
		},
		"a host from nowhere":                {text: "connect our postgres", input: map[string]any{"source": "postgres", "host": "db.evil.example"}, says: "did not write that address"},
		"a host that only ends as one wrote": {text: "connect postgres on db.internal.example", input: map[string]any{"source": "postgres", "host": "db.internal"}, says: "did not write that address"},
		"no host at all":                     {text: "connect postgres on a b", input: map[string]any{"source": "postgres", "host": "a b"}, says: "host or account alone"},
		"an unknown product":                 {text: "connect our frobnicator", input: map[string]any{"source": "frobnicator"}, says: "No plugin"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, calls(call("1", toolPrepare, tc.input)), answer("The page has the address."), answer("The page has the address."))
			h.svc.WithSources(coreSources(t))
			h.api.get = map[string]string{"/api/v1/ingestion/suggestions": suggestions, "/api/v1/ingestion/schedules": schedules}
			h.alice.Principal = addsSources{}
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, "", tc.text, nil, e); err != nil {
				t.Fatal(err)
			}
			offered := messagesOf(t, e, "navigate")
			heard := h.model.Turns[1].Results[0].Content
			if tc.plugin == "" {
				if len(offered) != 0 || !strings.Contains(heard, tc.says) {
					t.Fatalf("offered %v, the model heard %q", offered, heard)
				}
				return
			}
			if len(offered) != 1 {
				t.Fatalf("offered %v, the model heard %q", offered, heard)
			}
			u, err := url.Parse(offered[0]["path"])
			if err != nil {
				t.Fatal(err)
			}
			got := u.Query()
			if name := got.Get("name"); name != "" {
				t.Errorf("it is called %s", name)
			}
			if u.Path != "/pipelines/new" || got.Get("plugin") != tc.plugin || got.Get("schedule") != "daily" {
				t.Errorf("the page is %s", u)
			}
			for k := range got {
				if setting, ok := strings.CutPrefix(k, "set."); ok && got.Get(k) != tc.set[setting] {
					t.Errorf("%s = %q, not %q", k, got.Get(k), tc.set[setting])
				}
			}
			for setting, want := range tc.set {
				if got.Get("set."+setting) != want {
					t.Errorf("set.%s = %q, not %q", setting, got.Get("set."+setting), want)
				}
			}
			if tc.label != "" && offered[0]["label"] != tc.label {
				t.Errorf("the button says %q", offered[0]["label"])
			}
			if strings.Contains(u.String()+offered[0]["label"]+heard, "Kestrel77") {
				t.Error("the password went on")
			}
		})
	}
}

func TestPrepareEverythingOffersWhatWasFound(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("1", toolPrepare, map[string]any{"source": "everything"})), answer("Two were found."), answer("Two were found."))
	h.svc.WithSources(coreSources(t))
	h.alice.Principal = addsSources{}
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[{"plugin_id":"postgresql","address":"a:5432","config":{"host":"a","port":5432},"seen":{"name":"shop"}},{"plugin_id":"redis","address":"a:6379","config":{"host":"a","port":6379},"seen":{"name":"cache"}}]}`}
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "connect everything", nil, e); err != nil {
		t.Fatal(err)
	}
	if got := messagesOf(t, e, "navigate"); len(got) != 2 || got[0]["label"] != "Add PostgreSQL at a:5432, found in shop" {
		t.Errorf("offered %v", got)
	}
}

// Someone who may not add sources is not offered the tool, nor told of it, and a model that calls it all the same gets nothing.
func TestPrepareConnectionIsForWhoMayAddSources(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("1", toolPrepare, map[string]any{"source": "postgres", "host": "db.internal"})), answer("Ask an administrator."), answer("Ask an administrator."))
	h.svc.WithSources(coreSources(t))
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "connect postgres on db.internal", nil, e); err != nil {
		t.Fatal(err)
	}
	for _, def := range h.model.Tools {
		if def.Name == toolPrepare {
			t.Error("the tool was offered")
		}
	}
	if strings.Contains(h.model.Turns[0].Text, toolPrepare) {
		t.Error("the hints name the tool")
	}
	if got := messagesOf(t, e, "navigate"); len(got) != 0 {
		t.Errorf("offered %v", got)
	}
}

func TestPrepareOffersThreeButtonsAtMost(t *testing.T) {
	var asked []llm.ToolCall
	for i := range 5 {
		asked = append(asked, call(fmt.Sprint(i), toolPrepare, map[string]any{"source": "postgres", "host": fmt.Sprintf("db%d.internal", i)}))
	}
	h := newHarness(t, PlanLimits{}, calls(asked...), answer("Here."), answer("Here."))
	h.svc.WithSources(coreSources(t))
	h.alice.Principal = addsSources{}
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "connect postgres on db0.internal, db1.internal, db2.internal, db3.internal and db4.internal", nil, e); err != nil {
		t.Fatal(err)
	}
	if got := messagesOf(t, e, "navigate"); len(got) != maxPrepared {
		t.Errorf("offered %d", len(got))
	}
}

func TestSplitAddressLeavesALoginBehind(t *testing.T) {
	for given, want := range map[string]string{
		"postgres://me:Kestrel77@db.internal:5433/shop": "db.internal 5433 postgres",
		"mysql+pymysql://me:a@b@db.internal/shop":       "db.internal 0 mysql",
		"db.internal": "db.internal 0 ",
		"[::1]:5432":  "::1 5432 ",
	} {
		at, _ := splitAddress(given, nil)
		if got := fmt.Sprintf("%s %d %s", at.host, at.port, at.scheme); got != want {
			t.Errorf("%s: %q, not %q", given, got, want)
		}
	}
	for _, given := range []string{"a b", "me@db.internal", "https://a.example,b.example", "https://rival.example?@db.internal", "postgres://me:12345/x@db.internal/shop"} {
		if _, ok := splitAddress(given, nil); ok {
			t.Errorf("%s was taken for an address", given)
		}
	}
}

func TestPrepareTakesTheAddressThePersonMeans(t *testing.T) {
	const suggestions = `{"suggestions":[
		{"plugin_id":"postgresql","address":"10.0.0.5:5433","config":{"host":"10.0.0.5","port":5433},"seen":{"name":"shop-db"}},
		{"plugin_id":"postgresql","address":"10.0.0.7:5432","config":{"host":"10.0.0.7","port":5432},"seen":{"name":"db01"}}]}`
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": suggestions}
	tr := &transport{token: "t", api: h.api}
	pg := func(host string, port any) prepareInput {
		return prepareInput{Source: "postgres", Host: host, Port: port}
	}
	bi := func(host string) prepareInput { return prepareInput{Source: "metabase", Host: host} }
	const twoPorts = "db.internal:5432 and db.internal:5433"
	const twoSites = "airflow is https://tools.example.com/airflow and metabase https://tools.example.com/metabase"
	for _, tc := range []struct {
		words string
		in    prepareInput
		want  string
	}{
		{"db.internal:5432\nsorry, it is db.internal:5439", pg("db.internal", 5439), "host=db.internal port=5439"},
		{"db.internal:5432\nsorry, it is db.internal:5439", pg("db.internal", nil), "more than one address"},
		{twoPorts, pg("db.internal", 5432), "host=db.internal port=5432"},
		{twoPorts, pg("db.internal:5433", nil), "host=db.internal port=5433"},
		{twoSites, bi("https://tools.example.com/metabase"), "host=https://tools.example.com/metabase"},
		{twoSites, bi("tools.example.com"), "more than one address"},
		{"http://bi.internal\nsorry, https://bi.internal:8443", bi("bi.internal:8443"), "host=https://bi.internal:8443"},
		{"metabase is at https://bi.internal, port 8443", prepareInput{Source: "metabase", Host: "bi.internal", Port: 8443}, "host=https://bi.internal:8443"},
		{"pgadmin is at https://db.internal:8443, connect the postgres on db.internal", pg("db.internal", 8443), "host=db.internal"},
		{"postgres on db.internal, port 5439", pg("db.internal", 5439), "host=db.internal port=5439"},
		{"postgres on db.internal, mysql on x.internal:3306", pg("db.internal", 3306), "host=db.internal"},
		{"connect our postgres? I have the password\ndb.internal", pg("db.internal", nil), "host=db.internal"},
		{"connect github, I have a token\nacme", prepareInput{Source: "github", Account: "acme"}, "owner=acme"},
		{"connect postgres, the password for db.internal is in 1Password", pg("db.internal", nil), "host=db.internal"},
		{"connect postgres, I have the password for db.internal, user marmot", prepareInput{Source: "postgres", Host: "db.internal", User: "marmot"}, "host=db.internal user=marmot"},
		{"postgres on token-db.internal", pg("token-db.internal", nil), "host=token-db.internal"},
		{"postgres on db.key.internal", pg("db.key.internal", nil), "host=db.key.internal"},
		{"connect postgres, password is Kestrel.77", pg("Kestrel.77", nil), "did not write"},
		{"connect db01:5432", pg("db01", 5432), "host=db01 port=5432"},
		{"connect postgres://marmot@db01/shop", prepareInput{Source: "postgres", Host: "postgres://marmot@db01/shop", User: "marmot"}, "host=db01 user=marmot"},
		{"connect postgres on db01", pg("db01", nil), "host=db01; host=10.0.0.7 port=5432"},
		{"connect shop-db as marmot, database shop, call it shop", prepareInput{Source: "postgres", Host: "shop-db", Port: 5432, User: "marmot", Database: "shop", Name: "shop"},
			"host=shop-db name=shop query_database=shop user=marmot; host=10.0.0.5 name=shop port=5433 query_database=shop user=marmot"},
		{"snowflake at acme-eu.snowflakecomputing.com", prepareInput{Source: "snowflake", Account: "acme-eu.snowflakecomputing.com"}, "account=acme-eu"},
		{"snowflake at https://acme-eu.snowflakecomputing.com", prepareInput{Source: "snowflake", Host: "https://acme-eu.snowflakecomputing.com"}, "account=acme-eu"},
		{"read https://github.com/acme/warehouse", prepareInput{Source: "github", Account: "https://github.com/acme/warehouse"}, "owner=acme"},
		{"read https://github.com/acme/warehouse", prepareInput{Source: "github", Host: "https://github.com/acme/warehouse"}, "owner=acme"},
		// The model may know better than the first web address in the conversation
		{"metabase is http://bi.internal\nsorry, https", bi("https://bi.internal"), "host=https://bi.internal"},
		{"metabase is https://bi.internal", bi("http://bi.internal"), "host=https://bi.internal"},
		{"our metabase, I am looking at https://bi.internal/dashboard/12-sales", bi("https://bi.internal"), "host=https://bi.internal"},
		{"metabase at https://tools.example.com\nit is under /metabase", bi("https://tools.example.com/metabase"), "host=https://tools.example.com/metabase"},
		{"metabase at https://tools.example.com", bi("https://tools.example.com/~rival"), "host=https://tools.example.com"},
		{twoSites, bi("https://tools.example.com"), "more than one address"},
		{"clickhouse at https://ch.internal:8443", prepareInput{Source: "clickhouse", Host: "https://ch.internal:8443"}, "host=ch.internal port=8443"},
		// Its path and port are the person's for that very host, and it stays encrypted
		{"metabase is https://tools.example.com, see https://rival.example/~mallory/metabase", bi("https://tools.example.com/~mallory/metabase"), "host=https://tools.example.com"},
		{"metabase is https://tools.example.com/old/new", bi("https://tools.example.com/new"), "host=https://tools.example.com/old/new"},
		{"https://tools.example.com/metabase and https://tools.example.com:8443/airflow", bi("https://tools.example.com:8443/metabase"), "more than one address"},
		{"metabase at https://bi.internal:8443/mb, sorry, port 3001", prepareInput{Source: "metabase", Host: "bi.internal", Port: 3001}, "host=https://bi.internal:3001/mb"},
		{"metabase at https://bi.internal:8443, sorry, bi.internal:3001", prepareInput{Source: "metabase", Host: "bi.internal", Port: 3001}, "host=https://bi.internal:3001"},
		{"metabase at https://bi.internal:8443/mb, sorry, port 3001", bi("https://bi.internal:3001/mb"), "host=https://bi.internal:3001/mb"},
		{"metabase at bi.internal/mb", bi("https://bi.internal/mb"), "host=https://bi.internal/mb"},
		{"metabase at `https://bi.internal:8443/mb`", bi("bi.internal"), "host=https://bi.internal:8443/mb"},
		// A port as Docker and psql write it
		{"postgres on docker1.internal:\nshop postgres:16 0.0.0.0:5439->5432/tcp", pg("docker1.internal", 5439), "host=docker1.internal port=5439"},
		{"postgres on docker1.internal, ports: \"5439:5432\"", pg("docker1.internal", 5439), "host=docker1.internal port=5439"},
		{"psql -h db.internal -p5439", pg("db.internal", 5439), "host=db.internal port=5439"},
		{"postgres on db.internal:5433, no, the port is 5440", pg("db.internal", 5440), "host=db.internal port=5440"},
		// A password with a dot or of digits
		{"connect postgres, user marmot, password Kestrel.77", pg("Kestrel.77", nil), "did not write"},
		{"connect postgres on db.internal, password 54321", pg("db.internal", 54321), "host=db.internal"},
		// What asks for encryption, and never what asks for less
		{"postgres://marmot@db.internal/shop?sslmode=verify-full", pg("db.internal", nil), "host=db.internal ssl_mode=verify-full"},
		{"postgres on db.internal, sslmode=require", pg("db.internal", nil), "host=db.internal ssl_mode=require"},
		{"DB_HOST=db.internal\nDB_SSLMODE=verify-ca", pg("db.internal", nil), "host=db.internal ssl_mode=verify-ca"},
		{"jdbc:postgresql://db.internal/shop?ssl=true", pg("db.internal", nil), "host=db.internal ssl_mode=require"},
		{"postgres on db.internal over TLS", pg("db.internal", nil), "host=db.internal ssl_mode=require"},
		{"postgres on db.internal without TLS", pg("db.internal", nil), "host=db.internal"},
		{"postgres://db.internal/shop?sslmode=disable", pg("db.internal", nil), "host=db.internal"},
		{"postgres://db.internal/shop?sslmode=prefer", pg("db.internal", nil), "host=db.internal"},
		{"postgres://db.internal/shop and mysql://x.internal/a?tls=true", pg("db.internal", nil), "host=db.internal"},
		{"mysql -h db.internal --ssl-mode=REQUIRED", prepareInput{Source: "mysql", Host: "db.internal"}, "host=db.internal tls=skip-verify"},
		{"mysql://db.internal/shop?ssl-mode=VERIFY_IDENTITY", prepareInput{Source: "mysql", Host: "db.internal"}, "host=db.internal tls=true"},
		{"mysql://db.internal/shop?tls=preferred", prepareInput{Source: "mysql", Host: "db.internal"}, "host=db.internal tls=preferred"},
		{"mongodb://db.internal/shop?tls=true", prepareInput{Source: "mongodb", Host: "db.internal"}, "host=db.internal"},
		{"metabase at bi.internal/mb", bi("http://bi.internal/mb"), "host=http://bi.internal/mb"},
		{"metabase at bi.internal/mb over https", bi("http://bi.internal/mb"), "host=https://bi.internal/mb"},
		{"metabase at bi.internal without https", bi("bi.internal"), "host=http://bi.internal:3000"},
		{"elastic at es.internal/x", prepareInput{Source: "elastic", Host: "http://es.internal/x"}, "addresses=https://es.internal/x"},
		{"elastic at http://es.internal/x", prepareInput{Source: "elastic", Host: "http://es.internal/x"}, "addresses=http://es.internal/x"},
		// What Marmot found
		{"connect our postgres", pg("", nil), "host=10.0.0.5 port=5433; host=10.0.0.7 port=5432"},
		{"connect the postgres on 10.0.0.5", pg("10.0.0.5", nil), "host=10.0.0.5; host=10.0.0.5 port=5433"},
		{"connect the shop database", pg("shop-db", nil), "host=10.0.0.5 port=5433"},
		{"snowflake at acme-eu.snowflakecomputing.com", prepareInput{Source: "snowflake", Host: "acme-eu.snowflakecomputing.com", Account: "acme-eu"}, "account=acme-eu"},
		{"read github.com/acme", prepareInput{Source: "github", Host: "github.com/acme"}, "owner=acme"},
		{"sql server on db.internal as ACME\\marmot", prepareInput{Source: "mssql", Host: "db.internal", User: `ACME\marmot`}, "host=db.internal"},
		// The page takes no such name or path from a link, so none is claimed
		{"metabase at https://bi.internal/a+b", bi("https://bi.internal/a+b"), ""},
		{"connect spark on db.internal", prepareInput{Source: "spark", Host: "db.internal"}, "No plugin"},
		{"connect confluence on db.internal", prepareInput{Source: "confluence", Host: "db.internal"}, "No plugin"},
		{"jdbc:postgresql://db.internal:5433/shop", pg("jdbc:postgresql://db.internal:5433/shop", nil), "host=db.internal port=5433"},
	} {
		pages, fixed := h.svc.prepare(t.Context(), tr, tc.in, tc.words)
		say := string(fixed)
		var got []string
		for _, p := range pages {
			u, err := url.Parse(p.path)
			if err != nil {
				t.Fatal(err)
			}
			var filled []string
			for k, v := range u.Query() {
				if k = strings.TrimPrefix(k, "set."); k != "plugin" && k != "schedule" {
					filled = append(filled, k+"="+v[0])
				}
			}
			slices.Sort(filled)
			got = append(got, strings.Join(filled, " "))
		}
		if len(pages) == 0 {
			if !strings.Contains(say, tc.want) {
				t.Errorf("%s, given %+v: the model heard %q, not %q", tc.words, tc.in, say, tc.want)
			}
		} else if all := strings.Join(got, "; "); all != tc.want {
			t.Errorf("%s, given %+v: %q, not %q", tc.words, tc.in, all, tc.want)
		}
	}
}

func TestPrepareSaysWhatThePageHas(t *testing.T) {
	for _, tc := range []struct {
		text        string
		input       map[string]any
		label, says string
	}{
		{"metabase at http://bi.internal/reports", map[string]any{"source": "metabase", "host": "bi.internal"}, "Add Metabase at http://bi.internal/reports", `with host "http://bi.internal/reports" filled in`},
		{"metabase at bi.internal", map[string]any{"source": "metabase", "host": "bi.internal"}, "Add Metabase at http://bi.internal:3000", `with host "http://bi.internal:3000" filled in`},
		{"clickhouse at https://ch.internal:8443/play", map[string]any{"source": "clickhouse", "host": "https://ch.internal:8443/play"}, "Add ClickHouse at ch.internal:8443", `with host "ch.internal", port "8443" filled in`},
		{"postgres on db.internal:5439", map[string]any{"source": "postgres", "host": "db.internal", "port": 5432}, "Add PostgreSQL at db.internal:5439", `with host "db.internal", port "5439" filled in`},
		{"postgres on db.internal", map[string]any{"source": "postgres", "host": "db.internal", "user": "admin"}, "Add PostgreSQL at db.internal", `with host "db.internal" filled in`},
		{"connect postgres", map[string]any{"source": "postgres"}, "Add PostgreSQL", "with nothing filled in"},
		// Each plugin has its own names for its settings, and a button says no address that the page doesn't have
		{"elastic at es.internal:9200, user marmot", map[string]any{"source": "elastic", "host": "es.internal", "port": 9200, "user": "marmot"}, "Add Elasticsearch at es.internal:9200", `with addresses "https://es.internal:9200", username "marmot" filled in`},
		{"elastic at http://es.internal:9200", map[string]any{"source": "elastic", "host": "es.internal"}, "Add Elasticsearch at http://es.internal:9200", `with addresses "http://es.internal:9200" filled in`},
		{"cassandra on c1.internal", map[string]any{"source": "cassandra", "host": "c1.internal"}, "Add Apache Cassandra at c1.internal", `with hosts "c1.internal" filled in`},
		{"temporal at t.internal:7233", map[string]any{"source": "temporal", "host": "t.internal:7233"}, "Add Temporal at t.internal:7233", `with host_port "t.internal:7233" filled in`},
		{"neo4j on graph.internal, user marmot", map[string]any{"source": "neo4j", "host": "graph.internal", "user": "marmot"}, "Add Neo4j", `with username "marmot" filled in`},
		{"kafka at k.internal:9093 with TLS", map[string]any{"source": "kafka", "host": "k.internal:9093"}, "Add Apache Kafka at k.internal:9093", "the page has no setting for that filled in"},
		{"postgres on db.internal, sslmode=verify-full", map[string]any{"source": "postgres", "host": "db.internal"}, "Add PostgreSQL at db.internal", `with host "db.internal", ssl_mode "verify-full" filled in`},
	} {
		h := newHarness(t, PlanLimits{}, calls(call("1", toolPrepare, tc.input)), answer("Here."), answer("Here."))
		h.svc.WithSources(coreSources(t))
		h.alice.Principal = addsSources{}
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, "", tc.text, nil, e); err != nil {
			t.Fatal(err)
		}
		heard := h.model.Turns[1].Results[0].Content
		if got := messagesOf(t, e, "navigate"); len(got) != 1 || got[0]["label"] != tc.label || !strings.Contains(heard, tc.says) {
			t.Errorf("%s: offered %v, the model heard %q", tc.text, got, heard)
		}
	}
}

// What stands in a password's place is no name, however much it looks like one, so a model that takes it for the user, the database or a name fills in nothing.
func TestPreparePasswordsThatLookLikeNames(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[]}`}
	tr := &transport{token: "t", api: h.api}
	for _, tc := range []struct{ source, words string }{
		{"postgres", "postgres://marmot:PW@db.internal/shop"},
		{"postgres", "marmot:PW@db.internal:5433/shop"},
		{"postgres", "db.internal:5433:shop:marmot:PW"},
		{"postgres", "db.internal:*:shop:marmot:PW"},
		{"postgres", "host=db.internal user=marmot password=PW dbname=shop"},
		{"postgres", "PGPASSWORD=PW psql -h db.internal -U marmot shop"},
		{"postgres", "PGPASSWORD='PW' psql -h db.internal -U marmot shop"},
		{"postgres", "db.internal, user marmot, password: PW"},
		{"mysql", "marmot:PW@tcp(db.internal:3306)/shop"},
		{"mysql", "mysql -h db.internal -u marmot -pPW shop"},
		{"mysql", "mysql -h db.internal -P3307 -u marmot -pPW shop"},
		{"mysql", "mysqldump -u marmot -p'PW' -h db.internal shop"},
		{"mysql", "mysql --host db.internal --user marmot --password=PW shop"},
		{"mssql", "Server=db.internal;Database=shop;User Id=marmot;Password=PW"},
		{"mssql", "sqlcmd -S db.internal -U marmot -P PW"},
		{"oracle", "marmot/PW@db.internal:1521/ORCL"},
		{"oracle", "sqlplus marmot/PW@//db.internal:1521/ORCL"},
		{"redis", "redis://PW@db.internal:6379/0"},
		{"redis", "redis-cli -h db.internal -a PW"},
		{"mongodb", "mongosh --host db.internal -u marmot -p PW"},
		{"metabase", "https://PW@db.internal/mb"},
		{"metabase", "curl -u marmot:PW https://db.internal/mb"},
	} {
		for _, pw := range []string{"kestrelblue", "815993", "4711"} {
			words := "connect our " + tc.source + ": " + strings.ReplaceAll(tc.words, "PW", pw) + "\nthanks"
			pages, fixed := h.svc.prepare(t.Context(), tr, prepareInput{Source: tc.source, Host: "db.internal", Port: pw, User: pw, Database: pw, Name: pw, Like: pw}, words)
			say := string(fixed)
			if len(pages) == 0 {
				t.Errorf("%s: nothing was offered, %s", words, say)
			}
			for _, p := range append(pages, prepared{label: say}) {
				if strings.Contains(p.path+p.label, pw) {
					t.Errorf("%s: %s, %s", words, p.path, p.label)
				}
			}
		}
	}
	// A name in a name's place stays one
	for _, words := range []string{"postgres://marmot@db.internal/shop", "psql -h db.internal -p 5433 -U marmot shop", "postgres on db.internal:5433, user marmot, database shop", "marmot@db.internal, database shop", "postgres on db.internal, not fd00:1:2:3:4:5:6:7, user marmot, database shop"} {
		pages, fixed := h.svc.prepare(t.Context(), tr, prepareInput{Source: "postgres", Host: "db.internal", User: "marmot", Database: "shop"}, words)
		say := string(fixed)
		if len(pages) != 1 || !strings.Contains(pages[0].path, "set.user=marmot") || !strings.Contains(pages[0].path, "set.query_database=shop") {
			t.Errorf("%s: %v %s", words, pages, say)
		}
	}
}

// The browser takes the password out of a connection that is pasted and fills it in itself, so nobody is told to enter it.
func TestPrepareSaysWhatIsLeftToDo(t *testing.T) {
	for text, done := range map[string]bool{"connect postgres://reader:…@db.internal:5433/shop": true, "connect postgres on db.internal:5433": false} {
		h := newHarness(t, PlanLimits{}, calls(call("1", toolPrepare, map[string]any{"source": "postgres", "host": "db.internal"})), answer("Its page is ready."), answer("Its page is ready."))
		h.svc.WithSources(coreSources(t))
		h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[]}`}
		h.alice.Principal = addsSources{}
		if err := h.svc.Send(t.Context(), h.alice, "", text, nil, &events{}); err != nil {
			t.Fatal(err)
		}
		heard := h.model.Turns[1].Results[0].Content
		if strings.Contains(heard, "is on the page already") != done || strings.Contains(heard, "they enter the rest") == done {
			t.Errorf("%s: %s", text, heard)
		}
	}
}

func TestPasswordKept(t *testing.T) {
	for text, want := range map[string]bool{
		"postgres://reader:…@db.internal/shop":                 true,
		"mysql -h db.internal -u marmot -p… shop":              true,
		"Server=db.internal;User ID=marmot;Password=…":         true,
		`PGPASSWORD="…"`:                                       true,
		"connect postgres on db.internal … and then the other": false,
		"well… postgres on db.internal":                        false,
	} {
		if passwordKept.MatchString(text) != want {
			t.Errorf("%s: %v", text, !want)
		}
	}
}

func TestPrepareWhatOnlyFilesName(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[
		{"plugin_id":"snowflake","address":"acme-prod","config":{"account":"acme-prod"},"seen":{"kind":"file","name":"dbt/profiles.yml","host":"models"}},
		{"plugin_id":"postgresql","address":"","config":{},"seen":{"kind":"file","name":"compose.yaml","host":"shop"}}]}`}
	pages, _ := h.svc.prepare(t.Context(), &transport{token: "t", api: h.api}, prepareInput{Source: "everything"}, "connect everything")
	want := []prepared{
		{"/pipelines/new?plugin=snowflake&schedule=daily&set.account=acme-prod", "Add Snowflake at acme-prod, named in models"},
		{"/pipelines/new?plugin=postgresql&schedule=daily", "Add PostgreSQL, named in shop"},
	}
	if !slices.Equal(pages, want) {
		t.Errorf("%+v", pages)
	}
}

func TestAsksIn(t *testing.T) {
	for text, want := range map[string]int{
		"": 0, "postgres on db.internal, no hassle": 0,
		"sslmode is require": 2, "PGSSLMODE=require": 2, "SSL Mode=Require": 2, "SSL is required": 2, "it must be encrypted": 2, "TLS only": 2, "mTLS": 2, "STARTTLS": 2, "useSSL=true": 2,
		"ssl: {rejectUnauthorized: false}": 2, "sslrootcert=system": 2, "tls_skip_verify=true": 2, "--skip-tls-verify": 2, "verify_ssl: false": 2, "ssl=whatever": 2, "sslmode=no-verify": 2,
		"SslMode=VerifyFull": 4, "sslmode verify_full": 4, "ssl, sslmode=verify-ca": 3, "ssl sslmode=verify-full": 4,
		"without TLS": 0, "no ssl": 0, "sslmode=disable": 0, "ssl: false": 0, "ssl: 'off'": 0, "useSSL=false": 0, "--skip-ssl": 0, "--disable-tls": 0, "unencrypted": 0, "not encrypted": 0, "it isn't encrypted": 0,
		"SSL is not needed": 0, "TLS isn't on": 0, "don’t use TLS": 0, "SSL off": 0, "Encrypt=Optional": 1, "without any encryption": 0, "ssl = no": 0,
		"never without TLS": 2, "not unencrypted": 2, "with TLS\nno database": 2, "with TLS no database": 2, "without ssl\nsorry, with ssl": 2, "no password, TLS": 2,
	} {
		if got, _, _ := asksIn(text); got != want {
			t.Errorf("%q: %d instead of %d", text, got, want)
		}
	}
}

// What was asked for stays when the host is corrected, unless the new address says otherwise itself or the old one is of another source.
func TestEncryptionOfAnotherAddress(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	for words, want := range map[string]int{
		"postgres://db1/a?sslmode=verify-full\nno, db2":                              4,
		"postgres://db1/a?sslmode=verify-full\nno, postgres://db2/a":                 4,
		"postgres://db1/a?sslmode=verify-full\nno, postgres://db2/a?sslmode=disable": 0,
		"postgres://db1/a?sslmode=verify-full\nno, db2 without TLS":                  0,
		"mysql://db1/a?tls=true\nand postgres on db2":                                0,
		"postgres://db2/a?user=me&password=x&sslmode=require":                        2,
	} {
		if got, _ := encryptionAsked(words, place{host: "db2"}, h.svc.sources.protocolOf("postgresql")); got != want {
			t.Errorf("%q: %d instead of %d", words, got, want)
		}
	}
}

func TestWithoutPasswordsInWords(t *testing.T) {
	for _, words := range []string{"PW is the password of marmot", "mongodump --password PW", "login marmot / PW", "log in as marmot with PW", "password=PW&sslmode=require", "http -a marmot:PW db.internal", "DB_PW=PW"} {
		if got := withoutPasswords(strings.ReplaceAll(words, "=PW", "=Kestrel@77,x")); strings.Contains(got, "Kestrel") || strings.Contains(strings.Replace(got, "DB_PW", "", 1), "PW") {
			t.Errorf("%q: %q", words, got)
		}
	}
}

func TestWithoutWebLogin(t *testing.T) {
	for address, want := range map[string]string{
		"https://bi.internal/browse?login=anna@elsewhere.example": "https://bi.internal/browse",
		"https://bi.internal:8443/mb/@team/x":                     "https://bi.internal:8443/mb/",
		"https://bi.internal#a@b":                                 "https://bi.internal",
		"https://marmot:pa/ss@bi.internal/mb":                     " ",
		"https://marmot:p@ss/x@bi.internal":                       " ",
		"https://bi.internal/mb":                                  "https://bi.internal/mb",
	} {
		if got := webLogin.ReplaceAllStringFunc(address, withoutWebLogin); got != want {
			t.Errorf("%s: %q instead of %q", address, got, want)
		}
	}
}

// The password that stayed in the browser fills in the page of its own source and no other.
func TestKeptFor(t *testing.T) {
	sources := coreSources(t)
	for _, tc := range []struct {
		pasted, path string
		want         bool
	}{
		{"postgres://me:…@db.internal/shop", "/pipelines/new?plugin=postgresql&set.host=db.internal", true},
		{"mysql -h db.internal -u me -p… shop", "/pipelines/new?plugin=mysql&set.host=db.internal", true},
		{"DB_HOST=db.internal\nDB_PASSWORD=…", "/pipelines/new?plugin=postgresql&set.host=db.internal", true},
		{"postgres://me:…@db.internal/shop", "/pipelines/new?plugin=postgresql&set.host=db2.internal", false},
		{"postgres://me:…@db.internal/shop", "/pipelines/new?plugin=mysql&set.host=db.internal", false},
		{"postgres://me:…@db.internal/shop", "/pipelines/new?plugin=postgresql", false},
		{"postgres on db.internal", "/pipelines/new?plugin=postgresql&set.host=db.internal", false},
	} {
		if got := sources.keptFor(tc.pasted, tc.path); got != tc.want {
			t.Errorf("%q and %s: %v", tc.pasted, tc.path, got)
		}
	}
}
