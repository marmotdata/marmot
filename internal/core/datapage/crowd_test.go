package datapage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlySoManyPagesAreOpenAtOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	_, token := w.linked(t)
	var leave []func()
	for range maxOpen {
		l, err := w.Room(t.Context())
		require.NoError(t, err)
		leave = append(leave, l)
	}
	soon, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := w.Room(soon)
	require.ErrorIs(t, err, ErrCrowded)
	require.ErrorIs(t, w.OpenLink(t.Context(), token, func(*OutsideView) {}), ErrCrowded, "links take the same room")
	require.ErrorIs(t, w.openLink(t, "wrong"), ErrNoLink, "a wrong link waits for none")

	leave[0]()
	require.NoError(t, w.openLink(t, token))
	require.NoError(t, w.openLink(t, token), "an opening gives its room back")
	require.NoError(t, w.EndLink(t.Context(), w.ana.ID(), w.listed(t)[0].ID))
	require.ErrorIs(t, w.openLink(t, token), ErrNoLink)
	last, err := w.Room(t.Context())
	require.NoError(t, err)
	last()
}

func TestAWaitForRoomEnds(t *testing.T) {
	t.Parallel()
	s := &Service{open: make(chan struct{})}
	began := time.Now()
	_, err := s.Room(t.Context())
	require.ErrorIs(t, err, ErrCrowded)
	assert.InDelta(t, maxOpenWait, time.Since(began), float64(2*time.Second))
}

func TestSharingSaysThatWordsAreHidden(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	hidden := func() bool {
		s, err := w.Sharing(t.Context(), w.ana, p.ID)
		require.NoError(t, err)
		return s.WordsHidden
	}
	assert.False(t, hidden())
	w.q.set(overall, []any{int64(43)})
	require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, p.Version))
	require.True(t, w.get(t, p.ID).Parts[0].Hidden)
	assert.True(t, hidden())
}

func TestSearchingForPeopleHasItsOwnLimit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	for range searchesPerMinute {
		_, err := w.Find(t.Context(), w.ana, p.ID, "ben")
		require.NoError(t, err)
	}
	_, err := w.Find(t.Context(), w.ana, p.ID, "ben")
	require.ErrorIs(t, err, ErrSearchBusy)
	w.at = w.at.Add(time.Minute)
	_, err = w.Find(t.Context(), w.ana, p.ID, "ben")
	require.NoError(t, err)
}
