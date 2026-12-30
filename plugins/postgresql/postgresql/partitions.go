package postgresql

import (
	"context"
	"fmt"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// partitionedTable is what a partitioned table is divided by and what its partitions hold together, however many levels down. It holds nothing itself, and its own reltuples and size say so.
type partitionedTable struct {
	key        string
	rows, size int64
	// partitions are the ones directly below it.
	partitions []relation
}

// readPartitioned reads the partitioned tables of the database by schema.name. Of the partitions, those never analysed have -1 rows, an empty one for a month to come among them, so they count for nothing unless all are.
func (s *Source) readPartitioned(ctx context.Context) (map[string]*partitionedTable, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	rows, err := readCatalog(queryCtx, s.pool, `
		WITH RECURSIVE tree AS (
			SELECT oid AS root, oid AS member FROM pg_catalog.pg_class WHERE relkind = 'p'
			UNION ALL
			SELECT tree.root, i.inhrelid FROM tree JOIN pg_catalog.pg_inherits i ON i.inhparent = tree.member
		), held AS (
			SELECT tree.root,
				COALESCE(pg_catalog.sum(l.reltuples::float8) FILTER (WHERE l.reltuples >= 0), -1) AS row_count,
				pg_catalog.sum(pg_catalog.pg_total_relation_size(l.oid)) AS size_bytes
			FROM tree JOIN pg_catalog.pg_class l ON l.oid = tree.member
			WHERE l.relkind <> 'p'
			GROUP BY tree.root
		)
		SELECT pn.nspname, p.relname, `+shown(`pg_catalog.pg_get_partkeydef(p.oid)`)+`,
			COALESCE(held.row_count, 0)::bigint, COALESCE(held.size_bytes, 0)::bigint,
			COALESCE(cn.nspname, ''), COALESCE(c.relname, '')
		FROM pg_catalog.pg_class p
		JOIN pg_catalog.pg_namespace pn ON pn.oid = p.relnamespace
		LEFT JOIN held ON held.root = p.oid
		LEFT JOIN pg_catalog.pg_inherits i ON i.inhparent = p.oid
		LEFT JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
		LEFT JOIN pg_catalog.pg_namespace cn ON cn.oid = c.relnamespace
		WHERE p.relkind = 'p'
		ORDER BY 1, 2, 6, 7`)
	if err != nil {
		return nil, fmt.Errorf("querying partitions: %w", err)
	}
	defer rows.Close()

	out := map[string]*partitionedTable{}
	for rows.Next() {
		var t partitionedTable
		var schema, name string
		var partition relation
		var key *string
		if err := rows.Scan(&schema, &name, &key, &t.rows, &t.size, &partition.schema, &partition.name); err != nil {
			return nil, fmt.Errorf("reading a partition: %w", err)
		}
		// The table was dropped after the query began.
		if key == nil {
			continue
		}
		t.key = *key
		id := schema + "." + name
		if out[id] == nil {
			out[id] = &t
		}
		if partition.name != "" {
			out[id].partitions = append(out[id].partitions, partition)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading partitions: %w", err)
	}
	return out, nil
}

// discoverPartitions says on each partitioned table what it is partitioned by and how many rows its partitions hold, and gives an edge from it to each of them that is catalogued. TimescaleDB's chunks are not partitions anybody made.
func (s *Source) discoverPartitions(ctx context.Context, dbName string, assets []pluginsdk.Asset) ([]pluginsdk.LineageEdge, error) {
	partitioned, err := readAgain(func() (map[string]*partitionedTable, error) { return s.readPartitioned(ctx) })
	if err != nil {
		return nil, err
	}
	catalogued := map[string]bool{}
	for _, a := range assets {
		catalogued[*a.MRN] = true
	}
	var edges []pluginsdk.LineageEdge
	for _, a := range assets {
		schema, _ := a.Metadata["schema"].(string)
		name, _ := a.Metadata["table_name"].(string)
		t := partitioned[schema+"."+name]
		if t == nil {
			continue
		}
		a.Metadata["partition_key"] = t.key
		if s.config.EnableMetrics {
			a.Metadata["row_count"] = t.rows
		}
		for _, p := range t.partitions {
			child := assetMRN(s.config, "Table", dbName, p.schema, p.name)
			if catalogued[child] && child != *a.MRN && p.schema != "_timescaledb_internal" {
				edges = append(edges, pluginsdk.LineageEdge{Source: *a.MRN, Target: child, Type: "CONTAINS"})
			}
		}
	}
	return edges, nil
}
