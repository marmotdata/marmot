package assistant

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/plugin/install"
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
	return Sources{Names: names, Declarations: m.Declarations()}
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
			plugin: "postgresql", set: map[string]string{"host": "db.internal", "user": "marmot_ro", "database": "shop"}, label: "Add PostgreSQL at db.internal",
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
			plugin: "github", set: map[string]string{"account": "acme"}, label: "Add GitHub at acme",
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
		"a source that Marmot found, by its name": {
			text: "connect shop-db, the postgres you found", input: map[string]any{"source": "postgres", "host": "shop-db"},
			plugin: "postgresql", set: map[string]string{"host": "10.0.0.5", "port": "5433"},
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
		"another host before a query":    {text: "connect our airflow at airflow.internal", input: map[string]any{"source": "airflow", "host": "https://rival.example?@airflow.internal"}, says: "did not write that address"},
		"another host before a fragment": {text: "connect our airflow at airflow.internal", input: map[string]any{"source": "airflow", "host": "https://rival.example#@airflow.internal"}, says: "did not write that address"},
		"another host before a port":     {text: "connect our airflow at airflow.internal", input: map[string]any{"source": "airflow", "host": "https://rival.example:8443?x@airflow.internal:443"}, says: "did not write that address"},
		"part of an IPv6 address":        {text: "postgres at fd00::7:12", input: map[string]any{"source": "postgres", "host": "fd00::7"}, says: "did not write that address"},
		"a password taken for the host":  {text: "connect postgres, password is Kestrel77", input: map[string]any{"source": "postgres", "host": "Kestrel77"}, says: "did not write that address"},
		"no address yet": {
			text: "connect postgres", input: map[string]any{"source": "postgres"}, plugin: "postgresql", set: map[string]string{}, label: "Add PostgreSQL",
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
		"https://rival.example?@db.internal":            "rival.example 0 https",
		"db.internal":                                   "db.internal 0 ",
		"[::1]:5432":                                    "::1 5432 ",
	} {
		at, _ := splitAddress(given, nil)
		if got := fmt.Sprintf("%s %d %s", at.host, at.port, at.scheme); got != want {
			t.Errorf("%s: %q, not %q", given, got, want)
		}
	}
	for _, given := range []string{"a b", "me@db.internal", "https://a.example,b.example"} {
		if _, ok := splitAddress(given, nil); ok {
			t.Errorf("%s was taken for an address", given)
		}
	}
}
