package assistant

import (
	"net/url"
	"strings"
	"testing"
)

// Shapes of addresses a password stands in. The model hands on the whole of what was pasted; a password with a bare /, ? or # in it is the hard case, as an address ends there for a parser.
func TestTesterNoPasswordComesBackWhateverTheShape(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[]}`}
	tr := &transport{token: "t", api: h.api}
	passwords := []string{"Kestrel77", "Kestrel.77", "Kestrel/77x", "4711/Kestrel77", "4711/77", "Kestrel@77x", "Kestrel#77x", "Kestrel?77x", "Kestrel:77x", "Kes%2Ftrel77", "kestrelblue", "815993", "Kestrel,77x", "Kestrel(77)", "Kes trel77", "Kestrel_77-x", "Kestrel;77x"}
	shapes := []struct{ source, text, host string }{
		{"postgres", "postgres://marmot:PW@db.internal:5433/shop", ""},
		{"postgres", "postgresql+asyncpg://marmot:PW@db.internal/shop", ""},
		{"postgres", "jdbc:postgresql://db.internal:5433/shop?user=marmot&password=PW", ""},
		{"postgres", "postgres://db.internal/shop?user=marmot&password=PW", ""},
		{"postgres", "host=db.internal port=5433 user=marmot password=PW dbname=shop", "db.internal"},
		{"postgres", "db.internal:5433:shop:marmot:PW", "db.internal"},
		{"postgres", "db.internal:5433:shop:marmot:PW", ""},
		{"postgres", "marmot:PW@db.internal", ""},
		{"postgres", "marmot:PW@db.internal:5433/shop", ""},
		{"postgres", "PW@db.internal:5433", ""},
		{"mysql", "marmot:PW@tcp(db.internal:3306)/shop", ""},
		{"mysql", "mysql -h db.internal -u marmot -pPW shop", "db.internal"},
		{"mysql", "mysql://marmot:PW@db.internal/shop", ""},
		{"mssql", "jdbc:sqlserver://db.internal:1433;databaseName=shop;user=marmot;password=PW", ""},
		{"mssql", "Server=db.internal,1433;Database=shop;User Id=marmot;Password=PW;", "db.internal"},
		{"mssql", "sqlserver://marmot:PW@db.internal?database=shop", ""},
		{"oracle", "marmot/PW@db.internal:1521/ORCL", ""},
		{"oracle", "jdbc:oracle:thin:marmot/PW@db.internal:1521/ORCL", ""},
		{"redis", "redis://:PW@db.internal:6379/0", ""},
		{"redis", "redis://PW@db.internal:6379/0", ""},
		{"redis", "redis-cli -h db.internal -a PW", "db.internal"},
		{"mongodb", "mongodb+srv://marmot:PW@db.internal/shop", ""},
		{"mongodb", "mongodb://marmot:PW@db.internal:27017,db2.internal:27017/shop", ""},
		{"metabase", "https://marmot:PW@bi.internal/mb", ""},
		{"metabase", "https://PW@bi.internal/mb", ""},
		{"metabase", "https://bi.internal/mb?token=PW", ""},
		{"metabase", "https://bi.internal/mb#access_token=PW", ""},
		{"metabase", "https://bi.internal/mb;password=PW", ""},
		{"metabase", "http://bi.internal:PW@bi.internal/mb", ""},
		{"metabase", "marmot:PW@bi.internal/mb", ""},
		{"elasticsearch", "https://elastic:PW@es.internal:9200", ""},
		{"snowflake", "snowflake://marmot:PW@acme-eu/shop", ""},
		{"snowflake", "https://marmot:PW@acme-eu.snowflakecomputing.com", ""},
		{"github", "https://PW@github.com/acme", ""},
		{"github", "https://marmot:PW@github.com/acme/shop.git", ""},
	}
	n, offered := 0, 0
	for _, s := range shapes {
		for _, pw := range passwords {
			address := strings.ReplaceAll(s.text, "PW", pw)
			host := s.host
			if host == "" {
				host = address
			}
			for _, words := range []string{"connect " + address, "connect our " + s.source + " please: `" + address + "`", address + "\nyes, that one"} {
				for _, in := range []prepareInput{
					{Source: s.source, Host: host},
					{Source: s.source, Host: host, User: "marmot", Database: "shop"},
					{Source: s.source, Account: host},
					{Source: s.source, Host: host, Account: host, Name: address, Like: address, User: address, Database: address},
					{Source: address, Host: host},
				} {
					n++
					pages, fixed := h.svc.prepare(t.Context(), tr, in, words)
					say := string(fixed)
					out := say
					for _, p := range pages {
						offered++
						q, _ := url.QueryUnescape(p.path)
						out += "\n" + p.label + "\n" + filledIn(p.path) + "\n" + q
					}
					for _, part := range append(strings.FieldsFunc(pw, func(r rune) bool { return strings.ContainsRune("/@#?:,; ()", r) }), pw) {
						if len(part) >= 4 && strings.Contains(out, part) {
							t.Errorf("%q, given %+v: %q comes back in %q", words, in, part, strings.TrimSpace(out))
							break
						}
					}
				}
			}
		}
	}
	t.Logf("%d calls, %d pages offered", n, offered)
}

// Metabase keeps its user name in a folded section, which the page fills in from no link, so it may not be claimed.
func TestTesterWhatAnotherPipelineSharesIsClaimedOnlyWhereThePageTakesIt(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[]}`,
		"/api/v1/ingestion/schedules": `{"schedules":[{"name":"bi-main","plugin_id":"metabase","config":{"host":"https://old.internal","username":"marmot"}}]}`}
	pages, fixed := h.svc.prepare(t.Context(), &transport{token: "t", api: h.api}, prepareInput{Source: "metabase", Host: "https://bi.internal", Like: "bi-main"}, "connect metabase at https://bi.internal like bi-main")
	say := string(fixed)
	if len(pages) != 1 {
		t.Fatalf("%v %s", pages, say)
	}
	if got := filledIn(pages[0].path); strings.Contains(got, "username") {
		t.Errorf("the model hears that the page has %s", got)
	}
}

func TestTesterMendedPoints(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.svc.WithSources(coreSources(t))
	h.api.get = map[string]string{"/api/v1/ingestion/suggestions": `{"suggestions":[]}`}
	tr := &transport{token: "t", api: h.api}
	long := strings.Repeat("a", 250)
	for _, tc := range []struct {
		words string
		in    prepareInput
		want  string
	}{
		{`sql server on db.internal as ACME\marmot, database shop`, prepareInput{Source: "mssql", Host: "db.internal", User: `ACME\marmot`, Database: "shop"}, `database "shop", host "db.internal"`},
		{"postgres on db.internal as marmot@corp.example", prepareInput{Source: "postgres", Host: "db.internal", User: "marmot@corp.example"}, `host "db.internal"`},
		{"postgres on db.internal, database shop/eu", prepareInput{Source: "postgres", Host: "db.internal", Database: "shop/eu"}, `host "db.internal"`},
		{"metabase at https://bi.internal/a b", prepareInput{Source: "metabase", Host: "https://bi.internal/a%20b"}, ""},
		{"metabase at https://bi.internal/r%C3%A9sum%C3%A9", prepareInput{Source: "metabase", Host: "https://bi.internal/r%C3%A9sum%C3%A9"}, ""},
		{"metabase at https://bi.internal/a@b", prepareInput{Source: "metabase", Host: "https://bi.internal/a@b"}, ""},
		{"metabase at https://bi.internal/" + long, prepareInput{Source: "metabase", Host: "https://bi.internal/" + long}, ""},
		{"metabase at https://bi.internal:8443/mb/x, sorry, port 3001", prepareInput{Source: "metabase", Host: "https://bi.internal/mb/x", Port: 3001}, `host "https://bi.internal:3001/mb/x"`},
		{"metabase at https://bi.internal/mb\nno, the port is 3001", prepareInput{Source: "metabase", Host: "bi.internal:3001"}, `host "https://bi.internal:3001/mb"`},
		{"metabase at https://bi.internal:8443/mb\nno, bi.internal:3001", prepareInput{Source: "metabase", Host: "https://bi.internal:3001/mb"}, `host "https://bi.internal:3001/mb"`},
		{"metabase at https://bi.internal:8443/mb\nno, https://bi.internal:3001/mb", prepareInput{Source: "metabase", Host: "bi.internal", Port: 3001}, `host "https://bi.internal:3001/mb"`},
		{"atlas, account acme-purview", prepareInput{Source: "atlas", Account: "acme-purview"}, "nothing"},
	} {
		pages, fixed := h.svc.prepare(t.Context(), tr, tc.in, tc.words)
		say := string(fixed)
		got := say
		if len(pages) > 0 {
			got = filledIn(pages[0].path)
		}
		if tc.want == "" && len(pages) > 0 && strings.Contains(got, "host") || tc.want != "" && got != tc.want {
			t.Errorf("%.90s: %.200s, want %q", tc.words, got, tc.want)
		} else {
			t.Logf("%.90s: %.200s", tc.words, got)
		}
	}
}
