package suggest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
)

func in(project, service, published string, networks ...any) map[string]any {
	out := map[string]any{"compose_project": project, "compose_service": service, "networks": networks}
	if published != "" {
		out["ports"] = []any{published + "/tcp"}
	}
	return out
}

// A Metabase for each of two customers in one Compose file are two sources, and dealing with one says nothing of the other.
func TestTwoOfOneImageInAProjectAreTwoSources(t *testing.T) {
	start := func(t *testing.T) *env {
		e := newEnv(t)
		runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), []runs.CreateAssetInput{
			ran("bi-metabase-prod-1", "metabase/metabase:v0.55", in("bi", "metabase-prod", "3000:3000", "bi_default")),
			ran("bi-metabase-staging-1", "metabase/metabase:v0.55", in("bi", "metabase-staging", "3001:3000", "bi_default")),
		})
		return e
	}
	t.Run("both are offered", func(t *testing.T) {
		assert.ElementsMatch(t, []string{"metabase localhost:3000", "metabase localhost:3001"}, start(t).list())
	})
	t.Run("ignoring what is offered leaves the other", func(t *testing.T) {
		e := start(t)
		all, err := e.suggest.List(t.Context())
		require.NoError(t, err)
		require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))
		assert.Len(t, e.list(), 1)
	})
	t.Run("connecting staging leaves production", func(t *testing.T) {
		e := start(t)
		e.connect("staging", "metabase", map[string]any{"host": "http://localhost:3001"})
		assert.Equal(t, []string{"metabase localhost:3000"}, e.list())
	})
}

// One database of an application beside Marmot's own, from the same official image, in one Compose file.
func TestMarmotsOwnDatabaseDoesNotSilenceTheOnlyOther(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"marmot-db:5432"}, Contained: true}
	runOnce(t, e, e.dockerAt("containers", "tcp://docker-proxy:2375"), []runs.CreateAssetInput{
		ran("shop-marmot-1", "ghcr.io/marmotdata/marmot:latest", in("shop", "marmot", "", "shop_default")),
		ran("shop-docker-proxy-1", "ghcr.io/marmotdata/marmot:latest", in("shop", "docker-proxy", "", "shop_default")),
		ran("shop-marmot-db-1", "postgres:16", in("shop", "marmot-db", "", "shop_default")),
		ran("shop-db-1", "postgres:16", in("shop", "db", "", "shop_default")),
	})
	assert.Equal(t, []string{"postgresql shop-db-1:5432"}, e.list())
}

// A database at a private address may be this machine's under another name, which leaves the one container on that port in doubt and no other.
func TestAPrivateAddressSilencesOneContainerAtMost(t *testing.T) {
	here := []runs.CreateAssetInput{
		ran("one", "postgres:17", port("5432:5432/tcp")),
		ran("two", "postgres:17", port("5433:5432/tcp")),
		ran("three", "postgres:17", port("5434:5432/tcp")),
	}
	others := []string{"postgresql localhost:5433", "postgresql localhost:5434"}
	for _, tc := range []struct{ what, host string }{
		{"in AWS's default network, 172.31.0.0/16", "172.31.5.10"},
		{"in a company's 10.0.0.0/8", "10.20.0.7"},
		{"on Tailscale", "100.101.102.103"},
	} {
		t.Run("connected "+tc.what, func(t *testing.T) {
			e := newEnv(t)
			runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), here)
			e.connect("warehouse", "postgresql", map[string]any{"host": tc.host, "port": 5432})
			assert.ElementsMatch(t, others, e.list())
		})
		t.Run("Marmot's own "+tc.what, func(t *testing.T) {
			e := newEnv(t)
			e.suggest.here = Here{Databases: []string{tc.host + ":5432"}}
			runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), here)
			assert.ElementsMatch(t, others, e.list())
		})
	}
}

// In a Swarm the filter's container is called after its service, so the endpoint docker-proxy is no other machine.
func TestASwarmWithTheFilterIsThisMachine(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"db:5432"}, Contained: true}
	task := func(name, image string, ports []any, networks ...any) runs.CreateAssetInput {
		return ran(name, image, map[string]any{"ports": ports, "networks": networks, "label_names": []any{"com.docker.swarm.service.name", "com.docker.swarm.task.id"}})
	}
	runOnce(t, e, e.dockerAt("containers", "tcp://docker-proxy:2375"), []runs.CreateAssetInput{
		task("marmot_marmot.1.a1s2d3f4g5h6j7k8l9z0x1c2v", "ghcr.io/marmotdata/marmot:latest", nil, "marmot_default"),
		task("marmot_db.1.b2n3m4q5w6e7r8t9y0u1i2o3p", "postgres:16", []any{"5432:5432/tcp"}, "marmot_default"),
		task("marmot_docker-proxy.1.c3v4b5n6m7a8s9d0f1g2h3j4k", "ghcr.io/marmotdata/marmot:latest", nil, "marmot_default"),
		task("shop_cache.1.f6g7h8j9k0l1z2x3c4v5b6n7m", "redis:7", []any{"6379:6379/tcp"}, "shop_default"),
	})
	assert.Equal(t, []string{"redis host.docker.internal:6379"}, e.list(), "docker-proxy is the filter and passes no database on, and marmot_db is Marmot's own")
}

// A service that runs once on every node has no number in its container's name.
func TestAnIgnoredGlobalSwarmServiceStaysIgnored(t *testing.T) {
	e := newEnv(t)
	docker := e.dockerAt("containers", "/var/run/docker.sock")
	const node = "x1c5t9r2w4y6z8a0bk8q3v0n7"
	runOnce(t, e, docker, []runs.CreateAssetInput{ran("cache_redis."+node+".k8q3v0n7x1c5t9r2w4y6z8a0b", "redis:7", port("6379:6379/tcp"))})
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))
	runOnce(t, e, docker, []runs.CreateAssetInput{ran("cache_redis."+node+".m2n4b6v8c0x1z3a5s7d9f1g3h", "redis:7", port("6379:6379/tcp"))})
	assert.Empty(t, e.list())
}

// Marmot is in a container of its own network, and only the filter is on the machine's.
func TestAFilterOnTheHostsNetworkIsNotMarmot(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"postgres:5432"}, Contained: true}
	runOnce(t, e, e.dockerAt("containers", "tcp://host.docker.internal:2375"), []runs.CreateAssetInput{
		ran("marmot-marmot-1", "ghcr.io/marmotdata/marmot:latest", in("marmot", "marmot", "", "marmot_default")),
		ran("docker-proxy", "ghcr.io/marmotdata/marmot:latest", map[string]any{"networks": []any{"host"}}),
		ran("shop-db", "postgres:17", port("5432:5432/tcp")),
	})
	assert.Equal(t, []string{"postgresql host.docker.internal:5432"}, e.list())
}

// The pipeline is pointed at another host while a run of it still reads the first.
func TestAPipelineMovedDuringARun(t *testing.T) {
	e := newEnv(t)
	docker := e.dockerAt("containers", "tcp://nas.example.com:2376")
	ctx, owner := context.Background(), "schedule:"+docker.ID
	run, err := e.runs.StartRunAs(ctx, docker.Name, "docker", "tester", owner, plugin.RawPluginConfig{"host": "tcp://nas.example.com:2376"})
	require.NoError(t, err)
	// The settings of a plugin that is not loaded are not kept with its runs, and here none is.
	_, err = e.db.Exec(ctx, `UPDATE runs SET config = '{"host": "tcp://nas.example.com:2376"}' WHERE run_id = $1`, run.RunID)
	require.NoError(t, err)
	_, err = e.schedules.UpdateSchedule(ctx, docker.ID, docker.Name, "docker", map[string]any{"host": "tcp://vps.example.com:2376"}, "", true, false, false)
	require.NoError(t, err)
	_, err = e.runs.ProcessEntities(ctx, run.RunID, []runs.CreateAssetInput{ran("shop-db", "postgres:17", port("5432:5432/tcp"))}, nil, nil, nil, nil, docker.Name, "docker")
	require.NoError(t, err)
	run.Status = plugin.StatusCompleted
	require.NoError(t, e.suggest.refresh(ctx, run))
	assert.Empty(t, e.list(), "shop-db was never seen at vps.example.com")
}
