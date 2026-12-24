package knowledge

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestASuggestionNobodyConfirmsIsRetired(t *testing.T) {
	svc, ctx, db := seed(t)
	suggest(t, svc, db, "waits", "total is in pence")
	suggest(t, svc, db, "kept", "total is in pounds")
	_, err := svc.Transition(ctx, "kept", TransitionInput{To: "active"}, person)
	require.NoError(t, err)
	addFact(t, db, "draft", "a person's own", false)
	_, err = svc.Save(ctx, "draft", SaveInput{Status: "in_review"}, "Alice")
	require.NoError(t, err)

	last := time.Now().AddDate(0, 0, 14)
	n, err := svc.ExpireUnconfirmed(ctx, last)
	require.NoError(t, err)
	assert.Zero(t, n, "its last day is one to confirm it on")
	n, err = svc.ExpireUnconfirmed(ctx, last.AddDate(0, 0, 1))
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	e, err := svc.GetSuggested(ctx, "waits", person)
	require.NoError(t, err)
	assert.Equal(t, "retired", e.Status)
	assert.Equal(t, "Marmot", e.LastStatusChange.By)
	assert.Equal(t, "Nobody confirmed it by "+last.Format("2 January 2006")+".", e.LastStatusChange.Note)
	_, err = svc.Get(ctx, "waits")
	assert.ErrorIs(t, err, ErrNotFound)
	for id, want := range map[string]string{"kept": "active", "draft": "in_review"} {
		assert.Equal(t, want, text(t, db, `SELECT status FROM knowledge_entries WHERE asset_id = $1`, id))
	}
	n, err = svc.ExpireUnconfirmed(ctx, last.AddDate(0, 0, 2))
	require.NoError(t, err)
	assert.Zero(t, n)

	noted, err := svc.Noted(ctx, []string{"t1"}, time.Now().AddDate(0, 0, -90), "u1")
	require.NoError(t, err)
	require.Len(t, noted, 1, "what nobody looked at may be suggested again")
	assert.Equal(t, "kept", noted[0].AssetID)
}
