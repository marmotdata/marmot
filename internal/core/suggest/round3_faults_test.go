package suggest

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/runs"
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
