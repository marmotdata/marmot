package knowledge

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSavingLinksAndChangingTheStatusAtOnceBothWork(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "pence", "orders is in pence", LinkInput{TargetID: "t1"})
	waiting := func(n int) {
		require.Eventually(t, func() bool {
			var got int
			require.NoError(t, db.QueryRow(ctx, `SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&got))
			return got == n
		}, 10*time.Second, 5*time.Millisecond)
	}
	// Whoever holds the link lets the save get as far as the entry before the status change starts
	hold, err := db.Begin(ctx)
	require.NoError(t, err)
	_, err = hold.Exec(ctx, `SELECT 1 FROM knowledge_links WHERE entry_id = 'pence' FOR UPDATE`)
	require.NoError(t, err)

	saved, changed := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := svc.Save(ctx, "pence", SaveInput{Status: "active", Fields: map[string]any{"as_of": "2026-12-24"}, Links: &[]LinkInput{{TargetID: "p1"}}}, "carol")
		saved <- err
	}()
	waiting(1)
	go func() {
		_, err := svc.Transition(ctx, "pence", TransitionInput{To: "retired"}, person)
		changed <- err
	}()
	waiting(2)
	require.NoError(t, hold.Commit(ctx))
	assert.NoError(t, <-saved)
	assert.NoError(t, <-changed)
}
