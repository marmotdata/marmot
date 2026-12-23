package assetsignal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// Size is how big an asset is, where its source says. Either part is nil when unknown.
type Size struct {
	Rows    *int64
	Columns *int
}

// SizeOf returns the size an asset's metadata and schema describe, read the same way as the asset page's header.
func SizeOf(metadata map[string]interface{}, schema map[string]string) Size {
	var size Size
	if n, ok := assetdetail.RowCount(metadata); ok {
		size.Rows = &n
	}
	if n, ok := assetdetail.ColumnCount(schema); ok {
		size.Columns = &n
	}
	return size
}

// Sizes returns the size of each asset in ids; assets with no known size are left out.
func (s *Service) Sizes(ctx context.Context, ids []string) (map[string]Size, error) {
	out := make(map[string]Size, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT id, metadata, schema FROM assets WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading asset sizes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var metadata map[string]interface{}
		var rawSchema map[string]json.RawMessage
		if err := rows.Scan(&id, &metadata, &rawSchema); err != nil {
			return nil, fmt.Errorf("scanning asset size: %w", err)
		}
		if size := SizeOf(metadata, schemaText(rawSchema)); size.Rows != nil || size.Columns != nil {
			out[id] = size
		}
	}
	return out, rows.Err()
}

// SizeBytes returns the bytes an asset takes as its plugin last measured them, or nil when none did in the days statistics are kept. A size moves all the time, so plugins report it as the asset.size_bytes statistic and not in the asset's metadata, which a run would otherwise rewrite each time.
func (s *Service) SizeBytes(ctx context.Context, mrn string) (*int64, error) {
	var n int64
	err := s.db.QueryRow(ctx, `
		-- Materialized, so that the asset's own rows are found by their labels. Left to choose, Postgres walks every size there is from the newest, and all of them for an asset with none.
		WITH own AS MATERIALIZED (
			SELECT day, hour, values FROM metrics_timeseries WHERE metric_name = 'asset.size_bytes' AND labels @> jsonb_build_object('asset_mrn', $1::text))
		SELECT values[cardinality(values)]::bigint FROM own ORDER BY day DESC, hour DESC LIMIT 1`, mrn).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading an asset's size: %w", err)
	}
	return &n, nil
}

// schemaText turns stored schema entries into the text form assets carry, keeping entries that were stored as JSON objects rather than strings.
func schemaText(raw map[string]json.RawMessage) map[string]string {
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		var text string
		if err := json.Unmarshal(v, &text); err == nil {
			out[k] = text
			continue
		}
		out[k] = string(v)
	}
	return out
}
