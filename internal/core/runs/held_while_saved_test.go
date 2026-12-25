package runs

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/team"
)

// Postgres can lose the weak lock of a foreign key when it is taken while somebody updates the row, and a run that deletes the asset then takes what a person saves at that moment with it. So whatever people save on an asset that keeps it waits for its update.
func TestWhatKeepsAnAssetWaitsForItsUpdate(t *testing.T) {
	yes := true
	for name, save := range map[string]func(e *wordsEnv, id, mrn string) error{
		"page": func(e *wordsEnv, _, mrn string) error {
			_, err := e.pages.CreatePage(context.Background(), docs.EntityTypeAsset, mrn, docs.CreatePageInput{Title: "Mine"}, ptr(anaID))
			return err
		},
		"mark on a column": func(e *wordsEnv, id, _ string) error {
			return e.columns.SetFieldAnnotation(context.Background(), id, assetdetail.FieldAnnotationInput{Path: "total", PII: &yes}, "ana")
		},
		"owner": func(e *wordsEnv, id, _ string) error {
			return e.teams.AddAssetOwner(context.Background(), id, team.OwnerTypeUser, anaID)
		},
		"term": func(e *wordsEnv, id, _ string) error {
			return e.assets.AddTerms(context.Background(), id, []string{orderID}, "user", anaID)
		},
		"tag": func(e *wordsEnv, id, _ string) error {
			_, err := e.assets.AddTag(context.Background(), id, "mine")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.run(wordsRun{}, whTable("orders"))
			a := e.find(*whTable("orders").MRN)
			update, err := e.db.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = update.Rollback(context.Background()) }()
			_, err = update.Exec(t.Context(), `UPDATE assets SET description = 'New' WHERE id = $1`, a.ID)
			require.NoError(t, err)

			saved := make(chan error, 1)
			go func() { saved <- save(e, a.ID, *a.MRN) }()
			require.Eventually(t, func() bool {
				return len(saved) == 1 || e.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query ~ '(FROM|UPDATE) assets'`) == 1
			}, 5*time.Second, 5*time.Millisecond, "it waits for the asset itself, and not only later for something else")
			require.Empty(t, saved, "saved beside the update")
			require.NoError(t, update.Commit(t.Context()))
			require.NoError(t, <-saved)
		})
	}
}
