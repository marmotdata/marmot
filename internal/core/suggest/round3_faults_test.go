package suggest

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Two tasks of one Swarm service answer at one address, so there is one thing to connect.
func TestTwoTasksOfOneSwarmServiceAreOneOffer(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"db:5432"}, Contained: true}
	task := func(name, image string, networks ...any) runs.CreateAssetInput {
		return ran(name, image, map[string]any{"networks": networks})
	}
	runOnce(t, e, e.dockerAt("containers", "tcp://docker-proxy:2375"), []runs.CreateAssetInput{
		task("tools_marmot.1.b7n6m5l4k3j2h1g0f9d8s7a6p", "ghcr.io/marmotdata/marmot:latest", "shopnet", "tools_default"),
		task("tools_docker-proxy.1.x1c2v3b4n5m6a7s8d9f0g1h2j", "ghcr.io/marmotdata/marmot:latest", "tools_default"),
		task("shop_cache.1.l9k8j7h6g5f4d3s2a1q0w9e8r", "redis:7.4", "shopnet"),
		task("shop_cache.2.r8e9w0q1a2s3d4f5g6h7j8k9l", "redis:7.4", "shopnet"),
	})
	assert.Equal(t, []string{"redis shop_cache:6379"}, e.list())
}

// Marmot and its published database are on the Docker machine, and the pipeline names that machine by its address on the home network.
func TestMarmotsOwnDatabaseWhenTheEndpointIsTheMachinesAddress(t *testing.T) {
	for _, tc := range []struct {
		what, db  string
		contained bool
	}{
		{"Marmot in a container", "postgres:5432", true},
		{"Marmot on the machine", "localhost:5432", false},
	} {
		t.Run(tc.what, func(t *testing.T) {
			e := newEnv(t)
			e.suggest.here = Here{Databases: []string{tc.db}, Contained: tc.contained}
			if !tc.contained {
				e.suggest.here.Names = []string{"192.168.1.10"}
			}
			found := []runs.CreateAssetInput{ran("marmot-postgres-1", "postgres:16-alpine", in("marmot", "postgres", "5432:5432", "marmot_default"))}
			if tc.contained {
				found = append(found, ran("marmot-marmot-1", "ghcr.io/marmotdata/marmot:latest", in("marmot", "marmot", "8080:8080", "marmot_default")))
			}
			runOnce(t, e, e.dockerAt("containers", "tcp://192.168.1.10:2375"), found)
			assert.Empty(t, e.list())
		})
	}
}

// Marmot runs elsewhere with its database on the Docker machine, which one of the two settings gives by address and the other by name.
func TestMarmotsOwnDatabaseOnARemoteDockerHost(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"10.1.0.4:5432"}, Contained: true}
	runOnce(t, e, e.dockerAt("containers", "tcp://docker01.corp.example:2376"), []runs.CreateAssetInput{ran("marmot-db", "postgres:16", port("5432:5432/tcp"))})
	assert.Empty(t, e.list())
}

// A company builds its own image from Marmot's, for its certificates, so Compose names it after the project.
func TestMarmotsOwnDatabaseBesideAnImageBuiltFromMarmots(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"postgres:5432"}, Contained: true}
	runOnce(t, e, e.dockerAt("containers", "tcp://docker-proxy:2375"), []runs.CreateAssetInput{
		ran("catalog-marmot-1", "catalog-marmot", in("catalog", "marmot", "8080:8080", "catalog_default")),
		ran("catalog-docker-proxy-1", "catalog-marmot", in("catalog", "docker-proxy", "", "catalog_default")),
		ran("catalog-postgres-1", "postgres:16-alpine", in("catalog", "postgres", "5432:5432", "catalog_default")),
	})
	assert.Empty(t, e.list())
}

// Members of one replica set differ by a number only, and what is said once settles it for all. Databases with names of their own stay two.
func TestNumberedDatabasesOfOneProjectAreOneOffer(t *testing.T) {
	e := newEnv(t)
	var found []runs.CreateAssetInput
	for _, c := range [][2]string{{"mongo1", "27017"}, {"mongo2", "27018"}, {"mongo3", "27019"}, {"orders", "27020"}, {"billing", "27021"}} {
		found = append(found, ran(c[0], "mongo:7.0", in("chat", c[0], c[1]+":27017", "chat_default")))
	}
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), found)
	assert.ElementsMatch(t, []string{"mongodb localhost:27017", "mongodb localhost:27020", "mongodb localhost:27021"}, e.list())
	e.connect("chat", "mongodb", map[string]any{"host": "localhost", "port": 27018})
	assert.ElementsMatch(t, []string{"mongodb localhost:27020", "mongodb localhost:27021"}, e.list())
}

// The database says itself in which container it is, and nothing is called after Marmot.
func TestMarmotsOwnDatabaseIsKnownByWhereItAnswers(t *testing.T) {
	db := func(name, published, own string) runs.CreateAssetInput {
		return ran(name, "postgres:17", map[string]any{"ports": []any{published + ":5432/tcp"}, "networks": []any{"apps"}, "addresses": []any{own}})
	}
	for _, tc := range []struct {
		what, endpoint, configured string
		direct                     bool
		want                       []string
	}{
		{"on this machine, through a name only the network knows", "tcp://docker-proxy:2375", "store-alias:5432", true, []string{"postgresql host.docker.internal:5433"}},
		{"on another machine, given by address", "tcp://docker01.corp.example:2376", "10.1.0.4:5432", false, []string{"postgresql docker01.corp.example:5433"}},
		{"on this machine, while the pipeline reads another that gave the same address", "tcp://docker01.corp.example:2376", "store-alias:5432", true, []string{"postgresql docker01.corp.example:5432", "postgresql docker01.corp.example:5433"}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			e := newEnv(t)
			e.suggest.here = Here{Databases: []string{tc.configured}, Contained: true, Database: "catalogue"}
			e.suggest.answers = func(context.Context) (ownDatabase, error) {
				return ownDatabase{answers: address{"172.18.0.2", 5432}, direct: tc.direct}, nil
			}
			found := []runs.CreateAssetInput{db("store", "5432", "172.18.0.2"), db("shop", "5433", "172.18.0.3")}
			if tc.endpoint == "tcp://docker-proxy:2375" {
				found = append(found, ran("docker-proxy", "tecnativa/docker-socket-proxy", map[string]any{"networks": []any{"apps"}}))
			}
			runOnce(t, e, e.dockerAt("containers", tc.endpoint), found)
			assert.ElementsMatch(t, tc.want, e.list())
		})
	}
}

func TestADatabaseSaysWhereItAnswers(t *testing.T) {
	db := pgtest.TempDB(t)
	d, err := whereItAnswers(t.Context(), db)
	require.NoError(t, err)
	assert.NotNil(t, net.ParseIP(d.answers.host))
	assert.Equal(t, 5432, d.answers.port)
	// Reached through a published port, as in this repository's tests, the server's address is another than the one that was dialled.
	if db.Config().ConnConfig.Port != 5432 {
		assert.False(t, d.direct)
	}
}

// Where the address settles nothing, a PostgreSQL that goes by the name of Marmot's database is not offered, and other sources and names are.
func TestAPostgresCalledLikeMarmotsDatabaseIsNotOffered(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"10.1.0.4:6432"}, Database: "catalogue"}
	runOnce(t, e, e.dockerAt("containers", "tcp://docker01.corp.example:2376"), []runs.CreateAssetInput{
		ran("catalogue-db", "postgres:17", port("5432:5432/tcp")),
		ran("marmot-pg", "postgres:17", port("5433:5432/tcp")),
		ran("shop-db", "postgres:17", port("5434:5432/tcp")),
		ran("catalogue-cache", "redis:8", port("6379:6379/tcp")),
	})
	assert.ElementsMatch(t, []string{"postgresql docker01.corp.example:5434", "redis docker01.corp.example:6379"}, e.list())
	e.suggest.here.Database = "postgres"
	assert.Contains(t, e.list(), "postgresql docker01.corp.example:5432")
}

func TestAnIgnoredSourceIsOfferedAgainOnceRestored(t *testing.T) {
	e := newEnv(t)
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), []runs.CreateAssetInput{ran("shop-db", "postgres:17", port("5432:5432/tcp"))})
	offered, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, offered, 1)
	require.NoError(t, e.suggest.Ignore(t.Context(), offered[0].ID, "user:7", false))
	require.Empty(t, e.list())
	require.NoError(t, e.suggest.Restore(t.Context(), offered[0].ID, false))
	assert.Equal(t, []string{"postgresql localhost:5432"}, e.list())
	assert.ErrorIs(t, e.suggest.Restore(t.Context(), offered[0].ID, false), ErrNotFound)
}

// A source that was connected by its container's own address is connected.
func TestAContainersOwnAddressIsThatContainer(t *testing.T) {
	e := newEnv(t)
	db := ran("shop-db", "postgres:17", port("5433:5432/tcp"))
	db.Metadata["addresses"] = []any{"172.18.0.4"}
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), []runs.CreateAssetInput{db})
	require.Len(t, e.list(), 1)
	e.connect("shop", "postgresql", map[string]any{"host": "172.18.0.4", "port": 5432})
	assert.Empty(t, e.list())
}
