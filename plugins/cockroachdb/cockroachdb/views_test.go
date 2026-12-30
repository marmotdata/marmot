package cockroachdb

import (
	"context"
	"os"
	"strconv"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Equal names in several schemas and CTEs named like a table must not lead a view to a table that CockroachDB didn't record.
func TestViewsReadWhatCockroachDBRecorded(t *testing.T) {
	host := os.Getenv("MARMOT_TEST_COCKROACHDB_HOST")
	if host == "" {
		t.Skip("set MARMOT_TEST_COCKROACHDB_HOST (and MARMOT_TEST_COCKROACHDB_PORT) to read a real CockroachDB")
	}
	port := 26257
	if raw := os.Getenv("MARMOT_TEST_COCKROACHDB_PORT"); raw != "" {
		var err error
		port, err = strconv.Atoi(raw)
		require.NoError(t, err)
	}
	const database = "marmot_test_view_reads"
	ctx := context.Background()
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"host": host, "port": port, "user": "root"})
	require.NoError(t, err)
	server, err := s.connect(ctx, "defaultdb")
	require.NoError(t, err)
	defer func() { _ = server.Close(ctx) }()
	drop := "DROP DATABASE IF EXISTS " + database + " CASCADE"
	for _, statement := range []string{drop, "CREATE DATABASE " + database} {
		_, err := server.Exec(ctx, statement)
		require.NoError(t, err)
	}
	defer func() { _, _ = server.Exec(ctx, drop) }()
	conn, err := s.connect(ctx, database)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	for _, statement := range []string{
		`CREATE SCHEMA a`,
		`CREATE SCHEMA b`,
		`CREATE TYPE public.mood AS ENUM ('ok', 'bad')`,
		`CREATE TABLE public.orders (id INT PRIMARY KEY, customer_id INT, total DECIMAL, mood public.mood, note STRING)`,
		`CREATE TABLE a.orders (id INT PRIMARY KEY, customer_id INT, total DECIMAL, a_only STRING)`,
		`CREATE TABLE a.customers (id INT PRIMARY KEY, name STRING)`,
		`CREATE TABLE b.customers (id INT PRIMARY KEY, name STRING)`,
		`CREATE VIEW a.v_public AS SELECT id, total FROM public.orders`,
		`CREATE VIEW a.v_own AS SELECT id, a_only FROM a.orders`,
		`CREATE VIEW a.v_cte AS WITH orders AS (SELECT id, total FROM public.orders) SELECT total + 1 AS t FROM orders`,
		`CREATE VIEW a.v_cte_customers AS WITH customers AS (SELECT customer_id FROM public.orders) SELECT customer_id FROM customers`,
		`CREATE VIEW a.v_enum AS SELECT m FROM (SELECT coalesce(mood, 'ok') AS m FROM public.orders) x`,
		`CREATE VIEW a.v_case AS SELECT m FROM (SELECT CASE WHEN note = 'x' THEN total ELSE 0 END AS m FROM public.orders) x`,
		`CREATE VIEW b.v_exists AS SELECT id FROM a.orders o WHERE EXISTS (SELECT 1 FROM b.customers c WHERE c.id = o.id)`,
		`CREATE VIEW b.v_view AS SELECT total FROM a.v_public`,
		`CREATE MATERIALIZED VIEW b.kept AS SELECT total FROM b.v_view`,
	} {
		_, err := conn.Exec(ctx, statement)
		require.NoError(t, err, statement)
	}

	found, err := s.discoverDatabase(ctx, database)
	require.NoError(t, err)
	mrn := func(kind, schema, name string) string { return assetMRN(s.config, kind, database, schema, name) }
	orders, aOrders := mrn("Table", "public", "orders"), mrn("Table", "a", "orders")
	want := map[string]map[string][]pluginsdk.ColumnEdge{
		mrn("View", "a", "v_public"):        {orders: {{FromColumns: []string{"id"}, ToColumn: "id", Confidence: 1}, {FromColumns: []string{"total"}, ToColumn: "total", Confidence: 1}}},
		mrn("View", "a", "v_own"):           {aOrders: {{FromColumns: []string{"id"}, ToColumn: "id", Confidence: 1}, {FromColumns: []string{"a_only"}, ToColumn: "a_only", Confidence: 1}}},
		mrn("View", "a", "v_cte"):           {orders: {{FromColumns: []string{"total"}, ToColumn: "t", Transform: "expression", Confidence: 1}}},
		mrn("View", "a", "v_cte_customers"): {orders: {{FromColumns: []string{"customer_id"}, ToColumn: "customer_id", Confidence: 1}}},
		mrn("View", "a", "v_enum"):          {orders: {{FromColumns: []string{"mood"}, ToColumn: "m", Transform: "expression", Confidence: 1}}},
		mrn("View", "a", "v_case"):          {orders: {{FromColumns: []string{"note", "total"}, ToColumn: "m", Transform: "expression", Confidence: 1}}},
		mrn("View", "b", "v_exists"):        {aOrders: {{FromColumns: []string{"id"}, ToColumn: "id", Confidence: 1}}, mrn("Table", "b", "customers"): nil},
		mrn("View", "b", "v_view"):          {mrn("View", "a", "v_public"): {{FromColumns: []string{"total"}, ToColumn: "total", Confidence: 1}}},
	}
	got := map[string]map[string][]pluginsdk.ColumnEdge{}
	for _, e := range found.lineage {
		if e.Type != "VIEW_OF" {
			continue
		}
		if got[e.Target] == nil {
			got[e.Target] = map[string][]pluginsdk.ColumnEdge{}
		}
		got[e.Target][e.Source] = e.ColumnLineage
	}
	for view, reads := range want {
		assert.Equal(t, reads, got[view], view)
	}
	assert.Len(t, got, len(want)+1, "and the materialized view")
}
