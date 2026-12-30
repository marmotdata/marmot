package mariadb

import (
	"database/sql"
	"net"
	"os"
	"strconv"
	"testing"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A login that loses SHOW VIEW no longer sees what a view reads, which doesn't mean that the view reads nothing.
func TestDiscover_ShowViewTakenAway(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MARIADB_DSN to run this test against a real MariaDB server")
	}
	parsed, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	host, portText, err := net.SplitHostPort(parsed.Addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	admin, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close() }()
	const name = "marmot_test_view_revoked"
	run := func(statements ...string) {
		t.Helper()
		for _, s := range statements {
			_, err := admin.ExecContext(t.Context(), s)
			require.NoError(t, err, s)
		}
	}
	drop := []string{"DROP DATABASE IF EXISTS " + name, "DROP USER IF EXISTS " + name}
	run(drop...)
	defer func() { run(drop...) }()
	run("CREATE DATABASE "+name,
		"CREATE TABLE "+name+".orders (id int)",
		"CREATE VIEW "+name+".first AS SELECT id FROM "+name+".orders",
		"CREATE VIEW "+name+".second AS SELECT id + 1 AS id FROM "+name+".orders",
		"CREATE USER "+name+" IDENTIFIED BY 'reader'",
		"GRANT SELECT ON "+name+".* TO "+name,
		"GRANT SHOW VIEW ON "+name+".first TO "+name,
		"GRANT SHOW VIEW ON "+name+".second TO "+name)

	discover := func() (linked []string, notRead []pluginsdk.NotRead) {
		t.Helper()
		raw := pluginsdk.RawConfig{"host": host, "port": port, "user": name, "password": "reader", "database": name}
		_, err := (&Source{}).Validate(raw)
		require.NoError(t, err)
		result, err := (&Source{}).Discover(pluginsdk.AcceptNotRead(t.Context()), raw)
		require.NoError(t, err)
		for _, l := range result.Lineage {
			if l.Type == "VIEW_OF" {
				linked = append(linked, l.Target)
			}
		}
		return linked, result.NotRead
	}
	first, second := "mrn://asset/view/mariadb/"+name+".first", "mrn://asset/view/mariadb/"+name+".second"
	linked, notRead := discover()
	assert.ElementsMatch(t, []string{first, second}, linked)
	assert.Empty(t, notRead)

	run("REVOKE SHOW VIEW ON " + name + ".first FROM " + name)
	linked, notRead = discover()
	assert.Equal(t, []string{second}, linked)
	assert.Equal(t, []pluginsdk.NotRead{{Under: first, Type: "VIEW_OF", Reason: "The SQL of 1 view can't be read with this login; grant SHOW VIEW to link it."}}, notRead)

	run("REVOKE SHOW VIEW ON " + name + ".second FROM " + name)
	linked, notRead = discover()
	assert.Empty(t, linked)
	const both = "The SQL of 2 views can't be read with this login; grant SHOW VIEW to link them."
	assert.ElementsMatch(t, []pluginsdk.NotRead{{Under: first, Type: "VIEW_OF", Reason: both}, {Under: second, Type: "VIEW_OF", Reason: both}}, notRead)
}
