package mysql

import (
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each definition is as MySQL 8.4 gives it in information_schema.VIEWS.
func TestAddViewSQL_NoSecretGetsThrough(t *testing.T) {
	cfg := &Config{Host: "localhost", Port: 3306, Database: "shop"}
	for name, definition := range map[string]string{
		"AES key":           "select aes_decrypt(`shop`.`customers`.`pw`,'HUNTER2') AS `t` from `shop`.`customers`",
		"URL":               "select 'mysql://u:HUNTER2@h/db' AS `t`",
		"connection string": "select 'host=h password=HUNTER2' AS `t`",
	} {
		t.Run(name, func(t *testing.T) {
			assets := []pluginsdk.Asset{testObject(cfg, "View", "shop", "v")}
			addViewSQL(assets, map[string]string{"v": definition})
			assert.Nil(t, assets[0].Query)
		})
	}
}

// CREATE VIEW v (x, y) names the columns outside the SELECT, and information_schema.VIEWS gives the SELECT alone, which is sent as it is.
func TestDiscover_SQLOfAViewWithAColumnListIsWhatMySQLGives(t *testing.T) {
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
	const name = "marmot_test_view_sql_columns"
	for _, s := range []string{"DROP DATABASE IF EXISTS " + name, "CREATE DATABASE " + name, "CREATE TABLE " + name + ".t (id int, name text)",
		"CREATE VIEW " + name + ".renamed (buyer_id, buyer) AS SELECT id, name FROM " + name + ".t"} {
		_, err := admin.ExecContext(t.Context(), s)
		require.NoError(t, err, s)
	}
	defer func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS " + name) }()

	result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": host, "port": port, "user": cc.User, "password": cc.Passwd, "database": name})
	require.NoError(t, err)
	for _, a := range result.Assets {
		if *a.Name == "renamed" {
			require.NotNil(t, a.Query)
			var given string
			require.NoError(t, admin.QueryRowContext(t.Context(), "SELECT VIEW_DEFINITION FROM information_schema.VIEWS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = 'renamed'", name).Scan(&given))
			assert.Equal(t, given, *a.Query)
			return
		}
	}
	t.Fatal("the view is missing")
}

// An apostrophe in a quoted name is no start of a string.
func TestShowsSecret_ApostropheInAName(t *testing.T) {
	assert.True(t, showsSecret("select `shop`.`customers`.`name` AS `Customer's name`,'password=HUNTER2' AS `t` from `shop`.`customers`"))
}

func TestShowsSecret_ColumnsNamedAfterCryptography(t *testing.T) {
	for _, sql := range []string{
		"select 'Encryption (at rest)' AS `e`",
	} {
		assert.False(t, showsSecret(sql), sql)
	}
}

// The text is SQL a server accepts: a name with an apostrophe, then strings that hold the start of a comment.
func TestShowsSecret_IsQuickOnAnySQL(t *testing.T) {
	sql := "SELECT 1 AS `it's` WHERE 'x' IN (" + strings.Repeat("'/*', ", 5000) + "'y')"
	start := time.Now()
	showsSecret(sql)
	assert.Less(t, time.Since(start), time.Second, "%d bytes", len(sql))
}

// Forms the rule does not know, each common in the wild.
func TestShowsSecret_OtherUsualForms(t *testing.T) {
	for _, sql := range []string{
		"SELECT 'Authorization: Basic SFVOVEVSMg=='", "SELECT 'host=h user=u pass=HUNTER2'",
		"SELECT 'AccountName=a;AccountKey=HUNTER2=='", `SELECT '{"private_key": "HUNTER2"}'`, "SELECT '-----BEGIN PRIVATE KEY-----HUNTER2'",
	} {
		assert.True(t, showsSecret(sql), sql)
	}
}
