package mysql

import (
	"database/sql"
	"os"
	"slices"
	"testing"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Marmot takes the SQL off a view that comes without it beside views that have theirs, and keeps it when no view of the database came with any. So a view must still be sent when SHOW VIEW is taken away.
func TestDiscover_ShowViewTakenAway(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MYSQL_DSN, such as root:root@tcp(127.0.0.1:3306)/shop, to run this test against a real MySQL server")
	}
	cc, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	host, port, err := splitHostPort(cc.Addr)
	require.NoError(t, err)
	admin, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close() }()
	const name = "marmot_test_view_revoked"
	drop := []string{"DROP DATABASE IF EXISTS " + name, "DROP USER IF EXISTS " + name}
	run := func(statements ...string) {
		t.Helper()
		for _, s := range statements {
			_, err := admin.ExecContext(t.Context(), s)
			require.NoError(t, err, s)
		}
	}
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

	var notRead []pluginsdk.NotRead
	var linked []string
	withSQL := func() []string {
		t.Helper()
		result, err := (&Source{}).Discover(pluginsdk.AcceptNotRead(t.Context()), pluginsdk.RawConfig{"host": host, "port": port, "user": name, "password": "reader", "database": name})
		require.NoError(t, err)
		notRead, linked = result.NotRead, nil
		for _, l := range result.Lineage {
			if l.Type == "DEPENDS_ON" {
				linked = append(linked, l.Target)
			}
		}
		slices.Sort(linked)
		views, held := 0, 0
		readable := []string{}
		for _, a := range result.Assets {
			if a.Type != "View" {
				continue
			}
			views++
			if slices.ContainsFunc(result.Lineage, func(l pluginsdk.LineageEdge) bool { return l.Type == "CONTAINS" && l.Target == *a.MRN }) {
				held++
			}
			if a.Query != nil {
				readable = append(readable, *a.Name)
			}
		}
		assert.Equal(t, 2, views, "both views are still sent")
		assert.Equal(t, 2, held, "and are still in their database")
		slices.Sort(readable)
		return readable
	}
	first, second := "mrn://asset/view/mysql/"+name+".first", "mrn://asset/view/mysql/"+name+".second"
	assert.Equal(t, []string{"first", "second"}, withSQL())
	assert.Equal(t, []string{first, second}, linked)
	assert.Empty(t, notRead)
	run("REVOKE SHOW VIEW ON " + name + ".first FROM " + name)
	assert.Equal(t, []string{"second"}, withSQL())
	assert.Equal(t, []string{second}, linked)
	assert.Equal(t, []pluginsdk.NotRead{{Under: first, Type: "DEPENDS_ON", Reason: "The SQL of 1 view can't be read with this login; grant SHOW VIEW to link it."}}, notRead)
	run("REVOKE SHOW VIEW ON " + name + ".second FROM " + name)
	assert.Empty(t, withSQL())
	const both = "The SQL of 2 views can't be read with this login; grant SHOW VIEW to link them."
	assert.ElementsMatch(t, []pluginsdk.NotRead{{Under: first, Type: "DEPENDS_ON", Reason: both}, {Under: second, Type: "DEPENDS_ON", Reason: both}}, notRead)
}
