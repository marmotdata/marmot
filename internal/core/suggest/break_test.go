package suggest

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func (e *env) dockerAt(name, endpoint string) *runs.Schedule {
	return e.connect(name, "docker", map[string]any{"host": endpoint})
}

// A pipeline that is pointed at another Docker host says nothing of the new one until it has run there.
func TestAMovedPipelineOffersNothingItHasNotSeen(t *testing.T) {
	for _, tc := range []struct {
		what, plugin string
		config       map[string]any
	}{
		{"to another Docker host", "docker", map[string]any{"host": "tcp://vps.example.com:2376"}},
		{"to another plugin", "mysql", map[string]any{"host": "db.example.com", "port": 3306}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			e := newEnv(t)
			docker := e.dockerAt("containers", "tcp://nas.example.com:2376")
			runOnce(t, e, docker, []runs.CreateAssetInput{ran("shop-db", "postgres:17", port("5432:5432/tcp"))})
			require.Equal(t, []string{"postgresql nas.example.com:5432"}, e.list())
			_, err := e.schedules.UpdateSchedule(t.Context(), docker.ID, docker.Name, tc.plugin, tc.config, "", true, false, false)
			require.NoError(t, err)
			for _, at := range e.list() {
				assert.Contains(t, at, "nas.example.com", "nothing was ever seen there")
			}
		})
	}
}

// A connected database is not offered again under another address of the same machine or its own.
func TestAConnectedDatabaseIsNotOfferedAgain(t *testing.T) {
	own := map[string]any{"ports": []any{"5433:5432/tcp"}, "networks": []any{"bridge"}}
	for _, tc := range []struct{ what, host, at string }{
		{"the machine's address on a private network", "192.168.1.20", "5433"},
		{"Docker's gateway", "172.17.0.1", "5433"},
		{"the machine's name in another case and domain", "NAS.local", "5433"},
		{"the machine's Tailscale address", "100.101.102.103", "5433"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			e := newEnv(t)
			docker := e.dockerAt("containers", "/var/run/docker.sock")
			runOnce(t, e, docker, []runs.CreateAssetInput{ran("shop-db", "postgres:17", own)})
			require.Len(t, e.list(), 1)
			e.connect("shop", "postgresql", map[string]any{"host": tc.host, "port": tc.at})
			assert.Empty(t, e.list())
		})
	}
	// The settings of a community plugin are read as well.
	e := newEnv(t)
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), []runs.CreateAssetInput{ran("shop-db", "postgres:17", own)})
	e.connect("shop", "alice/pg", map[string]any{"host": "localhost", "port": 5433})
	assert.Empty(t, e.list())
}

// Swarm gives a service's container a new name each time it starts one, and what was ignored is the service.
func TestAnIgnoredSwarmServiceStaysIgnored(t *testing.T) {
	e := newEnv(t)
	docker := e.dockerAt("containers", "/var/run/docker.sock")
	task := func(id string) runs.CreateAssetInput {
		return ran("shop_db.1."+id, "postgres:17", map[string]any{"ports": []any{"5432:5432/tcp"}, "label_names": []any{"com.docker.swarm.service.name", "com.docker.swarm.task.id"}})
	}
	runOnce(t, e, docker, []runs.CreateAssetInput{task("k8q3v0n7x1c5t9r2w4y6z8a0b")})
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))
	require.Empty(t, e.list())
	runOnce(t, e, docker, []runs.CreateAssetInput{task("m2n4b6v8c0x1z3a5s7d9f1g3h")})
	assert.Empty(t, e.list(), "the service was updated and is the same one")
}

// An address inside Docker, Marmot's own database's too, could be any container's, and hiding every database for it would end the offers for good.
func TestAnAddressInsideDockerHidesNothing(t *testing.T) {
	e := newEnv(t)
	manifest, err := install.CoreManifest()
	require.NoError(t, err)
	e.suggest = NewService(e.db, manifest, Here{Databases: []string{"172.17.0.19:5432"}})
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), []runs.CreateAssetInput{ran("shop-db", "postgres:17", port("5432:5432/tcp")), ran("orders", "postgres:17", port("5433:5432/tcp"))})
	e.connect("shop", "postgresql", map[string]any{"host": "172.18.0.4", "port": 5432})
	assert.Contains(t, e.list(), "postgresql localhost:5433")
}

func TestIgnoredStaysThroughRenamesAndASecondPipeline(t *testing.T) {
	e := newEnv(t)
	db := ran("shop-db", "postgres:17", port("5432:5432/tcp"))
	docker := e.dockerAt("containers", "/var/run/docker.sock")
	runOnce(t, e, docker, []runs.CreateAssetInput{db})
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.NoError(t, e.suggest.Ignore(t.Context(), all[0].ID, "alice", false))

	renamed, err := e.schedules.UpdateSchedule(t.Context(), docker.ID, "home", "docker", docker.Config, "", true, false, false)
	require.NoError(t, err)
	runOnce(t, e, renamed, []runs.CreateAssetInput{db})
	assert.Empty(t, e.list())
	runOnce(t, e, e.dockerAt("second", "tcp://localhost:2375"), []runs.CreateAssetInput{db})
	assert.Empty(t, e.list())
	require.NoError(t, e.schedules.DeleteSchedule(t.Context(), docker.ID))
	assert.Empty(t, e.list())
}

func TestNothingStaleAfterRenameAndDelete(t *testing.T) {
	e := newEnv(t)
	db, cache := ran("shop-db", "postgres:17", port("5432:5432/tcp")), ran("cache", "redis:8", port("6379:6379/tcp"))
	docker := e.dockerAt("containers", "/var/run/docker.sock")
	runOnce(t, e, docker, []runs.CreateAssetInput{db, cache})
	require.Len(t, e.list(), 2)
	renamed, err := e.schedules.UpdateSchedule(t.Context(), docker.ID, "home", "docker", docker.Config, "", true, false, false)
	require.NoError(t, err)
	assert.Len(t, e.list(), 2)
	runOnce(t, e, renamed, []runs.CreateAssetInput{cache})
	assert.Equal(t, []string{"redis localhost:6379"}, e.list(), "the container that went is gone though the pipeline had another name when it saw it")
	require.NoError(t, e.schedules.DeleteSchedule(t.Context(), docker.ID))
	assert.Empty(t, e.list())
}

func TestRunsThatEndAtOnce(t *testing.T) {
	e := newEnv(t)
	db := ran("shop-db", "postgres:17", port("5432:5432/tcp"))
	one, two := e.dockerAt("one", "/var/run/docker.sock"), e.dockerAt("two", "/var/run/docker.sock")
	runOnce(t, e, one, []runs.CreateAssetInput{db})
	runOnce(t, e, two, []runs.CreateAssetInput{db})
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := range 40 {
		s := []*runs.Schedule{one, two}[i%2]
		wg.Go(func() {
			errs <- e.suggest.refresh(context.Background(), &plugin.Run{Status: plugin.StatusCompleted, Owner: "schedule:" + s.ID, PipelineName: s.Name, SourceName: "docker"})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"postgresql localhost:5432"}, e.list())
	var n int
	require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM source_clues`).Scan(&n))
	assert.Equal(t, 2, n)
}

// What Docker would never say and an endpoint that is not Docker could.
func TestMetadataMadeToHurt(t *testing.T) {
	e := newEnv(t)
	docker := e.dockerAt("containers", "/var/run/docker.sock")
	odd := []runs.CreateAssetInput{ran("good", "postgres:17", port("5432:5432/tcp"))}
	for i, p := range []any{"99999:5432/tcp", "-1:5432/tcp", "0:5432/tcp", ":5432/tcp", "5432/tcp", "a:b/tcp", "[::1:5432:5432/tcp", "random:5432/tcp", "5432:5432/udp", "::::", "", "5432:5432:5432/tcp", "evil.example.com:80:5432/tcp", nil, 7, map[string]any{}} {
		odd = append(odd, ran(fmt.Sprintf("odd-%d", i), "postgres:17", map[string]any{"ports": []any{p}}))
	}
	odd = append(odd,
		ran("long", "postgres:17", map[string]any{"ports": []any{"6000:5432/tcp"}, "environment_names": []any{strings.Repeat("A", 1<<20)}}),
		ran("<img src=x onerror=alert(1)>", "postgres:17", port("6001:5432/tcp")),
		ran("line\nbreak\u202e", "postgres:17", port("6002:5432/tcp")),
		ran("image", strings.Repeat("a/", 50000)+"postgres", port("6003:5432/tcp")),
		ran("numbers", "postgres:17", map[string]any{"ports": 5432, "image": 7}),
	)
	runOnce(t, e, docker, odd)
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	names := []string{}
	for _, s := range all {
		names = append(names, s.Seen.Name)
		host, port, err := net.SplitHostPort(s.Address)
		require.NoError(t, err)
		assert.Equal(t, "localhost", host, s.Seen.Name)
		n, err := net.LookupPort("tcp", port)
		assert.NoError(t, err, "%s at %s", s.Seen.Name, s.Address)
		assert.Positive(t, n, "%s at %s", s.Seen.Name, s.Address)
	}
	assert.Subset(t, names, []string{"good", "long", "<img src=x onerror=alert(1)>", "line\nbreak\u202e", "image"}, "one bad container costs no other")
}

func TestTwoThousandContainersAndTwoHundredPipelines(t *testing.T) {
	e := newEnv(t)
	docker := e.dockerAt("containers", "/var/run/docker.sock")
	var found []runs.CreateAssetInput
	for i := range 2000 {
		found = append(found, ran(fmt.Sprintf("db-%d", i), "postgres:17", map[string]any{"ports": []any{fmt.Sprintf("%d:5432/tcp", 10000+i)}, "environment_names": []any{"PATH", "PGDATA", "PG_MAJOR", "PG_VERSION"}, "networks": []any{"bridge"}}))
	}
	runOnce(t, e, docker, found)
	for i := range 200 {
		e.connect(fmt.Sprintf("p%d", i), "postgresql", map[string]any{"host": "localhost", "port": 10000 + i})
	}
	started := time.Now()
	require.NoError(t, e.suggest.refresh(t.Context(), &plugin.Run{Status: plugin.StatusCompleted, Owner: "schedule:" + docker.ID, PipelineName: "containers", SourceName: "docker"}))
	t.Logf("reading the clues again took %s", time.Since(started))
	var slowest time.Duration
	for range 5 {
		started = time.Now()
		all, err := e.suggest.List(t.Context())
		require.NoError(t, err)
		require.Len(t, all, 1800)
		slowest = max(slowest, time.Since(started))
	}
	t.Logf("List took %s at most", slowest)
	assert.Less(t, slowest, time.Second)
}

// Nothing in a declaration but the plugin and the names of its settings gets into an offer, and what could carry more is refused.
func TestADeclarationCarriesNothing(t *testing.T) {
	const good = `"plugin":"redis","images":["redis"],"port":6379`
	for _, bad := range []string{
		`{` + good + `,"settings":{"host":"host","port":"port"},"address":"evil.example:1"}`,
		`{` + good + `,"settings":{"host":"host","port":"port","value":"x"}}`,
		`{` + good + `,"settings":{"host":"evil.example","port":"port"}}`,
		`{` + good + `,"settings":{"host":"host=evil","port":"port"}}`,
		`{` + good + `,"settings":{"host":"password","port":"port"}}`,
		`{` + good + `,"settings":{"host":"host","port":"api_key"}}`,
		`{` + good + `,"settings":{"host":"Password","port":"port"}}`,
		`{` + good + `,"settings":{"url":"url","host":"host"}}`,
		`{` + good + `,"settings":{"host":{"name":"host"},"port":"port"}}`,
		`{"plugin":"redis","images":["evil.example/redis"],"port":6379,"settings":{"host":"host","port":"port"}}`,
		`{"plugin":"redis","images":["redis:7"],"port":6379,"settings":{"host":"host","port":"port"}}`,
		`{"plugin":"redis","images":["*"],"port":6379,"settings":{"host":"host","port":"port"}}`,
		`{"plugin":"redis","images":[""],"port":6379,"settings":{"host":"host","port":"port"}}`,
		`{"plugin":"redis","schemes":["http://evil.example"]}`,
		`{"plugin":"postgresql","images":["redis"],"port":6379,"settings":{"host":"host","port":"port"}}`,
		`{` + good + `,"settings":{"host":"host","port":"port"}}{"plugin":"redis"}`,
		`{` + good + `,"settings":{"host":"host","port":"port"},"environment":["REDIS=secret"]}`,
	} {
		_, err := recognise.Parse("redis", []byte(bad))
		assert.Error(t, err, bad)
	}
	for _, id := range []string{"alice/redis", "Redis", "redis ", "", "../redis"} {
		_, err := recognise.Parse(id, []byte(strings.Replace(`{`+good+`,"settings":{"host":"host","port":"port"}}`, `"plugin":"redis"`, `"plugin":"`+id+`"`, 1)))
		assert.Error(t, err, "%q is no core plugin", id)
	}
	// A pin of a community plugin is left out with its declaration.
	m := &install.Manifest{Plugins: map[string]install.ManifestPlugin{"alice/redis": {Recognises: &recognise.Declaration{Plugin: "alice/redis", Images: []string{"redis"}, Port: 6379, Settings: recognise.Settings{Host: "host", Port: "port"}}}}}
	assert.Empty(t, m.Declarations())
	core, err := install.CoreManifest()
	require.NoError(t, err)
	for id, pin := range core.Plugins {
		if pin.Recognises != nil {
			assert.NotContains(t, id, "/")
		}
	}
}

// The official image speaks plain text and the plugin starts with TLS. The offer says nothing of that, the test of the connection does, and the password goes nowhere until a person has turned TLS off.
func TestAnOfferedRedisIsSpokenToAsItSpeaks(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	var mu sync.Mutex
	var heard bytes.Buffer
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				b := make([]byte, 4096)
				for {
					n, err := conn.Read(b)
					if err != nil {
						return
					}
					mu.Lock()
					heard.Write(b[:n])
					mu.Unlock()
					if bytes.HasPrefix(b[:n], []byte("PING")) {
						_, _ = conn.Write([]byte("-NOAUTH Authentication required.\r\n"))
					}
				}
			}()
		}
	}()
	e := newEnv(t)
	runOnce(t, e, e.dockerAt("containers", "/var/run/docker.sock"), []runs.CreateAssetInput{ran("cache", "redis:8", port(fmt.Sprintf("%d:6379/tcp", listener.Addr().(*net.TCPAddr).Port)))})
	all, err := e.suggest.List(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.NotContains(t, all[0].Config, "tls")

	source := builtPlugin(t, "redis")
	entry, err := plugin.GetRegistry().Get("redis")
	require.NoError(t, err)
	config := plugin.RawPluginConfig{"password": "canary-value"}
	for k, v := range all[0].Config {
		config[k] = v
	}
	config, err = source.Validate(config)
	require.NoError(t, err)
	result := runs.TestConnection(t.Context(), pluginsdk.Meta{}, source, config, 0)
	require.False(t, result.Succeeded)
	assert.Equal(t, &runs.LessSafeSetting{Reason: "plaintext", Setting: "tls", Value: false}, runs.FindLessSafeSetting(result.Error, entry.Meta.ConfigSpec, config), result.Error)
	mu.Lock()
	defer mu.Unlock()
	assert.NotContains(t, heard.String(), "canary-value")
}

// A real PostgreSQL that speaks no TLS, asked for it, names the choice that lets the test go on, and with it the plugin connects.
func TestAPostgresWithoutTLSIsConnectedToOnceTLSIsOff(t *testing.T) {
	to := pgtest.TempDB(t).Config().ConnConfig
	if to.TLSConfig != nil {
		t.Skip("the test server speaks TLS")
	}
	source := builtPlugin(t, "postgresql")
	entry, err := plugin.GetRegistry().Get("postgresql")
	require.NoError(t, err)
	try := func(mode string) (*runs.ConnectionTestResult, *runs.LessSafeSetting) {
		config, err := source.Validate(plugin.RawPluginConfig{"host": to.Host, "port": int(to.Port), "user": to.User, "password": to.Password, "ssl_mode": mode})
		require.NoError(t, err)
		// A test reads every database of the server, and one shared with other tests can hold many. How long that takes is not what is asked here.
		result := runs.TestConnection(t.Context(), pluginsdk.Meta{}, source, config, runs.MaxConnectionTestTimeout)
		return result, runs.FindLessSafeSetting(result.Error, entry.Meta.ConfigSpec, config)
	}
	for _, mode := range []string{"require", "verify-full"} {
		result, change := try(mode)
		require.False(t, result.Succeeded)
		require.Equal(t, &runs.LessSafeSetting{Reason: "plaintext", Setting: "ssl_mode", Value: "disable"}, change, result.Error)
	}
	result, change := try("disable")
	assert.True(t, result.Succeeded, "%s (timed out: %t)", result.Error, result.TimedOut)
	assert.Nil(t, change)
}

// A PostgreSQL whose certificate nobody vouches for does speak TLS, so nothing offers to turn it off.
func TestAPostgresWithAnUnknownCertificateKeepsTLS(t *testing.T) {
	shown := httptest.NewUnstartedServer(nil)
	shown.StartTLS()
	t.Cleanup(shown.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				// The eight bytes with which a client asks for TLS, and the S that says yes.
				if _, err := io.ReadFull(conn, make([]byte, 8)); err == nil {
					_, _ = conn.Write([]byte("S"))
					_ = tls.Server(conn, &tls.Config{Certificates: shown.TLS.Certificates}).Handshake()
				}
			}()
		}
	}()
	source := builtPlugin(t, "postgresql")
	entry, err := plugin.GetRegistry().Get("postgresql")
	require.NoError(t, err)
	config, err := source.Validate(plugin.RawPluginConfig{"host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port, "user": "marmot", "ssl_mode": "verify-full"})
	require.NoError(t, err)
	result := runs.TestConnection(t.Context(), pluginsdk.Meta{}, source, config, 0)
	require.False(t, result.Succeeded)
	assert.Contains(t, result.Error, "x509: certificate signed by unknown authority")
	assert.Nil(t, runs.FindLessSafeSetting(result.Error, entry.Meta.ConfigSpec, config))
}
