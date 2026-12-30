package knowledge

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

var (
	person = Actor{ID: "u1", MayEdit: true, Name: "Alice", Subject: "user:alice", Person: true}
	key    = Actor{ID: "u1", MayEdit: true, Name: "Alice", Subject: "user:alice"}
)

func TestOnlyAPersonDecidesOnASuggestion(t *testing.T) {
	svc, ctx, db := seed(t)
	suggest(t, svc, db, "f1", "total is in pence")
	for _, to := range []string{"active", "retired"} {
		_, err := svc.Transition(ctx, "f1", TransitionInput{To: to}, key)
		assert.ErrorIs(t, err, ErrNeedsPerson)
		_, err = svc.Transition(origin.WithAssistant(ctx), "f1", TransitionInput{To: to}, person)
		assert.ErrorIs(t, err, ErrNeedsPerson, "the assistant is nobody, whoever it acts for")
	}
	_, err := svc.Transition(ctx, "f1", TransitionInput{To: "draft"}, person)
	assert.ErrorIs(t, err, ErrInvalid)

	_, err = svc.Save(ctx, "f1", SaveInput{Status: "active"}, "Alice")
	assert.ErrorIs(t, err, ErrNotFound, "saving is no way round it")
	_, err = svc.MarkReviewed(ctx, "f1", nil, person)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = svc.Links(ctx, "f1", "", "", 10)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, "in_review", text(t, db, `SELECT status FROM knowledge_entries WHERE asset_id = 'f1'`))
}

func TestConfirmingTellsWhoAskedToHear(t *testing.T) {
	_, ctx, db := seed(t)
	var heard []string
	svc := NewService(NewPostgresRepository(db), OnConfirmed(func(_ context.Context, id string) { heard = append(heard, id) }))
	suggest(t, svc, db, "f1", "total is in pence")
	suggest(t, svc, db, "f2", "total is in pounds")
	_, err := svc.Transition(ctx, "f1", TransitionInput{To: "active"}, person)
	require.NoError(t, err)
	_, err = svc.Transition(ctx, "f2", TransitionInput{To: "retired"}, person)
	require.NoError(t, err)
	assert.Equal(t, []string{"f1"}, heard)
	_, err = svc.Get(ctx, "f1")
	require.NoError(t, err)
	_, err = svc.Get(ctx, "f2")
	require.ErrorIs(t, err, ErrNotFound, "one turned down stays unread")

	e, err := svc.Transition(ctx, "f2", TransitionInput{To: "active"}, person)
	require.NoError(t, err, "a person may think again")
	assert.Equal(t, StateCurrent, e.State)
	_, err = svc.Transition(ctx, "f1", TransitionInput{To: "retired"}, key)
	require.NoError(t, err, "once confirmed it is an entry as any other")
}

// Another entry that links to a suggestion or replaces it would show what it says.
func TestNothingIsLinkedToASuggestion(t *testing.T) {
	svc, ctx, db := seed(t)
	suggest(t, svc, db, "f1", "total is in pence")
	addFact(t, db, "f0", "x", false)
	id := "f1"
	_, err := svc.Save(ctx, "f0", SaveInput{Status: "active", Links: &[]LinkInput{{Relation: "related_to", TargetID: id}}}, "Alice")
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = svc.Save(ctx, "f0", SaveInput{Status: "active", Supersedes: &id}, "Alice")
	assert.ErrorIs(t, err, ErrInvalid)
}

func TestOnlyAPersonSaysThatAFlaggedFactStillHolds(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "f1", "total is in pence", LinkInput{TargetID: "t1"})
	_, err := svc.MarkReviewed(ctx, "f1", nil, key)
	require.NoError(t, err)
	exec(t, db, `UPDATE knowledge_entries SET review_reason = 'orders changed'`)
	_, err = svc.MarkReviewed(ctx, "f1", nil, key)
	assert.ErrorIs(t, err, ErrNeedsPerson)
	e, err := svc.MarkReviewed(ctx, "f1", nil, person)
	require.NoError(t, err)
	assert.Empty(t, e.ReviewReason)
	assert.False(t, e.ReviewDue)
}
