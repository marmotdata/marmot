package postgresql

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sqlSent is the SQL addViewSQL gives a view with this definition, or "" for none.
func sqlSent(definition string) string {
	st := schemaTable{"a", "v"}
	a := &pluginsdk.Asset{Type: "View"}
	addViewSQL(map[schemaTable]*pluginsdk.Asset{st: a}, map[schemaTable]string{st: definition})
	if a.Query == nil {
		return ""
	}
	return *a.Query
}

// The definitions are worded the way PostgreSQL deparses a view, with its casts and doubled quotes.
// Only the usual forms are looked for: a keyword put together from parts, as format('%s=%s', 'password', 'x') does, is an accepted miss.
func TestAddViewSQL_NoSecretGetsThrough(t *testing.T) {
	for name, definition := range map[string]string{
		"dblink":                     `SELECT i FROM dblink('host=h user=u password=HUNTER2'::text, 'select 1'::text) t(i integer);`,
		"dblink, spaces and quotes":  `SELECT i FROM dblink('host=h user=u password = ''HUNTER2'''::text, 'select 1'::text) t(i integer);`,
		"URL":                        `SELECT i FROM dblink('postgresql://u:HUNTER2@h/db'::text, 'select 1'::text) t(i integer);`,
		"URL, quote in the password": `SELECT i FROM dblink('postgresql://u:HUN''TER2@h/db'::text, 'select 1'::text) t(i integer);`,
		"URL parameter":              `SELECT i FROM dblink('postgresql://h/db?user=u&password=HUNTER2'::text, 'select 1'::text) t(i integer);`,
		"pgcrypto key":               `SELECT pgp_sym_decrypt(c.card, 'HUNTER2'::text) AS card FROM customers c;`,
		"passwd":                     `SELECT 'host=h passwd=HUNTER2'::text AS t;`,
		"pwd":                        `SELECT 'Server=h;Uid=u;Pwd=HUNTER2'::text AS t;`,
		"JSON":                       `SELECT '{"password": "HUNTER2"}'::jsonb AS t;`,
		"API key in a URL":           `SELECT content FROM http_get('https://api.example/x?api_key=HUNTER2'::character varying) http_get(status, content_type, headers, content);`,
		"bearer token":               `SELECT 'Authorization: Bearer HUNTER2'::text AS t;`,
		"AWS key":                    `SELECT 'aws_access_key_id=AKIAX;aws_secret_access_key=HUNTER2'::text AS t;`,
	} {
		t.Run(name, func(t *testing.T) { assert.Empty(t, sqlSent(definition)) })
	}
}

func TestAddViewSQL_SQLWithoutASecretIsSent(t *testing.T) {
	for name, definition := range map[string]string{
		"password is null":           `SELECT id FROM customers WHERE (password IS NULL);`,
		"compares a password column": `SELECT id FROM customers WHERE (password = ''::text);`,
		"joins on a password column": `SELECT c.id FROM (customers c JOIN leaked d ON ((c.password = d.password)));`,
		"port in a URL":              `SELECT 'http://h:80/a@b'::text AS u;`,
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, definition, sqlSent(definition)) })
	}
}

func TestDiscover_ViewsOfOneNameInTwoDatabasesKeepTheirOwnSQL(t *testing.T) {
	admin, raw, _ := testDB(t, "marmot_test_view_sql_two")
	want := map[string]string{}
	for db, column := range map[string]string{"marmot_test_vs_one": "first", "marmot_test_vs_two": "second"} {
		for _, s := range []string{`DROP DATABASE IF EXISTS ` + db + ` WITH (FORCE)`, `CREATE DATABASE ` + db} {
			_, err := admin.Exec(t.Context(), s)
			require.NoError(t, err)
		}
		defer func() { _, _ = admin.Exec(t.Context(), `DROP DATABASE IF EXISTS `+db+` WITH (FORCE)`) }()
		cc := admin.Config().Copy()
		cc.Database = db
		conn, err := pgx.ConnectConfig(t.Context(), cc)
		require.NoError(t, err)
		_, err = conn.Exec(t.Context(), `CREATE SCHEMA a; CREATE SCHEMA b; CREATE TABLE b.v (id int);
			CREATE VIEW a.v AS SELECT 1 AS `+column+`; CREATE VIEW a."o'dd ""V""; é" AS SELECT 2 AS `+column)
		require.NoError(t, err)
		require.NoError(t, conn.Close(t.Context()))
		want[db+".a.v"] = "SELECT 1 AS " + column + ";"
		want[db+`.a.o'dd "V"; é`] = "SELECT 2 AS " + column + ";"
	}

	result, err := (&Source{}).Discover(t.Context(), raw)
	require.NoError(t, err)
	got, tables := map[string]string{}, 0
	for _, a := range result.Assets {
		db, _ := a.Metadata["database"].(string)
		if db != "marmot_test_vs_one" && db != "marmot_test_vs_two" {
			continue
		}
		if a.Type != "View" {
			tables++
			assert.Nil(t, a.Query, *a.MRN)
			assert.Nil(t, a.QueryLanguage, *a.MRN)
			continue
		}
		require.NotNil(t, a.Query, *a.MRN)
		got[db+"."+a.Metadata["schema"].(string)+"."+*a.Name] = *a.Query
	}
	assert.Equal(t, want, got)
	assert.Equal(t, 4, tables, "two databases and the table b.v in each")
}

// An apostrophe in a quoted name is no start of a string.
func TestShowsSecret_ApostropheInAName(t *testing.T) {
	assert.True(t, showsSecret(`SELECT c.name AS "Customer's name", t.i FROM customers c, dblink('host=h user=u password=HUNTER2'::text, 'select 1'::text) t(i integer);`))
}

func TestShowsSecret_ColumnsNamedAfterCryptography(t *testing.T) {
	for _, sql := range []string{
		"SELECT id, encrypted, (price * qty) AS total FROM customers;",
		"SELECT cryptocurrency, (price * qty) AS total FROM customers;",
		"SELECT id FROM customers ORDER BY crypto_id, (price * qty);",
		"SELECT 'Encryption (at rest)'::text AS e;",
	} {
		assert.False(t, showsSecret(sql), sql)
	}
}

// The text is SQL a server accepts: a name with an apostrophe, then strings that hold the start of a comment.
func TestShowsSecret_IsQuickOnAnySQL(t *testing.T) {
	sql := "SELECT 1 AS \"it's\" WHERE 'x' IN (" + strings.Repeat("'/*', ", 5000) + "'y')"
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
