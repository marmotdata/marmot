package redshift

import (
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedTwins fills the fake with two databases that hold a view, a table and a view without SQL under the same names.
func seedTwins(f *fakeRedshift, firstSQL string) {
	seedWarehouse(f)
	f.set("dev", "databases", colsDatabase, []any{"analytics", "local"}, []any{"dev", "local"}, []any{"sales_share", "shared"})
	var tables [][]any
	for _, db := range []string{"analytics", "dev", "sales_share"} {
		tables = append(tables, []any{db, "a", "v", "VIEW", nil}, []any{db, "b", "v", "TABLE", nil}, []any{db, "a", "hidden", "VIEW", nil})
	}
	f.set("dev", "tables", colsTables, tables...)
	f.set("analytics", "view_definitions", colsViews, []any{"a", "v", firstSQL}, []any{"a", "hidden", nil}, []any{"a", "gone", "SELECT 1;"})
	f.set("dev", "view_definitions", colsViews, []any{"a", "v", " SELECT 2 AS dev;\n"}, []any{"a", "hidden", "  "})
}

func sqlByMRN(t *testing.T, res *pluginsdk.DiscoveryResult) map[string]string {
	t.Helper()
	out := map[string]string{}
	for mrn, a := range assetsByMRN(t, res) {
		if a.Query == nil {
			assert.Nil(t, a.QueryLanguage, mrn)
			continue
		}
		assert.Equal(t, "sql", *a.QueryLanguage, mrn)
		out[mrn] = *a.Query
	}
	return out
}

func TestViewSQL_EachDatabaseKeepsItsOwn(t *testing.T) {
	f := newFake()
	seedTwins(f, "SELECT 1 AS analytics;")
	for _, extra := range []map[string]any{{"zone": "z"}, {"zone": "z", "include_columns": false}, {"zone": "z", "include_external_tables": false}} {
		res, err := f.source().Discover(t.Context(), clusterConfig(extra))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{
			"mrn://asset/view/redshift@z/analytics.a.v": "SELECT 1 AS analytics;",
			"mrn://asset/view/redshift@z/dev.a.v":       "SELECT 2 AS dev;",
		}, sqlByMRN(t, res), "%v", extra)
	}
	res, err := f.source().Discover(t.Context(), clusterConfig(map[string]any{"zone": "z", "discover_view_lineage": false}))
	require.NoError(t, err)
	assert.Empty(t, sqlByMRN(t, res), "no SQL is read with discover_view_lineage off")
}

func TestViewSQL_NoSecretGetsThrough(t *testing.T) {
	for name, definition := range map[string]string{
		"key of a decrypting function": "SELECT public.f_decrypt(card, 'HUNTER2'::character varying) AS card FROM customers;",
		"URL":                          "SELECT 'https://u:HUNTER2@h/x'::character varying AS t;",
		"connection string":            "SELECT 'host=h password=HUNTER2'::character varying AS t;",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			seedTwins(f, definition)
			res, err := f.source().Discover(t.Context(), clusterConfig(map[string]any{"zone": "z"}))
			require.NoError(t, err)
			assert.NotContains(t, sqlByMRN(t, res), "mrn://asset/view/redshift@z/analytics.a.v")
		})
	}
}

// An apostrophe in a quoted name is no start of a string.
func TestShowsSecret_ApostropheInAName(t *testing.T) {
	assert.True(t, showsSecret(`SELECT c.name AS "Customer's name", 'password=HUNTER2'::character varying AS t FROM customers c;`))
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
