package suggest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
)

// setUp is a way to run Marmot and its database. The addresses are what Marmot's own connection and the Docker plugin reported in real containers, with the machines' own written as 192.168.1.10 and .11.
type setUp struct {
	contained bool
	// names are what Marmot sees of its machine or container.
	names []string
	own   []address
	says  ownDatabase
	// hosts are the Docker hosts that are read, by endpoint.
	hosts map[string][]container
	want  []string
}

// offers lists the containers a set-up offers. restarted says that Marmot's database has started again since they were seen, so that its address may be another one now.
func (s setUp) offers(t *testing.T, restarted bool) []string {
	t.Helper()
	in := input{own: s.own, contained: s.contained, names: s.names, ownDatabase: s.says}
	if in.name == "" {
		in.name = "marmot"
	}
	for endpoint, containers := range s.hosts {
		in.pipelines = append(in.pipelines, pipeline{schedule: endpoint, plugin: "docker", config: map[string]any{"host": endpoint}})
		for _, c := range containers {
			if c.Host == "" {
				c.Host = "nas"
			}
			in.seen = append(in.seen, sighting{container: c, schedule: endpoint, current: !restarted})
		}
	}
	out := []string{}
	for _, o := range core(t).suggestions(in) {
		out = append(out, o.Seen.Name)
	}
	slices.Sort(out)
	return out
}

func (s setUp) check(t *testing.T) {
	t.Helper()
	moved := strings.Contains(t.Name(), "moved_since")
	if s.want == nil {
		s.want = []string{}
	}
	assert.Equal(t, s.want, s.offers(t, moved))
	assert.Subset(t, s.want, s.offers(t, true), "after a restart there may be doubt, and never an offer of Marmot's own")
}

const (
	socket    = "/var/run/docker.sock"
	filter    = "tcp://docker-proxy:2375"
	byAddress = "tcp://192.168.1.10:2375"
	otherHost = "tcp://192.168.1.11:2375"
)

// running is a container on one network with its address there.
func running(name, image, network, ip string, ports ...string) container {
	return container{Name: name, Image: image, Networks: []string{network}, Addresses: []string{ip}, Ports: ports}
}

func store(name, network, ip string, ports ...string) container {
	return running(name, "postgres:16-alpine", network, ip, ports...)
}

func marmotAt(name, network, ip string) container {
	return running(name, "ghcr.io/marmotdata/marmot:latest", network, ip)
}

func of(project, service string, c container) container {
	c.Project, c.Service, c.Name = project, service, project+"-"+service+"-1"
	return c
}

func machine(host string, c container) container {
	c.Host = host
	return c
}

func says(ip string, direct bool) ownDatabase {
	return ownDatabase{answers: address{ip, 5432}, direct: direct}
}

func at(host string) []address { return []address{{host, 5432}} }

var (
	inContainer = func(ip string) []string { return []string{"a5bc113c7896", "127.0.0.1", ip, "::1"} }
	onMachine   = []string{"nas", "127.0.0.1", "192.168.1.10", "172.17.0.1", "::1"}
	// shop is another PostgreSQL, on another port than Marmot's.
	shop = store("shop-db", "bridge", "172.17.0.9", "5433:5432/tcp")
	// busy is another PostgreSQL that has port 5432 of its machine.
	busy = store("shop-db", "bridge", "172.17.0.3", "5432:5432/tcp")
)

// Of a service that Swarm publishes, Docker lists no port, and every such service is on the network ingress.
var swarmMarmot = container{Name: "catalog_app.1.14lb370d0srwhx7jbx42d8uvh", Image: "ghcr.io/marmotdata/marmot:latest", Networks: []string{"catalog_default", "ingress"}, Addresses: []string{"10.0.0.4", "10.0.1.3"}}

var swarmDB = container{Name: "infra_db.1.hbixblp73h6cem2qtio5xct7w", Image: "postgres:16-alpine", Networks: []string{"ingress", "infra_default"}, Addresses: []string{"10.0.0.6", "10.0.2.3"}}

// Set-ups in which Marmot's own database is left out and the other is offered.
func TestMarmotsOwnDatabaseIsLeftOutHoweverItIsRun(t *testing.T) {
	quick := []container{
		of("marmot-up", "postgres", store("", "marmot-up_default", "172.18.0.2")),
		of("marmot-up", "marmot", marmotAt("", "marmot-up_default", "172.18.0.3")),
		of("marmot-up", "docker-proxy", marmotAt("", "marmot-up_docker", "172.19.0.2")), shop,
	}
	catalog := []container{
		of("catalog", "db", store("", "catalog_default", "172.18.0.3", "5432:5432/tcp")),
		of("catalog", "app", marmotAt("", "catalog_default", "172.18.0.4")),
		of("catalog", "docker-proxy", marmotAt("", "catalog_default", "172.18.0.5")), shop,
	}
	named := []container{store("store", "m", "172.18.0.2", "5432:5432/tcp"), marmotAt("app", "m", "172.18.0.3"), shop}
	bridge := []container{store("store", "bridge", "172.17.0.2", "5432:5432/tcp"), marmotAt("app", "bridge", "172.17.0.3"), shop}
	moved := []container{store("store", "bridge", "172.17.0.5", "5432:5432/tcp"), marmotAt("app", "bridge", "172.17.0.3"), shop}
	onHost := []container{store("store", "bridge", "172.17.0.2", "5432:5432/tcp"), {Name: "app", Image: "ghcr.io/marmotdata/marmot:latest", Networks: []string{"host"}}, shop}
	alone := []container{store("store", "bridge", "172.17.0.2", "5432:5432/tcp"), shop}
	pooled := []container{store("store", "bridge", "172.17.0.2", "127.0.0.1:5432:5432/tcp"), shop}
	custom := slices.Clone(named)
	custom[1].Image = "acme/catalog:1"
	six := inContainer("172.18.0.3")

	for what, s := range map[string]setUp{
		"quick start":                                        {true, six, at("postgres"), says("172.18.0.2", true), map[string][]container{filter: quick}, nil},
		"compose with other names":                           {true, inContainer("172.18.0.4"), at("db"), says("172.18.0.3", true), map[string][]container{filter: catalog}, nil},
		"compose, Docker by the machine's address":           {true, inContainer("172.18.0.4"), at("db"), says("172.18.0.3", true), map[string][]container{byAddress: catalog}, nil},
		"docker run, own network":                            {true, six, at("store"), says("172.18.0.2", true), map[string][]container{socket: named}, nil},
		"docker run, own network, Docker by address":         {true, six, at("store"), says("172.18.0.2", true), map[string][]container{byAddress: named}, nil},
		"an image of another name built from Marmot's":       {true, six, at("store"), says("172.18.0.2", true), map[string][]container{byAddress: custom}, nil},
		"docker run, default bridge by address":              {true, inContainer("172.17.0.3"), at("172.17.0.2"), says("172.17.0.2", true), map[string][]container{socket: bridge}, nil},
		"published, host.docker.internal":                    {true, inContainer("172.17.0.3"), at(dockerHost), says("172.17.0.2", false), map[string][]container{socket: bridge}, nil},
		"published, host.docker.internal, Docker by address": {true, inContainer("172.17.0.3"), at(dockerHost), says("172.17.0.2", false), map[string][]container{byAddress: bridge}, nil},
		"published, the machine's address":                   {true, inContainer("172.17.0.3"), at("192.168.1.10"), says("172.17.0.2", false), map[string][]container{socket: bridge}, nil},
		"published, the machine's address, moved since":      {true, inContainer("172.17.0.3"), at("192.168.1.10"), says("172.17.0.2", false), map[string][]container{socket: moved}, nil},
		"published, a name of the machine":                   {true, inContainer("172.17.0.3"), at("files.example.com"), says("172.17.0.2", false), map[string][]container{socket: bridge}, nil},
		"published, a name of the machine, moved since":      {true, inContainer("172.17.0.3"), at("files.example.com"), says("172.17.0.2", false), map[string][]container{socket: moved}, nil},
		"Marmot on the host's network":                       {true, onMachine, at("localhost"), says("172.17.0.2", false), map[string][]container{socket: onHost}, nil},
		"Marmot on the host's network, Docker by address":    {true, onMachine, at("localhost"), says("172.17.0.2", false), map[string][]container{byAddress: onHost}, nil},
		"a program beside Docker":                            {false, onMachine, at("localhost"), says("172.17.0.2", false), map[string][]container{socket: alone}, nil},
		"a program, the container's address":                 {false, onMachine, at("172.17.0.2"), says("172.17.0.2", true), map[string][]container{socket: alone}, nil},
		"a program, Docker by name":                          {false, onMachine, at("192.168.1.10"), says("172.17.0.2", false), map[string][]container{"tcp://nas.example.com:2375": alone}, nil},
		"on another machine than Docker":                     {false, []string{"vps", "192.168.1.11"}, at("192.168.1.10"), says("172.17.0.2", false), map[string][]container{byAddress: alone}, nil},
		"on another machine, one by address and one by name": {true, inContainer("172.17.0.2"), at("192.168.1.10"), says("172.17.0.2", false), map[string][]container{"tcp://nas.example.com:2375": alone}, nil},
		"a pooler on the machine, called localhost":          {false, onMachine, []address{{"localhost", 6432}}, says("172.17.0.2", false), map[string][]container{socket: pooled}, nil},
	} {
		s.want = []string{"shop-db"}
		t.Run(what, s.check)
	}
}

// Set-ups in which Marmot's own database was offered once.
func TestMarmotsOwnDatabaseIsNoLongerOffered(t *testing.T) {
	pooled := []container{
		of("catalog", "db", store("", "catalog_default", "172.18.0.4")),
		of("catalog", "app", marmotAt("", "catalog_default", "172.18.0.3")),
		of("catalog", "pgbouncer", running("", "edoburu/pgbouncer:latest", "catalog_default", "172.18.0.2")),
	}
	bridge := []container{store("store", "bridge", "172.17.0.2", "5432:5432/tcp"), marmotAt("app", "bridge", "172.17.0.3")}
	for what, s := range map[string]setUp{
		"behind a PgBouncer in the same Compose file": {
			true, inContainer("172.18.0.3"), []address{{"pgbouncer", 6432}}, says("172.18.0.4", false), map[string][]container{socket: pooled}, nil},
		"behind a PgBouncer on this machine, at 127.0.0.1 instead of localhost": {
			false, onMachine, []address{{"127.0.0.1", 6432}}, says("172.17.0.2", false), map[string][]container{socket: {store("store", "bridge", "172.17.0.2", "127.0.0.1:5432:5432/tcp")}}, nil},
		"on the default bridge by address, with Docker by the machine's address": {
			true, inContainer("172.17.0.3"), at("172.17.0.2"), says("172.17.0.2", true), map[string][]container{byAddress: bridge}, nil},
		"at host.docker.internal, with Docker by the machine's address, moved since the last run": {
			true, inContainer("172.17.0.3"), at(dockerHost), says("172.17.0.5", false), map[string][]container{byAddress: bridge}, nil},
		"by an alias of its network, moved since the last run": {
			true, inContainer("172.18.0.3"), at("pgmain"), says("172.18.0.4", true), map[string][]container{socket: {store("store", "m", "172.18.0.2"), marmotAt("app", "m", "172.18.0.3")}}, nil},
		"in another Compose project, moved since the last run": {
			true, inContainer("172.18.0.5"), at("postgres"), says("172.18.0.6", true), map[string][]container{socket: {of("infra", "postgres", store("", "infra_default", "172.18.0.2")), of("catalog", "marmot", marmotAt("", "infra_default", "172.18.0.5"))}}, nil},
		"in another Swarm stack through its published port, which Docker lists as none": {
			true, []string{"37f24dc90feb", "127.0.0.1", "10.0.0.4", "10.0.1.3"}, at("nas"), says("10.0.0.6", false), map[string][]container{socket: {swarmDB, swarmMarmot}}, nil},
	} {
		t.Run(what, s.check)
	}
}

// Known: a Marmot started with --network container:<its database> reaches it at its own loopback address, which the clue does not tell from a database that runs without Docker, so the container is offered.
func TestMarmotInTheNetworkOfItsDatabaseIsOfferedIt(t *testing.T) {
	setUp{true, inContainer("172.17.0.2"), at("localhost"), says("127.0.0.1", true), map[string][]container{socket: {store("store", "bridge", "172.17.0.2", "5433:5432/tcp"), {Name: "app", Image: "ghcr.io/marmotdata/marmot:latest"}}}, []string{"store"}}.check(t)
}

// The setting for connections that hold a lock names the database behind a pooler, and the engine leaves it out once it is told of it as well.
func TestAPoolersDatabaseIsKnownByMarmotsDirectSetting(t *testing.T) {
	setUp{true, inContainer("172.18.0.3"), []address{{"pgbouncer", 6432}, {"db", 5432}}, says("172.18.0.4", false), map[string][]container{socket: {
		of("catalog", "db", store("", "catalog_default", "172.18.0.4")),
		of("catalog", "app", marmotAt("", "catalog_default", "172.18.0.3")),
	}}, nil}.check(t)
}

// Set-ups in which a PostgreSQL that has nothing to do with Marmot is offered.
func TestNoOtherDatabaseIsSilencedForMarmots(t *testing.T) {
	far := says("172.17.0.2", false)
	far.faraway = true
	for what, s := range map[string]setUp{
		"Marmot's runs without Docker on another machine": {
			true, inContainer("172.17.0.2"), at("192.168.1.11"), says("192.168.1.11", true), map[string][]container{socket: {busy}}, nil},
		"Marmot's is managed and reached over a VPN or in its own private network": {
			true, inContainer("172.17.0.2"), at("marmot.abc123.eu-west-1.rds.amazonaws.com"), says("10.0.3.7", true), map[string][]container{socket: {busy}}, nil},
		"Marmot's is managed and reached over the internet": {
			true, inContainer("172.17.0.2"), at("marmot.example.net"), far, map[string][]container{socket: {busy}}, nil},
		"Marmot's runs without Docker on this machine": {
			false, onMachine, at("localhost"), says("127.0.0.1", true), map[string][]container{socket: {shop}}, nil},
		"both services are called postgres": {
			true, inContainer("172.18.0.3"), at("postgres"), says("172.18.0.2", true), map[string][]container{socket: {
				of("catalog", "postgres", store("", "catalog_default", "172.18.0.2")), of("catalog", "marmot", marmotAt("", "catalog_default", "172.18.0.3")),
				of("shop", "postgres", store("", "shop_default", "172.19.0.2", "5432:5432/tcp"))}}, []string{"shop-postgres-1"}},
		"it took the address Marmot's had before, moved since": {
			true, inContainer("172.18.0.3"), at("store"), says("172.18.0.5", true), map[string][]container{socket: {
				store("store", "m", "172.18.0.2"), marmotAt("app", "m", "172.18.0.3"), store("shop-db", "m", "172.18.0.4")}}, nil},
	} {
		if s.want == nil {
			s.want = []string{"shop-db"}
		}
		t.Run(what, s.check)
	}
}

// Set-ups in which a PostgreSQL that is not Marmot's was silenced once, and nothing the person did brought it back.
func TestAnotherDatabaseIsNoLongerSilenced(t *testing.T) {
	theirs := machine("vps", store("store", "bridge", "172.17.0.2", "5432:5432/tcp"))
	shops := []string{"shop-db"}
	analytics := store("analytics-db", "bridge", "172.17.0.3", "5433:5432/tcp")
	called := func(d ownDatabase) ownDatabase { d.name = "analytics"; return d }
	far := says("172.17.0.2", false)
	far.faraway = true
	for what, s := range map[string]setUp{
		"Marmot runs in Kubernetes, where a service leads to its database": {
			false, []string{"marmot", "127.0.0.1", "10.42.0.5"}, at("marmot-postgresql"), says("10.42.0.3", false), map[string][]container{
				byAddress: {busy}, otherHost: {machine("vps", store("crm-db", "bridge", "172.17.0.2", "5432:5432/tcp"))}}, []string{"crm-db", "shop-db"}},
		"Marmot's is in a container of another machine that nobody reads": {
			true, inContainer("172.17.0.2"), at("db.example.com"), says("172.17.0.2", false), map[string][]container{socket: {busy}}, shops},
		"the same, and Marmot is no container and knows every address of its machine": {
			false, onMachine, at("192.168.1.11"), says("172.17.0.2", false), map[string][]container{socket: {busy}}, shops},
		"the same, and the pipeline reads a third machine by another address": {
			true, inContainer("172.17.0.2"), at("192.168.1.11"), says("172.17.0.2", false), map[string][]container{"tcp://192.168.1.12:2375": {busy}}, shops},
		"Marmot's is found for certain on the other machine": {
			true, inContainer("172.17.0.4"), at("192.168.1.11"), says("172.17.0.2", false), map[string][]container{socket: {busy}, otherHost: {theirs}}, shops},
		"Marmot's is found for certain on the other machine, and both are the first container there": {
			true, inContainer("172.17.0.4"), at("vps"), says("172.17.0.2", false), map[string][]container{socket: {store("shop-db", "bridge", "172.17.0.2", "5432:5432/tcp")}, "tcp://vps:2375": {theirs}}, shops},
		"beside the quick start, another machine has a service postgres at the same address": {
			true, inContainer("172.18.0.3"), at("postgres"), says("172.18.0.2", true), map[string][]container{
				socket:    {of("marmot-up", "postgres", store("", "marmot-up_default", "172.18.0.2")), of("marmot-up", "marmot", marmotAt("", "marmot-up_default", "172.18.0.3"))},
				otherHost: {machine("vps", of("shop", "postgres", store("", "shop_default", "172.18.0.2", "5432:5432/tcp")))}}, []string{"shop-postgres-1"}},
		"Marmot's is behind a private link": {
			true, inContainer("172.17.0.2"), at("marmot-db.internal"), says("10.9.0.2", false), map[string][]container{socket: {busy}}, shops},
		"Marmot's is behind a cloud proxy in a container": {
			true, inContainer("172.18.0.3"), at("cloud-sql-proxy"), says("10.9.0.2", false), map[string][]container{socket: {
				running("cloud-sql-proxy", "gcr.io/cloud-sql-connectors/cloud-sql-proxy:2", "m", "172.18.0.2"), marmotAt("app", "m", "172.18.0.3"), busy}}, shops},
		"it is in Marmot's Compose project, which is called marmot": {
			true, inContainer("172.18.0.3"), at("postgres"), says("172.18.0.5", true), map[string][]container{socket: {
				of("marmot", "postgres", store("", "marmot_default", "172.18.0.5")), of("marmot", "app", marmotAt("", "marmot_default", "172.18.0.3")),
				of("marmot", "shop-db", store("", "marmot_default", "172.18.0.4", "5433:5432/tcp"))}}, []string{"marmot-shop-db-1"}},
		"Marmot's database is called analytics and runs without Docker": {
			false, onMachine, at("localhost"), called(says("127.0.0.1", true)), map[string][]container{socket: {analytics}}, []string{"analytics-db"}},
		"Marmot's database is called analytics and is managed": {
			true, inContainer("172.17.0.2"), at("pg.example.net"), called(far), map[string][]container{socket: {analytics}}, []string{"analytics-db"}},
		"Marmot's is managed, and its first name is that of the machine": {
			true, inContainer("172.17.0.2"), at("nas.abc123.eu-west-1.rds.amazonaws.com"), says("10.0.3.7", true), map[string][]container{socket: {busy}}, shops},
	} {
		t.Run(what, s.check)
	}
}

// A container keeps its address until it restarts, so clues from after the database started tell its container from every other, and older ones leave a doubt until the next run.
func TestTheDoubtOverAMovedDatabaseEndsWithTheNextRun(t *testing.T) {
	e := newEnv(t)
	e.suggest.here = Here{Databases: []string{"files.example.com:5432"}, Contained: true, Database: "marmot"}
	e.suggest.answers = func(context.Context) (ownDatabase, error) { return says("172.17.0.2", false), nil }
	docker := e.dockerAt("containers", socket)
	found := []runs.CreateAssetInput{ran("shop-db", "postgres:17", map[string]any{"ports": []any{"5432:5432/tcp"}, "networks": []any{"bridge"}, "addresses": []any{"172.17.0.3"}})}
	runOnce(t, e, docker, found)
	assert.Equal(t, []string{"postgresql host.docker.internal:5432"}, e.list())

	_, err := e.db.Exec(t.Context(), `UPDATE source_clues SET created_at = pg_postmaster_start_time() - INTERVAL '1 minute'`)
	require.NoError(t, err)
	assert.Empty(t, e.list())
	runOnce(t, e, docker, found)
	assert.Equal(t, []string{"postgresql host.docker.internal:5432"}, e.list())
}

// Measured with real containers: the database has started again at another address since the last run, and Marmot reaches it through a pooler, or dials it directly while Docker is read by the machine's address.
func TestMarmotsOwnDatabaseIsNotOfferedAfterAMove(t *testing.T) {
	for what, s := range map[string]setUp{
		"on the default bridge, and the setting follows it, moved since": {
			true, inContainer("172.17.0.4"), at("172.17.0.3"), says("172.17.0.3", true), map[string][]container{byAddress: {
				store("store", "bridge", "172.17.0.2", "5432:5432/tcp"), marmotAt("app", "bridge", "172.17.0.4")}}, nil},
		"by an alias of its network, moved since": {
			true, inContainer("172.18.0.4"), at("pgmain"), says("172.18.0.3", true), map[string][]container{byAddress: {
				store("store", "m", "172.18.0.2", "5432:5432/tcp"), marmotAt("app", "m", "172.18.0.4")}}, nil},
		"in another Compose project, moved since": {
			true, inContainer("172.18.0.3"), at("postgres"), says("172.18.0.4", true), map[string][]container{byAddress: {
				of("infra", "postgres", store("", "infra_default", "172.18.0.2", "5432:5432/tcp")), of("catalog", "marmot", marmotAt("", "infra_default", "172.18.0.3"))}}, nil},
		"behind a PgBouncer in the same Compose file, moved since": {
			true, inContainer("172.18.0.3"), []address{{"pgbouncer", 6432}}, says("172.18.0.6", false), map[string][]container{socket: {
				of("catalog", "db", store("", "catalog_default", "172.18.0.2")), of("catalog", "app", marmotAt("", "catalog_default", "172.18.0.3")),
				of("catalog", "pgbouncer", running("", "edoburu/pgbouncer:latest", "catalog_default", "172.18.0.4"))}}, nil},
		"behind a PgBouncer on this machine, moved since": {
			false, onMachine, []address{{"127.0.0.1", 6432}}, says("172.17.0.3", false), map[string][]container{socket: {store("store", "bridge", "172.17.0.2", "127.0.0.1:5432:5432/tcp")}}, nil},
	} {
		t.Run(what, s.check)
	}
}

// Measured with real containers: the first container of every machine is 172.17.0.2, so Marmot's database on another machine and one here that publishes the same port share their address too, and no run ends it.
func TestTheFirstContainersOfTwoMachinesAreNotOne(t *testing.T) {
	first := store("shop-db", "bridge", "172.17.0.2", "5432:5432/tcp")
	theirs := machine("vps", store("store", "bridge", "172.17.0.2", "5432:5432/tcp"))
	for what, s := range map[string]setUp{
		"both machines are read, and the setting is the other's address": {
			true, inContainer("172.17.0.4"), at("192.168.1.11"), says("172.17.0.2", false), map[string][]container{socket: {first}, otherHost: {theirs}}, []string{"shop-db"}},
		"the other is not read, and Marmot is a program that knows the addresses of its machine": {
			false, onMachine, at("192.168.1.11"), says("172.17.0.2", false), map[string][]container{socket: {first}}, []string{"shop-db"}},
	} {
		t.Run(what, s.check)
	}
}

// An IPv6 address has many spellings, and a setting may use any of them.
func TestMarmotsOwnDatabaseAtAnIPv6AddressSpeltAnotherWay(t *testing.T) {
	for _, host := range []string{"fd12:3456::10", "FD12:3456::10", "fd12:3456:0:0:0:0:0:10"} {
		t.Run(host, func(t *testing.T) {
			setUp{false, append(slices.Clone(onMachine), "fd12:3456::10"), at(host), says("172.17.0.2", false), map[string][]container{socket: {store("store", "bridge", "172.17.0.2", "5432:5432/tcp"), store("shop-db", "bridge", "172.17.0.3", "5433:5432/tcp")}}, []string{"shop-db"}}.check(t)
		})
	}
}
