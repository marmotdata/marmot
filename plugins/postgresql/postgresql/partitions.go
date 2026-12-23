package postgresql

import (
	"context"
	"fmt"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// partitionTree is the start of a query that needs every table below each partitioned one, however many levels down. A partitioned table holds no rows of its own, and its own reltuples and size say so.
const partitionTree = `
	WITH RECURSIVE tree AS (
		SELECT oid AS root, oid AS member FROM pg_catalog.pg_class WHERE relkind = 'p'
		UNION ALL
		SELECT tree.root, i.inhrelid FROM tree JOIN pg_catalog.pg_inherits i ON i.inhparent = tree.member
	)`

// partitionRows is the estimated rows of a partitioned table's partitions together. Only what was never analysed, an empty partition for a month to come among them, has -1, so those count for nothing unless all of them are.
const partitionRows = `COALESCE(sum(l.reltuples::float8) FILTER (WHERE l.reltuples >= 0), -1)`

// discoverPartitions says on each partitioned table what it is partitioned by, and gives an edge from it to each of its partitions that is catalogued. TimescaleDB's chunks are not partitions anybody made.
func (s *Source) discoverPartitions(ctx context.Context, dbName string, assets []pluginsdk.Asset) ([]pluginsdk.LineageEdge, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	rows, err := s.pool.Query(queryCtx, `
		SELECT pn.nspname, p.relname, pg_catalog.pg_get_partkeydef(p.oid), COALESCE(cn.nspname, ''), COALESCE(c.relname, '')
		FROM pg_catalog.pg_class p
		JOIN pg_catalog.pg_namespace pn ON pn.oid = p.relnamespace
		LEFT JOIN pg_catalog.pg_inherits i ON i.inhparent = p.oid
		LEFT JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
		LEFT JOIN pg_catalog.pg_namespace cn ON cn.oid = c.relnamespace
		WHERE p.relkind = 'p'
		ORDER BY 1, 2, 4, 5`)
	if err != nil {
		return nil, fmt.Errorf("querying partitions: %w", err)
	}
	defer rows.Close()

	catalogued := map[string]map[string]any{}
	for _, a := range assets {
		catalogued[*a.MRN] = a.Metadata
	}
	var edges []pluginsdk.LineageEdge
	for rows.Next() {
		var schema, table, key, partitionSchema, partition string
		if err := rows.Scan(&schema, &table, &key, &partitionSchema, &partition); err != nil {
			return nil, fmt.Errorf("reading a partition: %w", err)
		}
		parent := assetMRN(s.config, "Table", dbName, schema, table)
		metadata, ok := catalogued[parent]
		if !ok {
			continue
		}
		metadata["partition_key"] = key
		child := assetMRN(s.config, "Table", dbName, partitionSchema, partition)
		if _, ok := catalogued[child]; ok && partitionSchema != "_timescaledb_internal" {
			edges = append(edges, pluginsdk.LineageEdge{Source: parent, Target: child, Type: "CONTAINS"})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading partitions: %w", err)
	}
	return edges, nil
}
