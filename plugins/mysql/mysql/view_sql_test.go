package mysql

import (
	"database/sql"
	"os"
	"testing"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddViewSQL(t *testing.T) {
	cfg := &Config{Host: "localhost", Port: 3306, Database: "shop"}
	assets := []pluginsdk.Asset{testObject(cfg, "Table", "shop", "orders"), testObject(cfg, "View", "shop", "big"), testObject(cfg, "View", "shop", "hidden")}
	addViewSQL(assets, map[string]string{"orders": "not a view", "big": "select 1 AS `a`"})
	assert.Nil(t, assets[0].Query)
	require.NotNil(t, assets[1].Query)
	assert.Equal(t, "select 1 AS `a`", *assets[1].Query)
	assert.Equal(t, "sql", *assets[1].QueryLanguage)
	assert.Nil(t, assets[2].Query)
	assert.Nil(t, assets[2].QueryLanguage)
}

func TestDiscover_ViewsCarryTheirSQL(t *testing.T) {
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
	const name = "marmot_test_view_sql"
	drop := []string{"DROP DATABASE IF EXISTS " + name, "DROP USER IF EXISTS " + name}
	run := func(statements ...string) {
		for _, s := range statements {
			_, err := admin.ExecContext(t.Context(), s)
			require.NoError(t, err, s)
		}
	}
	run(drop...)
	defer func() { run(drop...) }()
	run("CREATE DATABASE "+name,
		"CREATE TABLE "+name+".customers (id int, name text)",
		"CREATE TABLE "+name+".orders (id int, customer_id int)",
		"CREATE VIEW "+name+".named AS SELECT o.id, c.name FROM "+name+".orders o JOIN "+name+".customers c ON c.id = o.customer_id",
		"CREATE USER "+name+" IDENTIFIED BY 'reader'",
		"GRANT SELECT ON "+name+".* TO "+name)

	view := func() pluginsdk.Asset {
		result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": host, "port": port, "user": name, "password": "reader", "database": name})
		require.NoError(t, err)
		require.Len(t, result.Assets, 4)
		for _, a := range result.Assets {
			if *a.Name == "named" {
				return a
			}
		}
		t.Fatal("the view is missing")
		return pluginsdk.Asset{}
	}
	assert.Nil(t, view().Query, "without SHOW VIEW the view is catalogued without its SQL")
	run("GRANT SHOW VIEW ON " + name + ".* TO " + name)
	named := view()
	require.NotNil(t, named.Query)
	assert.Contains(t, *named.Query, "join")
	assert.Equal(t, "sql", *named.QueryLanguage)
}
