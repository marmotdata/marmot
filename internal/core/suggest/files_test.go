package suggest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
)

// holds is a repository as the GitHub plugin sends it, with what its files name as kind, value and file.
func holds(name string, facts ...[3]string) runs.CreateAssetInput {
	mrn := "mrn://asset/repository/github/acme." + name
	clues := make([]any, 0, len(facts))
	for _, f := range facts {
		clues = append(clues, map[string]any{"kind": f[0], "value": f[1], "seen_in": f[2]})
	}
	return runs.CreateAssetInput{Name: name, MRN: &mrn, Type: "Repository", Providers: []string{"GitHub"}, Metadata: map[string]any{"source_clues": clues}}
}

func (e *env) read(name string, s *runs.Schedule, found ...runs.CreateAssetInput) {
	e.t.Helper()
	run, err := e.runs.StartRunAs(e.t.Context(), name, "github", "tester", "schedule:"+s.ID, plugin.RawPluginConfig{})
	require.NoError(e.t, err)
	_, err = e.runs.ProcessEntities(e.t.Context(), run.RunID, found, nil, nil, nil, nil, name, "github")
	require.NoError(e.t, err)
	require.NoError(e.t, e.runs.CompleteRun(e.t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
}

func TestConnectingGitHubOffersWhatItsFilesName(t *testing.T) {
	e := newEnv(t)
	github := e.connect("code", "github", map[string]any{})
	account := [3]string{"url", "snowflake://acme-prod", "dbt/profiles.yml"}
	bucket := [3]string{"terraform_resource", "aws_s3_bucket", "infra/main.tf"}
	shop := holds("shop", [3]string{"image", "postgres", "compose.yaml"}, account)

	e.read("code", github, shop, holds("models", account), holds("infra", bucket, [3]string{"driver", "mysql2", "package.json"}, [3]string{"env", "CLICKHOUSE_HOST", ".env.example"}))
	e.eventually("snowflake acme-prod", "postgresql ", "s3 ")

	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Seen{Kind: "file", Name: "dbt/profiles.yml", Host: "models", Others: 1}, all[0].Seen)
	assert.Equal(t, map[string]any{"account": "acme-prod"}, all[0].Config)
	assert.Empty(t, all[1].Config, "a Compose file does not say where it runs")

	// Connected: nothing more to say about that kind of source.
	db := e.connect("db", "postgresql", map[string]any{"host": "db.example.org", "port": 5432})
	assert.Equal(t, []string{"snowflake acme-prod", "s3 "}, e.list())
	require.NoError(t, e.schedules.DeleteSchedule(t.Context(), db.ID))

	// Files that could not be read this time still name what they named, and a repository that is gone names nothing.
	unread := holds("shop")
	unread.Metadata = map[string]any{"source_clues_unread": true}
	e.read("code", github, unread)
	// One repository names each now, so they go by name.
	e.eventually("postgresql ", "snowflake acme-prod")

	// Ignored for good.
	all, err = e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Equal(t, "snowflake", all[1].PluginID)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[1].ID, "alice", false))
	e.read("code", github, shop, holds("models", account))
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, []string{"postgresql "}, e.list())
	require.NoError(t, e.suggest.Restore(t.Context(), all[1].ID, false))
	assert.Len(t, e.list(), 2)
}

// A database that runs is offered as itself, and a file that names one like it adds no second offer.
func TestARunningDatabaseIsOfferedInPlaceOfAFile(t *testing.T) {
	e := newEnv(t)
	e.read("code", e.connect("code", "github", map[string]any{}), holds("shop", [3]string{"image", "postgres", "compose.yaml"}))
	e.eventually("postgresql ")
	docker := e.connect("containers", "docker", map[string]any{"host": "/var/run/docker.sock"})
	e.scan("containers", "schedule:"+docker.ID, plugin.StatusCompleted, ran("shop-db", "postgres:17", port("5432:5432/tcp")))
	e.eventually("postgresql localhost:5432")
}

func TestWhereAFileSaysASourceIs(t *testing.T) {
	e := newEnv(t)
	r := e.suggest.known
	for _, tc := range []struct {
		name  string
		facts []fact
		want  string
	}{
		{"a host", []fact{{Kind: "url", Value: "postgres://db.example.org:5433", SeenIn: "a"}}, "db.example.org:5433"},
		{"the port left out", []fact{{Kind: "url", Value: "postgres://db.example.org", SeenIn: "a"}}, "db.example.org:5432"},
		{"a name of the Compose file", []fact{{Kind: "url", Value: "postgres://db:5432", SeenIn: "a"}}, ""},
		{"the writer's own machine", []fact{{Kind: "url", Value: "postgres://127.0.0.1:5432", SeenIn: "a"}}, ""},
		{"only the scheme", []fact{{Kind: "url", Value: "postgres://", SeenIn: "a"}}, ""},
		{"two hosts", []fact{{Kind: "url", Value: "postgres://a.example.org", SeenIn: "a"}, {Kind: "url", Value: "postgres://b.example.org", SeenIn: "b"}}, ""},
		{"the same host twice", []fact{{Kind: "url", Value: "postgres://a.example.org", SeenIn: "a"}, {Kind: "url", Value: "postgres://a.example.org:5432", SeenIn: "b"}}, "a.example.org:5432"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := r.suggestions(input{repositories: []repository{{Name: "shop", Facts: tc.facts}}})
			require.Len(t, got, 1)
			assert.Equal(t, tc.want, got[0].Address)
		})
	}

	marmot := []fact{{Kind: "image", Value: "ghcr.io/marmotdata/marmot", SeenIn: "compose.yaml"}, {Kind: "image", Value: "postgres", SeenIn: "compose.yaml"}}
	assert.Empty(t, r.suggestions(input{repositories: []repository{{Name: "marmot", Facts: marmot}}}), "the database Marmot keeps its catalog in is no source")
}

func TestWhatTheFilesOfSeveralRepositoriesSay(t *testing.T) {
	r := newEnv(t).suggest.known
	offer := func(repositories ...repository) Suggestion {
		t.Helper()
		got := r.suggestions(input{repositories: repositories})
		require.Len(t, got, 1)
		return got[0]
	}
	names := func(name, kind, value string) repository {
		return repository{Name: name, Facts: []fact{{Kind: kind, Value: value, SeenIn: "f"}}}
	}
	got := offer(names("a", "url", "snowflake://acme-prod"), names("b", "terraform_provider", "snowflake"), names("c", "adapter", "snowflake"))
	assert.Equal(t, "acme-prod", got.Address)
	assert.Zero(t, got.Seen.Others, "the others do not name this account")
	got = offer(names("a", "url", "snowflake://acme-prod"), names("b", "url", "snowflake://acme-prod"), names("c", "adapter", "snowflake"))
	assert.Equal(t, 1, got.Seen.Others)
	got = offer(names("a", "adapter", "snowflake"), names("b", "terraform_provider", "snowflake"))
	assert.Equal(t, 1, got.Seen.Others)

	for _, value := range []string{"postgres://localhost.localdomain", "postgres://127.1", "postgres://0x7f.0.0.1", "postgres://127.0.0.1.", "postgres://gateway.docker.internal", "postgres://kubernetes.docker.internal", "postgres://db.default.svc", "postgres://db.default.svc.cluster.local", "snowflake://localhost", "snowflake://10.0.0.1", "snowflake://snowflake.localhost.localstack.cloud", "clickhouse://ch.acme.io:8443", "clickhouse://ch.acme.io:8123"} {
		assert.Empty(t, offer(names("a", "url", value)).Address, value)
	}
	assert.Equal(t, "db.eu-west-1.compute.internal:5432", offer(names("a", "url", "postgres://db.eu-west-1.compute.internal")).Address)
	assert.Equal(t, "mysql", offer(names("a", "url", "mysql2://")).PluginID)

	override := repository{Name: "marmot", Facts: []fact{{Kind: "image", Value: "marmotdata/marmot", SeenIn: "deploy/compose.yaml"}, {Kind: "image", Value: "postgres", SeenIn: "deploy/compose.override.yaml"}}}
	assert.Empty(t, r.suggestions(input{repositories: []repository{override}}))
}

// Whoever writes to a repository may write anything, and an old or altered plugin may send it on.
func TestOnlyPlainFactsAreKept(t *testing.T) {
	e := newEnv(t)
	odd := holds("odd", [3]string{"image", "mysql", "c\u0007.yaml"}, [3]string{"image", "mysql", strings.Repeat("p/", 200) + "c.yaml"}, [3]string{"url", "snowflake://<script>", "f"})
	odd.Metadata["source_clues"] = append(odd.Metadata["source_clues"].([]any), "text", map[string]any{"kind": "image", "value": 5}, map[string]any{"kind": "image", "value": "redis", "seen_in": "compose.yaml"})
	e.read("code", e.connect("code", "github", map[string]any{}), odd)
	e.eventually("redis ")
}

// The container that was ignored may stop, and a file that names one like it is no news.
func TestAnIgnoredContainerDoesNotComeBackThroughAFile(t *testing.T) {
	e := newEnv(t)
	docker := e.connect("containers", "docker", map[string]any{"host": "/var/run/docker.sock"})
	owner := "schedule:" + docker.ID
	e.scan("containers", owner, plugin.StatusCompleted, ran("shop-db", "postgres:17", port("5432:5432/tcp")))
	e.eventually("postgresql localhost:5432")
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))
	e.read("code", e.connect("code", "github", map[string]any{}), holds("shop", [3]string{"image", "postgres", "compose.yaml"}))
	e.scan("containers", owner, plugin.StatusCompleted, ran("cache", "redis:8", port("6379:6379/tcp")))
	e.eventually("redis localhost:6379")
	require.NoError(t, e.suggest.Restore(t.Context(), all[0].ID, false))
	assert.Equal(t, []string{"postgresql ", "redis localhost:6379"}, func() []string { l := e.list(); slices.Sort(l); return l }())
}
