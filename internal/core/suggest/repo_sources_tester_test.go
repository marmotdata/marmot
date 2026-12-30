package suggest

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
)

func rsRepo(name string, facts ...[2]string) repository {
	r := repository{Name: name}
	for _, f := range facts {
		r.Facts = append(r.Facts, fact{Kind: f[0], Value: f[1], SeenIn: "f"})
	}
	return r
}

func rsOffers(t *testing.T, in input) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, s := range core(t).suggestions(in) {
		_, twice := out[s.PluginID]
		assert.False(t, twice, "offered twice: %s", s.PluginID)
		out[s.PluginID] = s.Address
	}
	return out
}

// rsRepository is a repository of testdata/repositories.json: what the GitHub plugin sent for its generated files, and what is true of it, written down before the first run.
type rsRepository struct {
	Name string `json:"name"`
	// Offers are the plugins that are truly in use, with the address where the files give one.
	Offers map[string]string `json:"offers"`
	// OK may be offered and need not be, such as the database that Airflow keeps for itself.
	OK    []string `json:"ok"`
	Clues []any    `json:"clues"`
}

func TestRepoSourcesTesterGeneratedRepositories(t *testing.T) {
	data, err := os.ReadFile("testdata/repositories.json")
	require.NoError(t, err)
	var repos []rsRepository
	require.NoError(t, json.Unmarshal(data, &repos))
	e := newEnv(t)
	github := e.connect("code", "github", map[string]any{})
	all := map[string]bool{}
	assets := make([]runs.CreateAssetInput, 0, len(repos))
	for _, r := range repos {
		a := holds(r.Name)
		a.Metadata = map[string]any{"source_clues": r.Clues}
		assets = append(assets, a)
		var facts []fact
		raw, err := json.Marshal(r.Clues)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &facts))
		facts = slices.DeleteFunc(facts, func(f fact) bool { return !f.usable() })
		got := rsOffers(t, input{repositories: []repository{{Name: r.Name, Facts: facts}}})
		for id, address := range r.Offers {
			all[id] = true
			offered, ok := got[id]
			assert.True(t, ok, "%s: %s is missed", r.Name, id)
			assert.Equal(t, address, offered, "%s: %s", r.Name, id)
		}
		for id := range got {
			_, ok := r.Offers[id]
			assert.True(t, ok || slices.Contains(r.OK, id), "%s: %s is offered and not true", r.Name, id)
		}
	}
	// All of one organisation, through the database.
	e.read("code", github, assets...)
	require.Eventually(t, func() bool { return len(e.list()) == len(all) }, 5*time.Second, 20*time.Millisecond)
	for _, one := range e.list() {
		id, _, _ := strings.Cut(one, " ")
		assert.True(t, all[id], one)
	}
}

func TestRepoSourcesTesterScale(t *testing.T) {
	e := newEnv(t)
	github := e.connect("code", "github", map[string]any{})
	found := make([]runs.CreateAssetInput, 0, 500)
	for i := range 500 {
		facts := make([][3]string, 0, 96)
		if i%12 == 0 && i < 480 {
			facts = append(facts, [3]string{"url", "snowflake://acme-prod", "dbt/profiles.yml"})
		}
		for j := range 95 {
			facts = append(facts, [3]string{[]string{"port", "env", "driver", "image", "terraform_resource"}[j%5], []string{"5432:5432/tcp", "SNOWFLAKE_ACCOUNT", "pg", "acme/thing", "aws_iam_role"}[j%5], fmt.Sprintf("infra/%d/x.tf", j)})
		}
		found = append(found, holds(fmt.Sprintf("r%03d", i), facts...))
	}
	run, err := e.runs.StartRunAs(t.Context(), "code", "github", "tester", "schedule:"+github.ID, plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = e.runs.ProcessEntities(t.Context(), run.RunID, found, nil, nil, nil, nil, "code", "github")
	require.NoError(t, err)
	run.Status, run.Owner, run.SourceName, run.PipelineName = plugin.StatusCompleted, "schedule:"+github.ID, "github", "code"
	for range 3 {
		started := time.Now()
		require.NoError(t, e.suggest.refresh(t.Context(), run))
		refreshed := time.Since(started)
		started = time.Now()
		list, err := e.suggest.List(t.Context())
		require.NoError(t, err)
		t.Logf("refresh %v, list %v", refreshed, time.Since(started))
		require.Len(t, list, 1)
		assert.Equal(t, 39, list[0].Seen.Others)
	}
}

// The page says "acme-prod, not checked. Named in f of a and N more repositories", so N is of those that name acme-prod.
func TestRepoSourcesTesterCountStandsBesideTheAddress(t *testing.T) {
	in := input{repositories: []repository{rsRepo("z", [2]string{"url", "snowflake://acme-prod"}), rsRepo("y", [2]string{"url", "snowflake://acme-prod"})}}
	for i := range 10 {
		in.repositories = append(in.repositories, rsRepo(fmt.Sprintf("b%d", i), [2]string{"terraform_provider", "snowflake"}))
	}
	s := core(t).suggestions(in)[0]
	assert.Equal(t, "acme-prod", s.Address)
	assert.Equal(t, 1, s.Seen.Others)
	assert.Equal(t, "y", s.Seen.Host)
	in.repositories = append(in.repositories, rsRepo("x", [2]string{"url", "snowflake://acme-dev"}))
	s = core(t).suggestions(in)[0]
	assert.Empty(t, s.Address)
	assert.Equal(t, 12, s.Seen.Others)
}

func TestRepoSourcesTesterAddresses(t *testing.T) {
	for value, want := range map[string]string{
		"postgres://db.acme.io": "db.acme.io:5432", "postgres://db.acme.io:6543": "db.acme.io:6543", "postgres://db.acme.io.": "db.acme.io:5432",
		"postgres://db.eu-west-1.compute.internal": "db.eu-west-1.compute.internal:5432", "postgres://ip-10-0-0-5.ec2.internal": "ip-10-0-0-5.ec2.internal:5432", "postgres://db.xn--p1ai": "db.xn--p1ai:5432",
		"postgres://3.db.acme.io": "3.db.acme.io:5432", "postgres://my_db.acme.io": "my_db.acme.io:5432", "postgres://localhost-db.acme.io": "localhost-db.acme.io:5432", "postgres://db.lan": "db.lan:5432", "postgres://db.test.acme.io": "db.test.acme.io:5432", "postgres://example-corp.net": "example-corp.net:5432",
		"postgres://localhost": "", "postgres://localhost:5432": "", "postgres://db": "", "postgres://127.0.0.1:5432": "", "postgres://10.1.2.3": "",
		"postgres://127.1:5432": "", "postgres://127.0.1": "", "postgres://0x7f.0.0.1": "", "postgres://010.0.0.1": "", "postgres://1.2.3.0x4": "", "postgres://localhost.localdomain": "", "postgres://localhost.": "",
		"postgres://127.0.0.1.": "", "postgres://LOCALHOST.LOCALDOMAIN": "", "postgres://gateway.docker.internal": "", "postgres://host.docker.internal": "", "postgres://HOST.docker.internal": "", "postgres://host.containers.internal": "", "postgres://kubernetes.docker.internal": "",
		"postgres://db.default.svc": "", "postgres://db.default.svc.cluster.local": "", "postgres://db.lan.local.": "",
		"postgres://user:pw@db.acme.io": "", "postgres://user@db.acme.io": "", "postgres://db.acme.io:99999": "", "postgres://db.acme.io:0": "", "postgres://[::1]:5432": "", "postgres://::1": "", "postgres://": "",
		"postgres://<b>.x": "", "postgres://a b.c": "", "postgres://db.acme.io\x00.x": "", "postgres://db.acme.io\n": "", "postgres://..": "", "postgres://.a": "",
		"snowflake://localhost": "", "snowflake://user:pw@acme": "", "snowflake://10.0.0.1": "", "snowflake://snowflake.localhost.localstack.cloud": "", "snowflake://acme.snowflakecomputing.com": "acme", "snowflake://ACME.SNOWFLAKECOMPUTING.COM": "ACME", "snowflake://acme-prod:443": "acme-prod", "snowflake://acme.privatelink.snowflakecomputing.com": "acme.privatelink", "snowflake://<script>alert(1)</script>": "",
		"snowflake://xy12345.eu-west-1.aws": "xy12345.eu-west-1.aws", "snowflake://acme_prod": "acme_prod", "bigquery://localhost": "", "bigquery://acme-dwh": "acme-dwh",
		"clickhouse://ch.acme.io:8123": "", "clickhouse://ch.acme.io:8443": "", "clickhouse://ch.acme.io:9440": "ch.acme.io:9440", "redis://r.acme.io": "r.acme.io:6379",
	} {
		list := core(t).suggestions(input{repositories: []repository{rsRepo("r", [2]string{"url", value})}})
		got := ""
		if len(list) > 0 {
			got = list[0].Address
			assert.Equal(t, want == "", len(list[0].Config) == 0, "the settings of %q", value)
		}
		assert.Equal(t, want, got, "%q", value)
	}
}

func TestRepoSourcesTesterOddShapes(t *testing.T) {
	e := newEnv(t)
	github := e.connect("code", "github", map[string]any{})
	good := holds("good", [3]string{"image", "postgres", "compose.yaml"})
	odd := func(name string, clues any, more ...any) runs.CreateAssetInput {
		a := holds(name)
		a.Metadata = map[string]any{"source_clues": clues}
		if len(more) > 0 {
			a.Metadata["source_clues_unread"] = more[0]
		}
		return a
	}
	ok := map[string]any{"kind": "image", "value": "mysql", "seen_in": "c.yaml"}
	// The rest of the repository counts in spite of what is odd in it.
	keeps := []string{"value is a number", "list of null", "unread is a string", "unread is an object", "very many"}
	for name, a := range map[string]runs.CreateAssetInput{
		"string": odd("odd", "postgres"), "object": odd("odd", map[string]any{"kind": "image"}), "number": odd("odd", 7), "null": odd("odd", nil),
		"list of strings": odd("odd", []any{"image", "mysql"}), "value is a number": odd("odd", []any{ok, map[string]any{"kind": "image", "value": 5, "seen_in": "c"}}),
		"value is a list": odd("odd", []any{map[string]any{"kind": "url", "value": []any{"x"}, "seen_in": "c"}}), "list of null": odd("odd", []any{nil, ok}),
		"unread is a string": odd("odd", []any{ok}, "true"), "unread is an object": odd("odd", []any{ok}, map[string]any{"a": 1}),
		"control characters": odd("odd", []any{map[string]any{"kind": "image", "value": "mysql", "seen_in": "c\u0007\u202e\n<img src=x onerror=alert(1)>.yaml"}}),
		"a very long path":   odd("odd", []any{map[string]any{"kind": "image", "value": "mysql", "seen_in": strings.Repeat("p/", 200000) + "c.yaml"}}),
		"very many":          odd("odd", slices.Repeat([]any{ok}, 20000)),
	} {
		e.read("code", github, good, a)
		// The list is worked out beside the run, which takes longer on a busy machine.
		time.Sleep(150 * time.Millisecond)
		var list []Suggestion
		offered := func(plugin string) bool {
			return slices.ContainsFunc(list, func(s Suggestion) bool { return s.PluginID == plugin })
		}
		for range 100 {
			var err error
			list, err = e.suggest.List(t.Context())
			require.NoError(t, err, name)
			if offered("postgresql") && offered("mysql") == slices.Contains(keeps, name) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		for _, s := range list {
			assert.LessOrEqual(t, len(s.Seen.Name), 200, name)
			assert.NotContains(t, s.Seen.Name, "<", name)
		}
		assert.True(t, offered("postgresql"), "%s stops the others", name)
		assert.Equal(t, slices.Contains(keeps, name), offered("mysql"), name)
	}
}

func TestRepoSourcesTesterUnreadGoneAndFailed(t *testing.T) {
	e := newEnv(t)
	github := e.connect("code", "github", map[string]any{})
	a, b := holds("a", [3]string{"image", "postgres", "c"}), holds("b", [3]string{"image", "mysql", "c"})
	unread := func(name string) runs.CreateAssetInput {
		x := holds(name)
		x.Metadata = map[string]any{"source_clues_unread": true}
		return x
	}
	e.read("code", github, a, b)
	e.eventually("mysql ", "postgresql ")
	for range 3 {
		e.read("code", github, unread("a"), unread("b"))
	}
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, []string{"mysql ", "postgresql "}, e.list())
	e.read("code", github, unread("a"))
	e.eventually("postgresql ")
	e.read("code", github, holds("a"))
	e.eventually()
	e.read("code", github, a)
	e.eventually("postgresql ")
	run, err := e.runs.StartRunAs(t.Context(), "code", "github", "tester", "schedule:"+github.ID, plugin.RawPluginConfig{})
	require.NoError(t, err)
	require.NoError(t, e.runs.CompleteRun(t.Context(), run.RunID, plugin.StatusFailed, nil, ""))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, []string{"postgresql "}, e.list(), "after a failed run")
	require.NoError(t, e.schedules.DeleteSchedule(t.Context(), github.ID))
	assert.Empty(t, e.list(), "the pipeline is deleted")
}

func TestRepoSourcesTesterTwoPipelinesSeeOneRepository(t *testing.T) {
	e := newEnv(t)
	one, two := e.connect("one", "github", map[string]any{}), e.connect("two", "github", map[string]any{})
	a := holds("a", [3]string{"image", "postgres", "c"})
	e.read("one", one, a)
	e.read("two", two, a)
	require.Eventually(t, func() bool {
		var n int
		_ = e.db.QueryRow(t.Context(), `SELECT count(*) FROM source_clues`).Scan(&n)
		return n == 2
	}, 5*time.Second, 10*time.Millisecond)
	list, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Zero(t, list[0].Seen.Others)
	// The first no longer sees it, the second does.
	e.read("one", one, holds("z"))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, []string{"postgresql "}, e.list())
	require.NoError(t, e.suggest.Ignore(t.Context(), list[0].ID, "x", false))
	assert.Empty(t, e.list())
	e.read("two", two, a)
	time.Sleep(200 * time.Millisecond)
	assert.Empty(t, e.list(), "back after a run")
	require.NoError(t, e.suggest.Restore(t.Context(), list[0].ID, false))
	assert.Equal(t, []string{"postgresql "}, e.list())
}

func TestRepoSourcesTesterIgnoreBesideDocker(t *testing.T) {
	e := newEnv(t)
	github := e.connect("code", "github", map[string]any{})
	docker := e.connect("containers", "docker", map[string]any{"host": "/var/run/docker.sock"})
	owner := "schedule:" + docker.ID
	db := ran("shop-db", "postgres:17", port("5432:5432/tcp"))
	e.read("code", github, holds("a", [3]string{"image", "postgres", "c"}))
	e.eventually("postgresql ")
	file, _ := e.suggest.List(t.Context())
	require.NoError(t, e.suggest.Ignore(t.Context(), file[0].ID, "x", false))
	assert.Empty(t, e.list())
	e.scan("containers", owner, plugin.StatusCompleted, db)
	e.eventually("postgresql localhost:5432")
	require.NoError(t, e.suggest.Restore(t.Context(), file[0].ID, false))
	assert.Equal(t, []string{"postgresql localhost:5432"}, e.list(), "only the container after the file is restored")
	box, _ := e.suggest.List(t.Context())
	require.NoError(t, e.suggest.Ignore(t.Context(), box[0].ID, "x", false))
	assert.Empty(t, e.list(), "the container is ignored")
	e.scan("containers", owner, plugin.StatusCompleted, ran("cache", "redis:8", port("6379:6379/tcp")))
	e.eventually("redis localhost:6379")
	require.NoError(t, e.suggest.Restore(t.Context(), box[0].ID, false))
	assert.ElementsMatch(t, []string{"redis localhost:6379", "postgresql "}, e.list(), "the file is offered once the container is restored")
	require.NoError(t, e.suggest.Ignore(t.Context(), file[0].ID, "x", false))
	assert.Equal(t, []string{"redis localhost:6379"}, e.list())
}

// Rows from before the plugin was kept have only who ignored it. The container still runs, so its plugin is known.
func TestRepoSourcesTesterIgnoredByAnEarlierMarmot(t *testing.T) {
	e := newEnv(t)
	docker := e.connect("containers", "docker", map[string]any{"host": "/var/run/docker.sock"})
	e.scan("containers", "schedule:"+docker.ID, plugin.StatusCompleted, ran("shop-db", "postgres:17", port("5432:5432/tcp")))
	e.eventually("postgresql localhost:5432")
	box, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.NoError(t, e.suggest.Ignore(t.Context(), box[0].ID, "x", false))
	_, err = e.db.Exec(t.Context(), `UPDATE source_clues SET facts = '{"by": "x"}' WHERE kind = 'ignored'`)
	require.NoError(t, err)
	e.read("code", e.connect("code", "github", map[string]any{}), holds("a", [3]string{"image", "postgres", "c"}, [3]string{"image", "nats", "c"}))
	e.eventually("nats ")
}

func TestRepoSourcesTesterMarmotsOwnFile(t *testing.T) {
	at := func(value, file string) fact { return fact{Kind: "image", Value: value, SeenIn: file} }
	for name, c := range map[string]struct {
		facts []fact
		want  map[string]string
	}{
		"its Compose file":         {[]fact{at("ghcr.io/marmotdata/marmot", "c"), at("postgres", "c")}, map[string]string{}},
		"a mirror":                 {[]fact{at("registry.acme.io/mirror/marmot", "c"), at("postgres", "c")}, map[string]string{}},
		"database in an override":  {[]fact{at("marmotdata/marmot", "compose.yaml"), at("postgres", "compose.override.yaml")}, map[string]string{}},
		"another folder":           {[]fact{at("marmotdata/marmot", "c"), at("postgres", "shop/c")}, map[string]string{"postgresql": ""}},
		"another kind of database": {[]fact{at("marmotdata/marmot", "compose.marmot.yaml"), at("postgres", "compose.marmot.yaml"), at("mysql", "compose.yaml")}, map[string]string{"mysql": ""}},
	} {
		assert.Equal(t, c.want, rsOffers(t, input{repositories: []repository{{Name: "r", Facts: c.facts}}}), name)
	}
}

func TestRepoSourcesTesterMigrationDown(t *testing.T) {
	e := newEnv(t)
	github := e.connect("code", "github", map[string]any{})
	e.read("code", github, holds("a", [3]string{"image", "postgres", "c"}))
	e.eventually("postgresql ")
	list, _ := e.suggest.List(t.Context())
	require.NoError(t, e.suggest.Ignore(t.Context(), list[0].ID, "x", false))
	data, err := os.ReadFile("../../store/postgres/migrations/000134_clues_of_repositories.sql")
	require.NoError(t, err)
	up, down, _ := strings.Cut(string(data), "---- create above / drop below ----")
	for range 2 {
		_, err = e.db.Exec(t.Context(), down)
		require.NoError(t, err)
		_, err = e.db.Exec(t.Context(), `INSERT INTO source_clues (schedule_id, kind, thing) VALUES ($1, 'repository', 'x')`, github.ID)
		require.Error(t, err)
		_, err = e.db.Exec(t.Context(), up)
		require.NoError(t, err)
	}
	var checks, ignored int
	require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM pg_constraint WHERE conrelid = 'source_clues'::regclass AND contype = 'c'`).Scan(&checks))
	require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM source_clues WHERE kind = 'ignored'`).Scan(&ignored))
	assert.Equal(t, 2, checks)
	assert.Equal(t, 1, ignored)
}
