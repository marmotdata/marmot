package suggest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/install"
)

func core(t *testing.T) recogniser {
	t.Helper()
	m, err := install.CoreManifest()
	require.NoError(t, err)
	return recogniser{manifest: m, declarations: m.Declarations()}
}

const docker = "docker-pipeline"

func on(_ string, containers ...container) []sighting {
	var out []sighting
	for _, c := range containers {
		if c.Host == "" {
			c.Host = "nas"
		}
		out = append(out, sighting{container: c, schedule: docker})
	}
	return out
}

func dockerAt(endpoint string) pipeline {
	return pipeline{schedule: docker, plugin: "docker", config: map[string]any{"host": endpoint}}
}

// offered lists suggestions as "plugin address".
func offered(in input, t *testing.T) []string {
	t.Helper()
	out := []string{}
	for _, s := range core(t).suggestions(in) {
		out = append(out, s.PluginID+" "+s.Address)
	}
	return out
}

func postgresAt(ports ...string) container {
	return container{Name: "shop-db", Service: "db", Image: "postgres:17", Ports: ports}
}

func TestWhatAContainerIsRecognisedAs(t *testing.T) {
	r := core(t)
	official := []string{"PATH", "GOSU_VERSION", "LANG", "PG_MAJOR", "PG_VERSION", "PGDATA"}
	for name, tc := range map[string]struct {
		image string
		env   []string
		want  string
	}{
		"an official image":                    {"postgres:17-alpine", official, "postgresql"},
		"a mirror":                             {"registry.example.com:5000/base/mysql:8.4", nil, "mysql"},
		"an own image built from the official": {"registry.example.com/shop/orders-store:42", official, "postgresql"},
		"an image known by its ID":             {"sha256:8f1d6c2b4a7e", official, "postgresql"},
		"a TimescaleDB, also a PostgreSQL":     {"timescale/timescaledb:latest-pg17", official, "timescale"},
		"an exporter":                          {"prometheuscommunity/postgres-exporter", []string{"DATA_SOURCE_NAME"}, ""},
		"an app with a database's password":    {"example/shop:1", []string{"POSTGRES_PASSWORD", "POSTGRES_HOST"}, ""},
		"something unknown":                    {"example/warehouse:1", nil, ""},
	} {
		got, _ := r.plugin(container{Image: tc.image, Environment: tc.env})
		assert.Equal(t, tc.want, got, name)
	}
}

func TestWhereMarmotReachesAContainer(t *testing.T) {
	marmot := container{Name: "marmot", Image: "ghcr.io/marmotdata/marmot:0.17", Networks: []string{"marmot_default"}}
	near := postgresAt()
	near.Networks = []string{"marmot_default"}
	desktop := postgresAt("127.0.0.1:5432:5432/tcp")
	desktop.Desktop = true
	onDefaultBridge := postgresAt()
	onDefaultBridge.Networks = []string{"bridge"}
	marmotOnBridge := marmot
	marmotOnBridge.Networks = []string{"bridge"}

	for name, tc := range map[string]struct {
		endpoint  string
		contained bool
		seen      []container
		want      []string
	}{
		"beside Docker":                         {"unix:///var/run/docker.sock", false, []container{postgresAt("5433:5432/tcp")}, []string{"postgresql localhost:5433"}},
		"beside Docker, kept to the machine":    {"unix:///var/run/docker.sock", false, []container{postgresAt("127.0.0.1:5433:5432/tcp")}, []string{"postgresql localhost:5433"}},
		"in a container":                        {"unix:///var/run/docker.sock", true, []container{postgresAt("5433:5432/tcp")}, []string{"postgresql host.docker.internal:5433"}},
		"in a container, kept to the machine":   {"unix:///var/run/docker.sock", true, []container{postgresAt("127.0.0.1:5433:5432/tcp")}, []string{}},
		"in a container of Docker Desktop":      {"unix:///var/run/docker.sock", true, []container{desktop}, []string{"postgresql host.docker.internal:5432"}},
		"through a filter on the same host":     {"tcp://docker-proxy:2375", true, []container{postgresAt("5432:5432/tcp"), {Name: "marmot-docker-proxy-1", Service: "docker-proxy", Image: "ghcr.io/marmotdata/marmot"}}, []string{"postgresql host.docker.internal:5432"}},
		"on another machine":                    {"tcp://nas.example.com:2376", true, []container{postgresAt("5432:5432/tcp")}, []string{"postgresql nas.example.com:5432"}},
		"on another machine, kept to it":        {"tcp://nas.example.com:2376", true, []container{postgresAt("127.0.0.1:5432:5432/tcp")}, []string{}},
		"on one address of the machine":         {"tcp://nas.example.com:2376", true, []container{postgresAt("192.0.2.7:5432:5432/tcp")}, []string{"postgresql 192.0.2.7:5432"}},
		"on IPv6":                               {"tcp://nas.example.com:2376", true, []container{postgresAt("[2001:db8::7]:5432:5432/tcp")}, []string{"postgresql [2001:db8::7]:5432"}},
		"not published":                         {"unix:///var/run/docker.sock", false, []container{postgresAt()}, []string{}},
		"not published, on Marmot's network":    {"unix:///var/run/docker.sock", true, []container{near, marmot}, []string{"postgresql shop-db:5432"}},
		"not published, on the default network": {"unix:///var/run/docker.sock", true, []container{onDefaultBridge, marmotOnBridge}, []string{}},
		"another port published":                {"unix:///var/run/docker.sock", false, []container{postgresAt("8080:80/tcp")}, []string{}},
		"over UDP":                              {"unix:///var/run/docker.sock", false, []container{postgresAt("5432:5432/udp")}, []string{}},
		"at a port not yet known":               {"unix:///var/run/docker.sock", false, []container{postgresAt("random:5432/tcp")}, []string{}},
		"RabbitMQ without its management port":  {"unix:///var/run/docker.sock", false, []container{{Name: "mq", Image: "rabbitmq:4", Ports: []string{"5672:5672/tcp"}}}, []string{}},
	} {
		in := input{seen: on("nas", tc.seen...), pipelines: []pipeline{dockerAt(tc.endpoint)}, contained: tc.contained}
		assert.Equal(t, tc.want, offered(in, t), name)
	}
}

func TestWhatIsConnectedIsNotOffered(t *testing.T) {
	uri := map[string]any{"connection_uri": "encrypted"}
	mongo := container{Name: "mongo", Image: "mongo:8", Ports: []string{"27017:27017/tcp"}}
	metabase := container{Name: "bi", Image: "metabase/metabase", Ports: []string{"3000:3000/tcp"}}
	kafka := container{Name: "kafka", Image: "apache/kafka:4.1.0", Ports: []string{"9092:9092/tcp"}}
	for name, tc := range map[string]struct {
		seen   container
		plugin string
		config map[string]any
		gone   bool
	}{
		"localhost":                          {postgresAt("5433:5432/tcp"), "postgresql", map[string]any{"host": "localhost", "port": float64(5433)}, true},
		"127.0.0.1 and a port as text":       {postgresAt("5433:5432/tcp"), "postgresql", map[string]any{"host": "127.0.0.1", "port": "5433"}, true},
		"Docker's name for the machine":      {postgresAt("5433:5432/tcp"), "postgresql", map[string]any{"host": "host.docker.internal", "port": float64(5433)}, true},
		"the machine's own name":             {postgresAt("5432:5432/tcp"), "postgresql", map[string]any{"host": "nas.example.com"}, true},
		"the usual port left out":            {postgresAt("5432:5432/tcp"), "postgresql", map[string]any{"host": "localhost"}, true},
		"through the plugin of a relative":   {postgresAt("5432:5432/tcp"), "timescale", map[string]any{"host": "localhost"}, true},
		"a private address that may be this": {postgresAt("5432:5432/tcp"), "postgresql", map[string]any{"host": "192.168.1.10"}, true},
		"another port":                       {postgresAt("5433:5432/tcp"), "postgresql", map[string]any{"host": "localhost", "port": float64(5432)}, false},
		"another machine":                    {postgresAt("5432:5432/tcp"), "postgresql", map[string]any{"host": "db.example.com"}, false},
		"another kind at a private address":  {postgresAt("5432:5432/tcp"), "clickhouse", map[string]any{"host": "192.168.1.10", "port": float64(5432)}, false},
		"settings that do not say":           {mongo, "mongodb", uri, true},
		"settings of another that do not":    {postgresAt("5432:5432/tcp"), "mongodb", uri, false},
		"a web address":                      {metabase, "metabase", map[string]any{"host": "http://localhost:3000/"}, true},
		"a web address of another":           {metabase, "metabase", map[string]any{"host": "https://bi.example.com"}, false},
		"one of several brokers":             {kafka, "kafka", map[string]any{"bootstrap_servers": "kafka-1.example.com:9092, localhost:9092"}, true},
	} {
		in := input{seen: on("nas", tc.seen), pipelines: []pipeline{dockerAt("/var/run/docker.sock"), {schedule: "other", plugin: tc.plugin, config: tc.config}}}
		assert.Equal(t, tc.gone, len(offered(in, t)) == 0, name)
	}
}

func TestMarmotsOwnDatabaseIsNotOffered(t *testing.T) {
	marmot := container{Name: "marmot-marmot-1", Service: "marmot", Image: "ghcr.io/marmotdata/marmot", Networks: []string{"marmot_default"}}
	own := container{Name: "marmot-postgres-1", Service: "postgres", Image: "postgres:19", Networks: []string{"marmot_default"}, Ports: []string{"5432:5432/tcp"}}
	other := container{Name: "shop-postgres-1", Service: "postgres", Image: "postgres:17", Networks: []string{"shop_default"}, Ports: []string{"5433:5432/tcp"}}
	in := input{seen: on("nas", marmot, own, other), pipelines: []pipeline{dockerAt("/var/run/docker.sock")}, own: []address{{"postgres", 5432}}, contained: true}
	assert.Equal(t, []string{"postgresql host.docker.internal:5433"}, offered(in, t))

	in = input{seen: on("nas", own, other), pipelines: []pipeline{dockerAt("/var/run/docker.sock")}, own: []address{{"localhost", 5432}}}
	assert.Equal(t, []string{"postgresql localhost:5433"}, offered(in, t))
}

func TestOneOfferForOneThing(t *testing.T) {
	db := postgresAt("5432:5432/tcp")
	db.Host = "nas"
	in := input{
		seen:      []sighting{{container: db, schedule: "a"}, {container: db, schedule: "b"}},
		pipelines: []pipeline{{schedule: "a", plugin: "docker", config: map[string]any{"host": "/var/run/docker.sock"}}, {schedule: "b", plugin: "docker", config: map[string]any{"host": "tcp://nas:2376"}}},
	}
	for range 20 {
		assert.Equal(t, []string{"postgresql localhost:5432"}, offered(in, t))
	}
}

func TestSourcesThatAnswerQueriesComeFirstAndCachesLast(t *testing.T) {
	in := input{seen: on("nas",
		container{Name: "a-cache", Image: "redis", Ports: []string{"6379:6379/tcp"}},
		container{Name: "docs", Image: "mongo", Ports: []string{"27017:27017/tcp"}},
		container{Name: "bi", Image: "metabase/metabase", Ports: []string{"3000:3000/tcp"}},
		container{Name: "z-db", Image: "postgres", Ports: []string{"5432:5432/tcp"}},
		container{Name: "a-db", Image: "postgres", Ports: []string{"5433:5432/tcp"}},
	), pipelines: []pipeline{dockerAt("/var/run/docker.sock")}}
	assert.Equal(t, []string{"postgresql localhost:5433", "postgresql localhost:5432", "mongodb localhost:27017", "metabase localhost:3000", "redis localhost:6379"}, offered(in, t))
}

func TestAnOfferFillsInTheAddressAndNothingElse(t *testing.T) {
	in := input{seen: on("nas",
		postgresAt("5433:5432/tcp"),
		container{Name: "kafka", Image: "apache/kafka", Ports: []string{"9092:9092/tcp"}},
		container{Name: "mq", Image: "rabbitmq:4-management", Ports: []string{"15672:15672/tcp"}},
	), pipelines: []pipeline{dockerAt("/var/run/docker.sock")}}
	got := map[string]map[string]any{}
	for _, s := range core(t).suggestions(in) {
		got[s.PluginID] = s.Config
	}
	assert.Equal(t, map[string]map[string]any{
		"postgresql": {"host": "localhost", "port": 5433},
		"kafka":      {"bootstrap_servers": "localhost:9092"},
		"rabbitmq":   {"url": "http://localhost:15672"},
	}, got)
}
