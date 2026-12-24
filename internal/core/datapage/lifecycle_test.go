package datapage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/notification"
)

// inbox keeps what people were told, or refuses it with err.
type inbox struct {
	err  error
	told []notification.CreateNotificationInput
}

func (i *inbox) CreateSync(_ context.Context, in notification.CreateNotificationInput) (int, error) {
	if i.err != nil {
		return 0, i.err
	}
	i.told = append(i.told, in)
	return 1, nil
}

const aDay = 24 * time.Hour

// after sweeps as many days after the page was last opened, twice, since a sweep may repeat.
func (w *world) after(t *testing.T, from time.Time, days int) {
	t.Helper()
	w.at = from.Add(time.Duration(days) * aDay)
	for range 2 {
		require.NoError(t, w.Sweep(t.Context(), w.at))
	}
}

func (w *world) listed(t *testing.T) []Summary {
	t.Helper()
	l, err := w.List(t.Context(), w.ana.ID())
	require.NoError(t, err)
	return l
}

func TestAPageNobodyOpensIsArchivedThenDeletedWithTwoNotices(t *testing.T) {
	w := newWorld(t)
	p := w.make(t)
	opened := w.at

	w.after(t, opened, 89)
	assert.False(t, w.listed(t)[0].Archived)
	assert.Empty(t, w.in.told)

	w.after(t, opened, 90)
	require.Len(t, w.in.told, 1)
	first := w.in.told[0]
	assert.Equal(t, []notification.Recipient{{Type: notification.RecipientTypeUser, ID: w.ana.ID()}}, first.Recipients)
	assert.Equal(t, "Your page “How many parcels are late?” was archived", first.Title)
	assert.Equal(t, "You have not opened it for 90 days. It is deleted on 23 April 2027 unless you open it.", first.Message)
	assert.Equal(t, "/pages/"+p.ID, first.Data["link"])
	assert.True(t, w.listed(t)[0].Archived)
	assert.Nil(t, w.listed(t)[0].DeletedOn)

	w.after(t, opened, 112)
	require.Len(t, w.in.told, 1)
	w.after(t, opened, 113)
	require.Len(t, w.in.told, 2)
	assert.Equal(t, "Open it before 23 April 2027 to keep it.", w.in.told[1].Message)
	require.NotNil(t, w.listed(t)[0].DeletedOn)
	assert.True(t, opened.Add(120*aDay).Equal(*w.listed(t)[0].DeletedOn))
	w.after(t, opened, 120)
	require.Len(t, w.listed(t), 1)
	w.after(t, opened, 121)
	assert.Empty(t, w.listed(t))
	assert.Len(t, w.in.told, 2)
	var left int
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM page_takes) + (SELECT count(*) FROM page_versions)`).Scan(&left))
	assert.Zero(t, left)
	assert.Equal(t, 2, w.q.count(), "keeping house ran a query")
}

func TestOpeningAnArchivedPageStartsItsTimeAgain(t *testing.T) {
	w := newWorld(t)
	p := w.make(t)
	opened := w.at
	w.after(t, opened, 90)
	w.after(t, opened, 113)
	require.Len(t, w.in.told, 2)

	w.get(t, p.ID)
	again := w.at
	assert.False(t, w.listed(t)[0].Archived)
	assert.Nil(t, w.listed(t)[0].DeletedOn)
	w.after(t, again, 89)
	require.Len(t, w.in.told, 2)
	w.after(t, again, 90)
	assert.Len(t, w.in.told, 3)
	w.after(t, again, 113)
	assert.Len(t, w.in.told, 4)
}

func TestOnePersonIsToldOnceOfSeveralPages(t *testing.T) {
	w := newWorld(t)
	w.make(t)
	d := w.draft()
	d.MadeFrom = 8
	_, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	d.MadeFrom = 9
	_, err = w.Make(t.Context(), w.ben, d)
	require.NoError(t, err)
	w.after(t, w.at, 90)
	titles := map[string]string{}
	for _, n := range w.in.told {
		titles[n.Recipients[0].ID] = n.Title
	}
	assert.Len(t, w.in.told, 2)
	assert.Equal(t, map[string]string{w.ana.ID(): "2 of your pages were archived", w.ben.ID(): "Your page “How many parcels are late?” was archived"}, titles)
}

// Marmot may be off for months, or its inbox not take a notice. Nothing is deleted that its owner was not told of a week before.
func TestNoPageIsDeletedBeforeItsOwnerWasTold(t *testing.T) {
	w := newWorld(t)
	w.make(t)
	opened := w.at
	w.in.err = errors.New("no room")
	w.at = opened.Add(100 * aDay)
	require.Error(t, w.Sweep(t.Context(), w.at))
	assert.False(t, w.listed(t)[0].Archived, "archived without a word")

	w.in.err = nil
	w.after(t, opened, 100)
	require.Len(t, w.in.told, 1)
	w.after(t, opened, 300)
	require.Len(t, w.in.told, 2)
	require.Len(t, w.listed(t), 1)
	w.after(t, opened, 307)
	require.Len(t, w.listed(t), 1)
	w.after(t, opened, 308)
	assert.Empty(t, w.listed(t))
}

func TestPagesOfSomeoneWhoIsGoneStayInTheArchive(t *testing.T) {
	w := newWorld(t)
	w.make(t)
	opened := w.at
	_, err := w.db.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, w.ana.ID())
	require.NoError(t, err)
	for _, days := range []int{90, 113, 121} {
		w.after(t, opened, days)
	}
	require.Len(t, w.listed(t), 1)
	assert.True(t, w.listed(t)[0].Archived)
	assert.Nil(t, w.listed(t)[0].DeletedOn)
	assert.Empty(t, w.in.told)
}
