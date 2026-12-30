package postgresql

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A partitioned table with two levels of partitions, one of them never analysed, beside a table made by plain inheritance as TimescaleDB makes its chunks.
func TestDiscover_PartitionedTables(t *testing.T) {
	const schema = "marmot_test_partitions"
	conn, raw, db := testDB(t, schema)
	ctx := context.Background()
	_, err := conn.Exec(ctx, strings.ReplaceAll(`
		CREATE TABLE @.shops (id int PRIMARY KEY);
		CREATE TABLE @.sales (id int, day date NOT NULL, region text, shop_id int REFERENCES @.shops (id), PRIMARY KEY (id, day, region)) PARTITION BY RANGE (day);
		COMMENT ON TABLE @.sales IS 'Every sale';
		CREATE TABLE @.sales_2025 PARTITION OF @.sales FOR VALUES FROM ('2025-01-01') TO ('2026-01-01');
		CREATE TABLE @.sales_2026 PARTITION OF @.sales FOR VALUES FROM ('2026-01-01') TO ('2027-01-01') PARTITION BY LIST (region);
		CREATE TABLE @.sales_2026_north PARTITION OF @.sales_2026 FOR VALUES IN ('north');
		CREATE TABLE @.empty (id int) PARTITION BY HASH (id);
		CREATE TABLE @.readings (at timestamptz);
		CREATE TABLE @.readings_chunk () INHERITS (@.readings);
		INSERT INTO @.shops VALUES (1);
		INSERT INTO @.sales SELECT n, '2025-05-01', 'south', 1 FROM generate_series(1, 30) n;
		INSERT INTO @.sales SELECT n, '2026-05-01', 'north', 1 FROM generate_series(1, 12) n;
		ANALYZE @.sales_2025; ANALYZE @.sales_2026_north;
		CREATE TABLE @.sales_2027 PARTITION OF @.sales FOR VALUES FROM ('2027-01-01') TO ('2028-01-01')`, "@", schema))
	require.NoError(t, err)

	s := &Source{}
	s.config, err = parseConfig(raw)
	require.NoError(t, err)
	s.config.IncludeColumns, s.config.EnableMetrics, s.config.ExcludeSystemSchemas = true, true, true
	require.NoError(t, s.initConnection(ctx, db))
	t.Cleanup(s.closeConnection)

	all, err := s.discoverTablesAndViews(ctx, db)
	require.NoError(t, err)
	edges, err := s.discoverPartitions(ctx, db, all)
	require.NoError(t, err)
	assets := map[string]pluginsdk.Asset{}
	name := map[string]string{}
	for _, a := range all {
		if a.Metadata["schema"] == schema {
			assets[*a.Name], name[*a.MRN] = a, *a.Name
		}
	}
	require.Len(t, assets, 9, "the partitions stay tables of their own")

	sales := assets["sales"]
	assert.Equal(t, "Table", sales.Type)
	assert.Equal(t, "table", sales.Metadata["object_type"])
	assert.Equal(t, "Every sale", sales.Metadata["comment"])
	assert.Equal(t, "RANGE (day)", sales.Metadata["partition_key"])
	assert.Equal(t, "LIST (region)", assets["sales_2026"].Metadata["partition_key"])
	assert.NotContains(t, assets["sales_2025"].Metadata, "partition_key")
	assert.Contains(t, sales.Schema["columns"], `"column_name":"shop_id"`)
	assert.EqualValues(t, 42, sales.Metadata["row_count"])
	assert.EqualValues(t, 12, assets["sales_2026"].Metadata["row_count"])
	assert.EqualValues(t, 0, assets["empty"].Metadata["row_count"])

	var contains []string
	for _, e := range edges {
		if name[e.Source] != "" {
			assert.Equal(t, "CONTAINS", e.Type)
			contains = append(contains, name[e.Source]+" "+name[e.Target])
		}
	}
	assert.Equal(t, []string{"sales sales_2025", "sales sales_2026", "sales sales_2027", "sales_2026 sales_2026_north"}, contains)

	stats := map[string]float64{}
	for _, st := range s.collectTableStatistics(ctx, db, all) {
		stats[name[st.AssetMRN]+" "+st.MetricName] = st.Value
	}
	assert.Equal(t, 42.0, stats["sales asset.row_count"])
	assert.Equal(t, 4.0, stats["sales asset.column_count"])
	assert.Equal(t, stats["sales_2025 asset.size_bytes"]+stats["sales_2026_north asset.size_bytes"]+stats["sales_2027 asset.size_bytes"], stats["sales asset.size_bytes"])
	assert.Positive(t, stats["sales asset.size_bytes"])

	_, keys, err := s.discoverForeignKeys(ctx, db)
	require.NoError(t, err)
	assert.Equal(t, []foreignKey{{Name: "sales_shop_id_fkey", Columns: []string{"shop_id"}, ReferencedTable: schema + ".shops", ReferencedColumns: []string{"id"}}}, listed(*sales.MRN, keys)["foreign_keys"])
}
