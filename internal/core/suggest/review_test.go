package suggest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin/install"
)

// Whoever may start a container may name it, and a name that is an address of its own would send the password there.
func TestANameThatIsAnAddressIsNotOfferedAsOne(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"db:5432"}, Contained: true}
	app := map[string]any{"networks": []any{"app"}}
	found := []runs.CreateAssetInput{ran("marmot", "ghcr.io/marmotdata/marmot:latest", app), ran("shop-db", "postgres:17", app)}
	for _, name := range []string{"10.9.8.7", "db.example.com", "localhost", "2130706433", "0x7f000001"} {
		found = append(found, ran(name, "postgres:17", app))
	}
	found = append(found, ran("pg.published", "postgres:17", map[string]any{"networks": []any{"app"}, "ports": []any{"5433:5432/tcp"}}))
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), found)
	assert.ElementsMatch(t, []string{"postgresql shop-db:5432", "postgresql host.docker.internal:5433"}, e.list())
}

// A broker sends its clients on to the address it was given, most often localhost, where a Marmot in a container finds nothing.
func TestKafkaIsNotOfferedToAMarmotInAContainer(t *testing.T) {
	seen := on("nas", container{Name: "kafka", Image: "apache/kafka", Ports: []string{"9092:9092/tcp"}}, container{Name: "mq", Image: "rabbitmq:4-management", Ports: []string{"15672:15672/tcp"}})
	for _, tc := range []struct {
		endpoint  string
		contained bool
		want      []string
	}{
		{"/var/run/docker.sock", false, []string{"kafka localhost:9092", "rabbitmq localhost:15672"}},
		{"/var/run/docker.sock", true, []string{"rabbitmq host.docker.internal:15672"}},
		{"tcp://data.corp.example:2376", true, []string{"rabbitmq data.corp.example:15672"}},
	} {
		in := input{seen: seen, pipelines: []pipeline{dockerAt(tc.endpoint)}, contained: tc.contained}
		assert.ElementsMatch(t, tc.want, offered(in, t), "%s, in a container %v", tc.endpoint, tc.contained)
	}
}

// Machines are often called the same. What is said of a container on one is not said of the other's.
func TestTwoMachinesOfOneNameShareNoOffer(t *testing.T) {
	e := newEnv(t)
	db := ran("shop-db", "postgres:17", port("5432:5432/tcp"))
	runOnce(t, e, e.dockerAt("a", "tcp://alpha.example.com:2376"), []runs.CreateAssetInput{db})
	runOnce(t, e, e.dockerAt("b", "tcp://beta.example.com:2376"), []runs.CreateAssetInput{db})
	runOnce(t, e, e.dockerAt("b again", "tcp://Beta.example.com:2375"), []runs.CreateAssetInput{db})
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.NotEqual(t, all[0].ID, all[1].ID)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))
	assert.Equal(t, []string{"postgresql " + all[1].Address}, e.list())
}

func TestAnOfferNamesAnImageThatIsNotTheMakers(t *testing.T) {
	manifest, err := install.CoreManifest()
	require.NoError(t, err)
	for image, plugin := range map[string]string{
		"postgres:17": "postgresql", "docker.io/library/postgres:17": "postgresql", "postgres@sha256:aa": "postgresql", "pgvector/pgvector:pg17": "postgresql",
		"metabase/metabase:v0.52": "metabase", "apache/superset": "superset", "mcr.microsoft.com/mssql/server:2022-latest": "mssql", "clickhouse/clickhouse-server:25": "clickhouse",
	} {
		assert.True(t, isOfficial(image, manifest.Declarations()[plugin]), image)
	}
	for _, image := range []string{"registry.example.com/postgres:17", "evil/postgres", "localhost:5000/postgres", "docker.io/evil/postgres", "library.example.com/postgres", "shop-db:3", "redis/postgres/postgres"} {
		assert.False(t, isOfficial(image, manifest.Declarations()["postgresql"]), image)
	}

	e := newEnv(t)
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), []runs.CreateAssetInput{ran("shop-db", "postgres:17", port("5432:5432/tcp")), ran("other-db", "evil/postgres:17", port("5433:5432/tcp"))})
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []string{"evil/postgres:17", ""}, []string{all[0].Seen.Image, all[1].Seen.Image})
}

func TestOldCluesOfferNothingAndWhatIsIgnoredStays(t *testing.T) {
	e := newEnv(t)
	docker := e.dockerAt("containers", "/var/run/docker.sock")
	found := []runs.CreateAssetInput{ran("shop-db", "postgres:17", port("5432:5432/tcp")), ran("cache", "redis:8", port("6379:6379/tcp"))}
	runOnce(t, e, docker, found)
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))
	age := func(by string) {
		_, err := e.db.Exec(t.Context(), `UPDATE source_clues SET created_at = created_at - $1::interval`, by)
		require.NoError(t, err)
	}
	age("29 days")
	assert.Equal(t, []string{"redis localhost:6379"}, e.list())
	age("2 days")
	assert.Empty(t, e.list())
	runOnce(t, e, docker, found)
	assert.Equal(t, []string{"redis localhost:6379"}, e.list(), "a new run makes them new, and what was ignored stays so")
}

// A big machine and many connected sources, the worst of which share one port, take no time that anyone notices.
func TestTenThousandContainersAreQuick(t *testing.T) {
	manifest, err := install.CoreManifest()
	require.NoError(t, err)
	r := recogniser{manifest: manifest, declarations: manifest.Declarations()}
	in := input{pipelines: []pipeline{{schedule: "s", plugin: "docker", config: map[string]any{"host": "/var/run/docker.sock"}}}, contained: true, own: []address{{"db", 5432}}}
	for i := range 10_000 {
		c := container{Name: fmt.Sprintf("db-%d", i), Host: "nas", Image: "postgres:17", Project: "p", Service: fmt.Sprintf("s%d", i), Networks: []string{"app"}, Ports: []string{fmt.Sprintf("%d:5432/tcp", i+10_000)}}
		if i%10 == 0 {
			c.Image = "ghcr.io/marmotdata/marmot:latest"
		}
		in.seen = append(in.seen, sighting{container: c, schedule: "s"})
	}
	for i := range 5_000 {
		in.pipelines = append(in.pipelines, pipeline{plugin: "postgresql", config: map[string]any{"host": fmt.Sprintf("db%d.example.com", i), "port": 5432}})
	}
	for i := range in.seen {
		in.seen[i].Addresses = []string{fmt.Sprintf("172.18.%d.%d", i/250+1, i%250+1)}
	}
	for name, own := range map[string]address{"a server that does not say where it answers": {"db", 5432}, "by its service": {"db", 5432}, "by an alias": {"pg", 5432}, "behind a pooler on this machine": {"127.0.0.1", 6432}, "behind a pooler by its service": {"s7", 6432}} {
		t.Run(name, func(t *testing.T) {
			in.own, in.ownDatabase = []address{own}, says("172.18.0.250", own.port == postgresPort)
			if strings.HasPrefix(name, "a server") {
				in.ownDatabase = ownDatabase{}
			}
			start := time.Now()
			out := r.suggestions(in)
			t.Log(len(out), time.Since(start))
			assert.Less(t, time.Since(start), time.Second)
		})
	}
}
