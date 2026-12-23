package postgresql

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A role that may not read pg_inherits still had every table catalogued before partitioned ones were.
func TestDiscover_TablesWithoutTheirPartitions(t *testing.T) {
	const database = "marmot_test_no_inherits"
	conn, raw, _ := testDB(t, "marmot_test_no_inherits")
	ctx := context.Background()
	drop := func() { _, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+database+` WITH (FORCE)`) }
	drop()
	_, err := conn.Exec(ctx, `CREATE DATABASE `+database)
	require.NoError(t, err)
	t.Cleanup(drop)
	cc := conn.Config().Copy()
	cc.Database = database
	own, err := pgx.ConnectConfig(ctx, cc)
	require.NoError(t, err)
	defer func() { _ = own.Close(ctx) }()
	// Later sessions in this database are those of a role with few rights
	_, err = own.Exec(ctx, `CREATE TABLE public.orders (id int); REVOKE SELECT ON pg_catalog.pg_inherits FROM PUBLIC; ALTER ROLE CURRENT_USER IN DATABASE `+database+` SET role = 'pg_monitor'`)
	require.NoError(t, err)

	s := &Source{}
	s.config, err = parseConfig(raw)
	require.NoError(t, err)
	require.NoError(t, s.initConnection(ctx, database))
	t.Cleanup(s.closeConnection)
	all, err := s.discoverTablesAndViews(ctx, database)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "orders", *all[0].Name)
	assert.NotEmpty(t, s.collectTableStatistics(ctx, database, all))
}

// The names of two tables may differ in case alone, and then their MRNs are the same.
func TestDiscover_PartitionKeyIsOfThePartitionedTableAlone(t *testing.T) {
	const schema = "marmot_test_partition_case"
	conn, raw, db := testDB(t, schema)
	ctx := context.Background()
	_, err := conn.Exec(ctx, `CREATE TABLE `+schema+`."Visits" (id int) PARTITION BY RANGE (id); CREATE TABLE `+schema+`.visits (id int)`)
	require.NoError(t, err)
	s := &Source{}
	s.config, err = parseConfig(raw)
	require.NoError(t, err)
	require.NoError(t, s.initConnection(ctx, db))
	t.Cleanup(s.closeConnection)
	all, err := s.discoverTablesAndViews(ctx, db)
	require.NoError(t, err)
	_, err = s.discoverPartitions(ctx, db, all)
	require.NoError(t, err)
	keys := map[string]any{}
	for _, a := range all {
		if a.Metadata["schema"] == schema {
			keys[*a.Name] = a.Metadata["partition_key"]
		}
	}
	assert.Equal(t, map[string]any{"Visits": "RANGE (id)", "visits": nil}, keys)
}
