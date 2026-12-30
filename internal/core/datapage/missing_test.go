package datapage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

var errDown = errors.New("connection refused")

// withExtra is a draft whose second query, the count by depot, is one the chat folds.
func (w *world) withExtra() Draft {
	d := w.draft()
	d.Queries[1].Extra, d.Queries[1].Named = true, []string{"depot", "parcels"}
	return d
}

// lacking is a page made while its extra query failed.
func (w *world) lacking(t *testing.T, err error) *Page {
	t.Helper()
	w.q.fail[byDepot] = err
	id, err := w.Make(t.Context(), w.ana, w.withExtra())
	require.NoError(t, err)
	return w.get(t, id)
}

func TestAPageIsMadeWithoutAnExtraResult(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.lacking(t, errDown)

	require.Len(t, p.Parts, 3)
	require.Len(t, p.Results, 2)
	assert.False(t, p.Results[0].Unread())
	missing := p.Results[p.Parts[2].Result]
	assert.True(t, missing.Unread())
	assert.Equal(t, FailedSource, missing.Failed)
	assert.Equal(t, []Column{{Name: "depot"}, {Name: "parcels"}}, missing.Columns)
	assert.Empty(t, missing.Rows)
	// Nothing on the page holds the 40, so the words say so
	assert.Equal(t, []string{"40"}, p.Parts[0].Stale)
	assert.False(t, p.Parts[0].Hidden)
	assert.True(t, p.Parts[0].WrittenFor.Equal(p.TakenAt), "the rest is what they were written for")

	ran := w.q.count()
	w.get(t, p.ID)
	assert.Equal(t, ran, w.q.count(), "looking runs nothing")

	// Still down: the rest is read again and the line stays
	p = w.refresh(t, p)
	assert.True(t, w.at.Equal(p.TakenAt))
	assert.True(t, p.Results[1].Unread())
	assert.Equal(t, []string{"40"}, p.Parts[0].Stale)

	delete(w.q.fail, byDepot)
	p = w.refresh(t, p)
	assert.Empty(t, p.Results[1].Failed)
	assert.Equal(t, [][]string{{"Leeds", "40"}, {"Hull", "2"}}, p.Results[1].Rows)
	assert.Nil(t, p.Results[1].Was)
	assert.Empty(t, p.Parts[0].Stale)
	assert.True(t, p.Parts[0].WrittenFor.Before(p.TakenAt), "it was not there to compare with")

	require.NoError(t, w.Undo(t.Context(), w.ana, p.ID, p.Version))
	assert.True(t, w.get(t, p.ID).Results[1].Unread())
}

func TestOnlyAnExtraResultCanBeMissing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.q.fail[overall] = errDown
	_, err := w.Make(t.Context(), w.ana, w.withExtra())
	var failed *QueryError
	require.ErrorAs(t, err, &failed)

	// Someone who left is not told that a source is down
	w = newWorld(t)
	w.q.wait = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = w.Make(ctx, w.ana, w.withExtra())
	require.ErrorIs(t, err, context.Canceled)
}

func TestExtraQueriesRunLast(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.withExtra()
	d.Queries[0], d.Queries[1] = d.Queries[1], d.Queries[0]
	id, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	require.Len(t, w.q.ran, 2)
	assert.Equal(t, overall, w.q.ran[0].Statement)
	p := w.get(t, id)
	assert.Equal(t, byDepot, p.Results[0].Statement, "the page keeps the answer's order")
	assert.Equal(t, overall, p.Results[1].Statement)
}

func TestWhyAResultIsMissing(t *testing.T) {
	t.Parallel()
	for want, err := range map[string]error{
		FailedDenied: &dataquery.DeniedError{}, FailedGone: dataquery.ErrSourceNotFound, FailedSource: errDown,
	} {
		w := newWorld(t)
		assert.Equal(t, want, w.lacking(t, err).Results[1].Failed)
	}
}

func TestARefreshKeepsTheLastGoodResult(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	made := p.TakenAt

	w.q.fail[byDepot] = errDown
	p = w.refresh(t, p)
	p = w.refresh(t, p)
	kept := p.Results[1]
	assert.Equal(t, FailedSource, kept.Failed)
	assert.False(t, kept.Unread())
	assert.Equal(t, [][]string{{"Leeds", "40"}, {"Hull", "2"}}, kept.Rows)
	assert.True(t, made.Equal(p.ReadAt(kept)), "it stays as old as it is, however often the page is refreshed")
	assert.True(t, w.at.Equal(p.ReadAt(p.Results[0])))
	assert.Empty(t, p.Parts[0].Stale)
	assert.True(t, made.Equal(p.WrittenFor(p.Parts[0])), "the words rest on a result that may have changed")

	// The same rows again: the words are as good as new
	delete(w.q.fail, byDepot)
	p = w.refresh(t, p)
	assert.Empty(t, p.Results[1].Failed)
	assert.True(t, w.at.Equal(p.ReadAt(p.Results[1])))
	assert.True(t, w.at.Equal(p.WrittenFor(p.Parts[0])))
}

func TestAFigureThatChangedWhileItsSourceWasDownSaysWhenItWasRead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	made := p.TakenAt
	w.q.fail[overall] = errDown
	p = w.refresh(t, p)
	assert.Nil(t, p.Results[0].Was)
	delete(w.q.fail, overall)
	w.q.set(overall, []any{int64(50)})
	p = w.refresh(t, p)
	require.NotNil(t, p.Results[0].Was)
	assert.Equal(t, "42", p.Results[0].Was.Value)
	assert.True(t, made.Equal(p.Results[0].Was.At))
}

func TestAKeptResultKeepsWhatWasFoundOfIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.deps.Classifier = fixedClass(sensitivity.Sensitive)
	p := w.make(t)
	w.deps.Classifier = fixedClass(sensitivity.Clean)
	w.q.fail[byDepot] = errDown
	p = w.refresh(t, p)
	assert.Equal(t, sensitivity.Sensitive, p.held.Class)
	delete(w.q.fail, byDepot)
	assert.Equal(t, sensitivity.Clean, w.refresh(t, p).held.Class)
}

func TestAMissingResultClosesThePageToNobodyItBelongsTo(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.lacking(t, &dataquery.DeniedError{})

	// Nobody can tell what the words' figure was read from, so others need all of the source
	err := w.Share(t.Context(), w.ana, p.ID, ShareWith{Person: w.ben}, false)
	require.ErrorIs(t, err, ErrCannotShare)

	require.NoError(t, w.AllowLinks(t.Context(), true, w.ana.ID()))
	_, err = w.MakeLink(t.Context(), w.ana, p.ID, 7)
	var refused *Refusal
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, neverRead.Why, refused.Why)

	// Taking the line off leaves the words, which still give its figure
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: "x", Parts: []PartEdit{at(0), at(1)}}))
	p = w.refresh(t, w.get(t, p.ID))
	_, err = w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.ErrorAs(t, err, &refused)

	delete(w.q.fail, byDepot)
	p = w.refresh(t, p)
	_, err = w.MakeLink(t.Context(), w.ana, p.ID, 7)
	require.NoError(t, err)
}

func TestARefreshIsNotKeptForSomeoneWhoLeft(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	w.q.wait = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	require.Error(t, w.Refresh(ctx, w.ana, p.ID, 1))
	w.q.wait = nil
	assert.Equal(t, p, w.get(t, p.ID))
}

func TestAMissingResultThatComesBackDifferentHidesTheWords(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.lacking(t, errDown)
	assert.False(t, p.Parts[0].Hidden)
	delete(w.q.fail, byDepot)
	w.q.set(byDepot, []any{"Leeds", int64(39)}, []any{"Hull", int64(3)})
	p = w.refresh(t, p)
	assert.Equal(t, []string{"40"}, p.Parts[0].Stale)
	assert.True(t, p.Parts[0].Hidden)
}

func TestAPageHoldsMoreThanAMissingResult(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.lacking(t, errDown)
	require.ErrorIs(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(2)}}), ErrInvalid)
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(2), at(0)}}))
}
