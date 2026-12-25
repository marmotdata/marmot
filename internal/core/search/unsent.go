package search

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// externalIndexKey is the instance setting that has Postgres list each change in search_unsent.
const externalIndexKey = "search.external_index"

// ListUnsent has each change listed from now on for an external index, or no longer when no server uses one. Of the changes before, the index needs a reindex to know.
func (r *PostgresRepository) ListUnsent(ctx context.Context, on bool) error {
	if !on {
		// Only a server that finds the setting has a list to empty
		_, err := r.db.Exec(ctx, `WITH off AS (DELETE FROM instance_settings WHERE key = $1 RETURNING key) DELETE FROM search_unsent WHERE EXISTS (SELECT 1 FROM off)`, externalIndexKey)
		if err != nil {
			return fmt.Errorf("ending the list of what the search index has not been told: %w", err)
		}
		return nil
	}
	added, err := r.db.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ($1, 'true') ON CONFLICT (key) DO NOTHING`, externalIndexKey)
	if err != nil {
		return fmt.Errorf("starting the list of what the search index has not been told: %w", err)
	}
	if added.RowsAffected() == 0 {
		return nil
	}
	return r.MarkMissed(ctx)
}

// SendUnsent gives the entries of up to limit changes to send, as their documents and what Marmot no longer has, and takes the changes off the list unless it fails. It returns how many there were.
func (r *PostgresRepository) SendUnsent(ctx context.Context, limit int, send func(docs []SearchDocument, gone []EntityRef, version int64) error) (int, error) {
	// Before the documents are read, so that one saved in between counts as newer than a deletion
	version, err := r.Version(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := r.db.Query(ctx, `SELECT id, type, entity_id FROM search_unsent ORDER BY id LIMIT $1`, limit)
	if err != nil {
		return 0, fmt.Errorf("looking for changes to send: %w", err)
	}
	var changes []int64
	var types, ids []string
	left := map[EntityRef]bool{}
	var change int64
	var ref EntityRef
	if _, err := pgx.ForEachRow(rows, []any{&change, &ref.Type, &ref.ID}, func() error {
		changes = append(changes, change)
		if !left[ref] {
			left[ref] = true
			types, ids = append(types, ref.Type), append(ids, ref.ID)
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("reading changes to send: %w", err)
	}
	if len(changes) == 0 {
		return 0, nil
	}
	docs, err := r.searchDocuments(ctx, ` WHERE (si.type, si.entity_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`, types, ids)
	if err != nil {
		return 0, err
	}
	for _, doc := range docs {
		delete(left, EntityRef{Type: doc.Type, ID: doc.EntityID})
	}
	if err := send(docs, slices.Collect(maps.Keys(left)), version); err != nil {
		// While the index takes nothing, the list grows with the entries that changed and not with how often they did
		if _, dropErr := r.db.Exec(ctx, `DELETE FROM search_unsent u USING (SELECT type, entity_id, max(id) AS last FROM search_unsent GROUP BY 1, 2 HAVING count(*) > 1) again WHERE u.type = again.type AND u.entity_id = again.entity_id AND u.id < again.last`); dropErr != nil {
			log.Warn().Err(dropErr).Msg("Failed to drop repeated changes from the list for the search index")
		}
		return 0, err
	}
	if _, err := r.db.Exec(ctx, `DELETE FROM search_unsent WHERE id = ANY($1)`, changes); err != nil {
		return 0, fmt.Errorf("remembering what the search index was told: %w", err)
	}
	return len(changes), nil
}
