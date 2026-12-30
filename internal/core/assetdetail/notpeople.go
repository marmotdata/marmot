package assetdetail

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// NotPeople is that somebody said that a table isn't about people, which its name or its columns had Marmot think.
type NotPeople struct {
	// Name and Signs are the table's name and those of its columns that speak of people, as they were then. What is said holds until there is another.
	Name  string    `json:"name"`
	Signs []string  `json:"signs"`
	By    string    `json:"by"`
	At    time.Time `json:"-"`
	// OfTable is set when it was said of the table that this one is a partition of.
	OfTable bool `json:"-"`
	// TableSchema is the schema of that table now, which its partitions share.
	TableSchema map[string]string `json:"-"`
}

// notPeopleSource stands where the lines somebody turned off have an ID and measurements a pipeline.
const notPeopleSource = "not about people"

// SayNotPeople keeps it, and forgets when the table was last looked at so that the next run counts it.
func (s *Store) SayNotPeople(ctx context.Context, assetID string, said NotPeople) error {
	raw, err := json.Marshal(said)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) VALUES ($1, '', 'refused', $2, $3, $4)
			ON CONFLICT (asset_id, schema_name, field_path, kind, source) DO UPDATE SET fact = EXCLUDED.fact, measured_at = EXCLUDED.measured_at`, assetID, raw, notPeopleSource, said.At); err != nil {
			return fmt.Errorf("keeping that a table is not about people: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND kind = 'look'`, assetID); err != nil {
			return fmt.Errorf("having a table counted again: %w", err)
		}
		return nil
	})
}

// TakeBackNotPeople has Marmot go by the table's name and columns again.
func (s *Store) TakeBackNotPeople(ctx context.Context, assetID string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM asset_facts WHERE asset_id = $1 AND field_path = '' AND kind = 'refused' AND source = $2`, assetID, notPeopleSource); err != nil {
		return fmt.Errorf("taking back that a table is not about people: %w", err)
	}
	return nil
}

// SaidNotPeople is what was said of those of some assets that still have the name they had, by asset. A partition holds rows of its table, so what was said of that is said of it.
func (s *Store) SaidNotPeople(ctx context.Context, assetIDs []string) (map[string]NotPeople, error) {
	rows, err := s.db.Query(ctx, `
		WITH RECURSIVE of AS (
			SELECT a.id AS asked, a.id, a.mrn, 0 AS up FROM assets a WHERE a.id = ANY($1)
			UNION
			SELECT of.asked, t.id, t.mrn, of.up + 1
			FROM of JOIN lineage_edges e ON e.target_mrn = of.mrn AND e.type = 'CONTAINS' JOIN assets t ON t.mrn = e.source_mrn
			WHERE t.metadata ? 'partition_key' AND of.up < 8
		)
		SELECT DISTINCT ON (of.asked) of.asked, f.fact, f.measured_at, of.up > 0, CASE WHEN of.up > 0 THEN a.schema END
		FROM of JOIN assets a ON a.id = of.id
		JOIN asset_facts f ON f.asset_id = of.id AND f.schema_name = '' AND f.field_path = '' AND f.kind = 'refused' AND f.source = $2
		WHERE f.fact->>'name' = a.name
		ORDER BY of.asked, of.up`, assetIDs, notPeopleSource)
	if err != nil {
		return nil, fmt.Errorf("reading which tables are not about people: %w", err)
	}
	defer rows.Close()
	out := map[string]NotPeople{}
	for rows.Next() {
		var id string
		var raw []byte
		var said NotPeople
		if err := rows.Scan(&id, &raw, &said.At, &said.OfTable, &said.TableSchema); err != nil {
			return nil, fmt.Errorf("reading that a table is not about people: %w", err)
		}
		if err := json.Unmarshal(raw, &said); err != nil {
			return nil, fmt.Errorf("reading that a table is not about people: %w", err)
		}
		out[id] = said
	}
	return out, rows.Err()
}
