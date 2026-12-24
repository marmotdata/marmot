package suggest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// ownStore is a PostgreSQL that nothing but its address or a name elsewhere shows to be Marmot's.
func ownStore(ip string, ports ...string) container {
	return container{Name: "store", Host: "diskstation", Image: "postgres:17", Ports: ports, Networks: []string{"apps"}, Addresses: []string{ip}}
}

// Ways in which Marmot's own database was offered, found by reading after the fourth round was counted.
func TestMarmotsOwnDatabaseIsNotOfferedElsewhere(t *testing.T) {
	catalog := func(service string, ports ...string) container {
		return container{Name: "catalog-" + service + "-1", Project: "catalog", Service: service, Image: "postgres:17", Ports: ports, Networks: []string{"catalog_default"}, Addresses: []string{"172.18.0.2"}}
	}
	for what, tc := range map[string]struct {
		endpoint     string
		contained    bool
		own, answers address
		seen         []container
	}{
		"on another machine that the setting gives by a short name of the network and the pipeline by address": {
			"tcp://192.168.1.10:2375", false, address{"nas", 5432}, address{"172.17.0.2", 5432}, []container{ownStore("172.17.0.2", "5432:5432/tcp")}},
		"on another machine behind a PgBouncer": {
			"tcp://10.0.10.5:2375", false, address{"10.0.10.5", 6432}, address{"172.18.0.2", 5432},
			[]container{ownStore("172.18.0.2", "5432:5432/tcp"), {Name: "pooler", Host: "diskstation", Image: "edoburu/pgbouncer:latest", Ports: []string{"6432:5432/tcp"}, Networks: []string{"apps"}, Addresses: []string{"172.18.0.3"}}}},
		"beside Marmot, listening on another port than its image does": {
			"/var/run/docker.sock", true, address{"db", 5433}, address{"172.18.0.2", 5433},
			[]container{catalog("db"), {Name: "catalog-app-1", Project: "catalog", Service: "app", Image: "ghcr.io/marmotdata/marmot:latest", Networks: []string{"catalog_default"}, Addresses: []string{"172.18.0.3"}}}},
		"with a new address since the last run, as after a restart of the machine": {
			"/var/run/docker.sock", true, address{"nas.lan", 5432}, address{"172.18.0.4", 5432}, []container{ownStore("172.18.0.2", "5432:5432/tcp")}},
	} {
		in := input{seen: on("nas", tc.seen...), pipelines: []pipeline{dockerAt(tc.endpoint)}, own: []address{tc.own}, contained: tc.contained, ownDatabase: ownDatabase{answers: tc.answers, name: "marmot"}}
		assert.Empty(t, offered(in, t), what)
	}
}

// A managed database reached over the internet answers at a private address of its own, and no container is in doubt for it.
func TestAManagedDatabaseSilencesNone(t *testing.T) {
	in := input{seen: on("nas", ownStore("172.18.0.2", "5432:5432/tcp")), pipelines: []pipeline{dockerAt("/var/run/docker.sock")}, own: []address{{"marmot.rds.example.com", 5432}}, ownDatabase: ownDatabase{answers: address{"172.31.4.9", 5432}, faraway: true, name: "marmot"}}
	assert.Equal(t, []string{"postgresql localhost:5432"}, offered(in, t))
}

// Databases that are not Marmot's and were silenced for it, found by reading as well.
func TestAnotherDatabaseIsSilencedForMarmots(t *testing.T) {
	for what, tc := range map[string]struct {
		own, answers address
		database     string
		seen         container
		want         string
	}{
		"Marmot's database is called db, and so is part of most names": {
			address{"localhost", 5432}, address{"127.0.0.1", 5432}, "db", postgresAt("5433:5432/tcp"), "postgresql localhost:5433"},
		"Marmot's is in a container of another machine that has the same address there": {
			address{"pg.corp.example", 5432}, address{"172.17.0.2", 5432}, "marmot", ownStore("172.17.0.2", "5433:5432/tcp"), "postgresql localhost:5433"},
		"Marmot's says that it answers at another machine's address": {
			address{"10.0.10.5", 5432}, address{"10.0.10.5", 5432}, "marmot", ownStore("172.17.0.2", "5432:5432/tcp"), "postgresql localhost:5432"},
	} {
		in := input{seen: on("nas", tc.seen), pipelines: []pipeline{dockerAt("/var/run/docker.sock")}, own: []address{tc.own}, ownDatabase: ownDatabase{answers: tc.answers, name: tc.database}}
		assert.Equal(t, []string{tc.want}, offered(in, t), what)
	}
}
