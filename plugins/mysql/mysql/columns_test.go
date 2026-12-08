package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiscoverColumns_Integration checks Discover puts each table's and view's columns in schema["columns"] in ordinal order with the full column type, nullability, primary key, default and comment, that include_columns defaults to true and that an explicit false leaves the schema empty.
func TestDiscoverColumns_Integration(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MYSQL_DSN to run the column discovery test against a real MySQL server")
	}
	connConfig, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)

	ctx := context.Background()
	admin, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })

	const testDB = "marmot_columns_test"
	_, err = admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+testDB)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+testDB) })
	for _, stmt := range []string{
		"CREATE DATABASE " + testDB,
		"CREATE TABLE " + testDB + ".orders (id INT PRIMARY KEY, status VARCHAR(20) NOT NULL DEFAULT 'new' COMMENT 'Where the order is', amount DECIMAL(10,2))",
		"CREATE TABLE " + testDB + ".tags (code INT NOT NULL, label VARCHAR(20), doubled INT AS (code * 2) VIRTUAL, tripled INT AS (code * 3) STORED, UNIQUE (code))",
		"CREATE VIEW " + testDB + ".open_orders AS SELECT id AS order_id, amount FROM " + testDB + ".orders WHERE status = 'new'",
	} {
		_, err := admin.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	host, port := "127.0.0.1", 3306
	if h, p, ok := splitAddr(connConfig.Addr); ok {
		host, port = h, p
	}
	discover := func(extra pluginsdk.RawConfig) map[string]pluginsdk.Asset {
		raw := pluginsdk.RawConfig{"host": host, "port": port, "user": connConfig.User, "password": connConfig.Passwd, "database": testDB}
		for k, v := range extra {
			raw[k] = v
		}
		result, err := (&Source{}).Discover(ctx, raw)
		require.NoError(t, err)
		byName := map[string]pluginsdk.Asset{}
		for _, a := range result.Assets {
			byName[*a.Name] = a
		}
		return byName
	}

	assets := discover(nil)
	require.Contains(t, assets, "orders")
	require.Contains(t, assets, "open_orders")
	assert.JSONEq(t, `[
		{"column_name":"id","data_type":"int","is_nullable":false,"is_primary_key":true},
		{"column_name":"status","data_type":"varchar(20)","is_nullable":false,"is_primary_key":false,"column_default":"new","comment":"Where the order is"},
		{"column_name":"amount","data_type":"decimal(10,2)","is_nullable":true,"is_primary_key":false}
	]`, assets["orders"].Schema["columns"])
	assert.JSONEq(t, `[
		{"column_name":"order_id","data_type":"int","is_nullable":false,"is_primary_key":false},
		{"column_name":"amount","data_type":"decimal(10,2)","is_nullable":true,"is_primary_key":false}
	]`, assets["open_orders"].Schema["columns"])

	// MySQL reports a unique NOT NULL key on a table with no primary key as COLUMN_KEY PRI, so this checks is_primary_key follows the real PRIMARY index instead.
	assert.JSONEq(t, `[
		{"column_name":"code","data_type":"int","is_nullable":false,"is_primary_key":false},
		{"column_name":"label","data_type":"varchar(20)","is_nullable":true,"is_primary_key":false},
		{"column_name":"doubled","data_type":"int","is_nullable":true,"is_primary_key":false,"generated":"virtual"},
		{"column_name":"tripled","data_type":"int","is_nullable":true,"is_primary_key":false,"generated":"stored"}
	]`, assets["tags"].Schema["columns"])

	assets = discover(pluginsdk.RawConfig{"include_columns": false})
	assert.Empty(t, assets["orders"].Schema["columns"], "include_columns false should emit no columns")
}

// TestColumnSchemaShape checks the JSON each column becomes: is_nullable and is_primary_key always, column_default only when the column has one on either engine, comment only when it is not empty and generated only on a generated column.
func TestColumnSchemaShape(t *testing.T) {
	cases := []struct {
		name string
		cols []schemaColumn
		want string
	}{
		{
			name: "primary key, empty-string default and comment",
			cols: []schemaColumn{
				{name: "id", dataType: "int", columnType: "int", primaryKey: true},
				{name: "note", dataType: "varchar", columnType: "varchar(10)", nullable: true, columnDefault: sql.NullString{String: "", Valid: true}, comment: "Free text"},
			},
			want: `[
				{"column_name":"id","data_type":"int","is_nullable":false,"is_primary_key":true},
				{"column_name":"note","data_type":"varchar(10)","is_nullable":true,"is_primary_key":false,"column_default":"","comment":"Free text"}
			]`,
		},
		{
			name: "table without a primary key",
			cols: []schemaColumn{
				{name: "code", dataType: "int", columnType: "int"},
				{name: "label", dataType: "varchar", columnType: "varchar(20)", nullable: true},
			},
			want: `[
				{"column_name":"code","data_type":"int","is_nullable":false,"is_primary_key":false},
				{"column_name":"label","data_type":"varchar(20)","is_nullable":true,"is_primary_key":false}
			]`,
		},
		{
			name: "no default on MySQL and MariaDB, literal and expression defaults kept",
			cols: []schemaColumn{
				{name: "mysql_none", dataType: "int", columnType: "int", nullable: true},
				{name: "mariadb_none", dataType: "int", columnType: "int(11)", nullable: true, columnDefault: sql.NullString{String: "NULL", Valid: true}},
				{name: "mariadb_literal", dataType: "varchar", columnType: "varchar(20)", columnDefault: sql.NullString{String: "'new'", Valid: true}},
				{name: "created", dataType: "timestamp", columnType: "timestamp", nullable: true, columnDefault: sql.NullString{String: "CURRENT_TIMESTAMP", Valid: true}, extra: "DEFAULT_GENERATED"},
			},
			want: `[
				{"column_name":"mysql_none","data_type":"int","is_nullable":true,"is_primary_key":false},
				{"column_name":"mariadb_none","data_type":"int(11)","is_nullable":true,"is_primary_key":false},
				{"column_name":"mariadb_literal","data_type":"varchar(20)","is_nullable":false,"is_primary_key":false,"column_default":"'new'"},
				{"column_name":"created","data_type":"timestamp","is_nullable":true,"is_primary_key":false,"column_default":"CURRENT_TIMESTAMP"}
			]`,
		},
		{
			name: "generated columns",
			cols: []schemaColumn{
				{name: "v", dataType: "int", columnType: "int", nullable: true, extra: "VIRTUAL GENERATED"},
				{name: "s", dataType: "int", columnType: "int", nullable: true, extra: "STORED GENERATED"},
				{name: "p", dataType: "int", columnType: "int(11)", nullable: true, extra: "PERSISTENT GENERATED"},
			},
			want: `[
				{"column_name":"v","data_type":"int","is_nullable":true,"is_primary_key":false,"generated":"virtual"},
				{"column_name":"s","data_type":"int","is_nullable":true,"is_primary_key":false,"generated":"stored"},
				{"column_name":"p","data_type":"int(11)","is_nullable":true,"is_primary_key":false,"generated":"stored"}
			]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(columnSchema(tc.cols))
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, string(raw))
		})
	}
}

// TestAttachColumns checks tables and views get their columns by table_name, other assets and objects without columns are left alone.
func TestAttachColumns(t *testing.T) {
	cfg := &Config{}
	assets := []pluginsdk.Asset{
		testObject(cfg, "Table", "shop", "orders"),
		testObject(cfg, "View", "shop", "open_orders"),
		testObject(cfg, "Table", "shop", "empty"),
		{Type: "Database", Metadata: map[string]interface{}{"table_name": "orders"}},
	}
	columns := map[string][]schemaColumn{
		"orders":      {{name: "id", dataType: "int", columnType: "int", primaryKey: true}},
		"open_orders": {{name: "order_id", dataType: "int", columnType: "int"}},
	}

	attachColumns(assets, columns)

	assert.JSONEq(t, `[{"column_name":"id","data_type":"int","is_nullable":false,"is_primary_key":true}]`, assets[0].Schema["columns"])
	assert.JSONEq(t, `[{"column_name":"order_id","data_type":"int","is_nullable":false,"is_primary_key":false}]`, assets[1].Schema["columns"])
	assert.Empty(t, assets[2].Schema["columns"])
	assert.Empty(t, assets[3].Schema["columns"])
}

// TestLineageColumns checks the view lineage parser gets each table's column names in order with their base types, not the full column types.
func TestLineageColumns(t *testing.T) {
	got := lineageColumns(map[string][]schemaColumn{
		"orders": {
			{name: "id", dataType: "int", columnType: "int"},
			{name: "amount", dataType: "decimal", columnType: "decimal(10,2)"},
		},
	})
	assert.Equal(t, map[string][]tableColumn{"orders": {{"id", "int"}, {"amount", "decimal"}}}, got)
}

func splitAddr(addr string) (string, int, bool) {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			p, err := strconv.Atoi(addr[i+1:])
			if err != nil {
				return "", 0, false
			}
			return addr[:i], p, true
		}
	}
	return "", 0, false
}
