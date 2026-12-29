package asset

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Saving a document writes its words to the search index, where a rename or a merge of its asset writes too. The asset's row there is held until both wait, the rename or merge first, which is when each would hold what the other needs.
func TestADocumentIsSavedWhileItsAssetIsRenamedOrMerged(t *testing.T) {
	t.Parallel()
	const kept, dup = "mrn://asset/issue/github/kept", "mrn://asset/issue/github/dup"
	for name, tc := range map[string]struct {
		source string
		change func(context.Context, *PostgresRepository) error
	}{
		"renamed": {"kept", func(ctx context.Context, r *PostgresRepository) error {
			return r.MoveMRN(ctx, "kept", kept+"-2", "renamed")
		}},
		"merged":                           {"kept", func(ctx context.Context, r *PostgresRepository) error { return r.MergeAssets(ctx, "kept", "dup") }},
		"the heir":                         {"kept", func(ctx context.Context, r *PostgresRepository) error { return r.MergeAssets(ctx, "dup", "kept") }},
		"the heir, from a source it lacks": {"dup", func(ctx context.Context, r *PostgresRepository) error { return r.MergeAssets(ctx, "dup", "kept") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := pgtest.TempDB(t)
			for id, mrn := range map[string]string{"kept": kept, "dup": dup} {
				_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, user_description) VALUES ($1::text, $1::text, $2, 'Issue', '{GitHub}', '{}', '{}', '{}', 'test', 'About ' || $1::text)`, id, mrn)
				require.NoError(t, err)
				_, err = db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content) VALUES ($1, $2, 'one')`, mrn, id)
				require.NoError(t, err)
			}
			waiting := func(n int) {
				require.Eventually(t, func() bool {
					var got int
					err := db.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&got)
					return err == nil && got == n
				}, 10*time.Second, 5*time.Millisecond)
			}
			hold, err := db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = hold.Rollback(context.Background()) }()
			_, err = hold.Exec(t.Context(), `SELECT 1 FROM search_index WHERE type = 'asset' FOR UPDATE`)
			require.NoError(t, err)

			changed, saved := make(chan error, 1), make(chan error, 1)
			go func() { changed <- tc.change(context.Background(), NewPostgresRepository(db, quietRecorder{})) }()
			waiting(1)
			go func() {
				_, err := db.Exec(context.Background(), `INSERT INTO documentation (mrn, source, content) VALUES ($1, $2, 'two') ON CONFLICT (mrn, source) DO UPDATE SET content = EXCLUDED.content`, kept, tc.source)
				saved <- err
			}()
			waiting(2)
			require.NoError(t, hold.Rollback(t.Context()))
			assert.NoError(t, <-changed)
			assert.NoError(t, <-saved)
		})
	}
}
