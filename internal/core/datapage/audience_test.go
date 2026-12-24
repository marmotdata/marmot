package datapage

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

func (w *world) refuse(people ...auth.Principal) {
	w.q.mu.Lock()
	defer w.q.mu.Unlock()
	w.q.refused = map[string]bool{}
	for _, p := range people {
		w.q.refused[p.ID()] = true
	}
}

func (w *world) team(t *testing.T, name string, members ...auth.Principal) string {
	t.Helper()
	var id string
	require.NoError(t, w.db.QueryRow(t.Context(), `INSERT INTO teams (name) VALUES ($1) RETURNING id::text`, name).Scan(&id))
	for _, m := range members {
		_, err := w.db.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, id, m.ID())
		require.NoError(t, err)
	}
	return id
}

func (w *world) share(t *testing.T, p *Page, with ShareWith, beyond bool) {
	t.Helper()
	require.NoError(t, w.Share(t.Context(), w.ana, p.ID, with, beyond))
}

func (w *world) opens(t *testing.T, who auth.Principal, id string) (*View, error) {
	t.Helper()
	ran := w.q.count()
	v, err := w.Open(t.Context(), who, id)
	assert.Equal(t, ran, w.q.count(), "looking never runs a query")
	return v, err
}

func (w *world) listsShared(t *testing.T, who auth.Principal) []SharedPage {
	t.Helper()
	l, err := w.Shared(t.Context(), who)
	require.NoError(t, err)
	return l
}

func TestWhoSeesAPage(t *testing.T) {
	t.Parallel()
	type share struct{ named, team, beyond bool }
	for name, c := range map[string]struct {
		share    *share
		refused  bool
		want     error
		mayQuery bool
		listed   bool
	}{
		"not shared, may query":                        {nil, false, ErrNotFound, false, false},
		"not shared, may not query":                    {nil, true, ErrNotFound, false, false},
		"shared, may query":                            {&share{named: true}, false, nil, true, true},
		"shared, may no longer query":                  {&share{named: true}, true, ErrNoData, false, false},
		"shared by one who may, may query":             {&share{named: true, beyond: true}, false, nil, true, true},
		"shared by one who may, may not query":         {&share{named: true, beyond: true}, true, nil, false, true},
		"their team, may query":                        {&share{team: true}, false, nil, true, true},
		"their team, may no longer query":              {&share{team: true}, true, ErrNoData, false, false},
		"their team, by one who may, may not query":    {&share{team: true, beyond: true}, true, nil, false, true},
		"named, and by one who may through their team": {&share{named: true, team: true, beyond: true}, true, nil, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			p := w.make(t)
			team := w.team(t, "movers", w.ben)
			if c.share != nil && c.share.named {
				w.share(t, p, ShareWith{Person: w.ben}, c.share.beyond && !c.share.team)
			}
			if c.share != nil && c.share.team {
				w.share(t, p, ShareWith{TeamID: team}, c.share.beyond)
			}
			if c.refused {
				w.refuse(w.ben)
			}
			v, err := w.opens(t, w.ben, p.ID)
			require.ErrorIs(t, err, c.want)
			if c.want == nil {
				assert.False(t, v.Mine)
				assert.Equal(t, "ana", v.Owner)
				assert.Equal(t, c.mayQuery, v.MayQuery)
				assert.False(t, v.CanUndo)
				assert.Len(t, v.Results, 2)
			}
			assert.Len(t, w.listsShared(t, w.ben), map[bool]int{true: 1}[c.listed])
			// Seeing is all a share gives
			require.ErrorIs(t, w.Edit(t.Context(), w.ben, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(0)}}), ErrNotFound)
			require.ErrorIs(t, w.Refresh(t.Context(), w.ben, p.ID, 1), ErrNotFound)
			require.ErrorIs(t, w.Undo(t.Context(), w.ben, p.ID, 1), ErrNotFound)
			require.ErrorIs(t, w.Delete(t.Context(), w.ben.ID(), p.ID), ErrNotFound)
			require.ErrorIs(t, w.Share(t.Context(), w.ben, p.ID, ShareWith{Person: w.ben}, true), ErrNotFound)
			require.ErrorIs(t, w.Unshare(t.Context(), w.ben.ID(), p.ID, SharedWithPerson, w.ben.ID()), ErrNotFound)
			_, err = w.Sharing(t.Context(), w.ben, p.ID)
			require.ErrorIs(t, err, ErrNotFound)
		})
	}
}

func TestSharingEndsWithWhateverItRestedOn(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]string{
		"left the team":             `DELETE FROM team_members`,
		"the team is gone":          `DELETE FROM teams`,
		"the owner is switched off": `UPDATE users SET active = false WHERE username = 'ana'`,
		"the owner is gone":         `DELETE FROM users WHERE username = 'ana'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			p := w.make(t)
			w.share(t, p, ShareWith{TeamID: w.team(t, "movers", w.ben)}, true)
			_, err := w.opens(t, w.ben, p.ID)
			require.NoError(t, err)
			_, err = w.db.Exec(t.Context(), end)
			require.NoError(t, err)
			_, err = w.opens(t, w.ben, p.ID)
			require.ErrorIs(t, err, ErrNotFound)
			assert.Empty(t, w.listsShared(t, w.ben))
		})
	}
	w := newWorld(t)
	p := w.make(t)
	w.share(t, p, ShareWith{Person: w.ben}, true)
	require.NoError(t, w.Unshare(t.Context(), w.ana.ID(), p.ID, SharedWithPerson, w.ben.ID()))
	_, err := w.opens(t, w.ben, p.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestAnOwnerWhoMayNoLongerQueryIsShutOutAndMayStillDelete(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	w.refuse(w.ana)
	_, err := w.opens(t, w.ana, p.ID)
	require.ErrorIs(t, err, ErrNoData)
	require.ErrorIs(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(0)}}), ErrNoData)
	require.ErrorIs(t, w.Refresh(t.Context(), w.ana, p.ID, 1), ErrNoData)
	require.ErrorIs(t, w.Share(t.Context(), w.ana, p.ID, ShareWith{Person: w.ben}, true), ErrNoData)
	require.NoError(t, w.Delete(t.Context(), w.ana.ID(), p.ID))

	w = newWorld(t)
	p = w.make(t)
	w.share(t, p, ShareWith{Person: w.ben}, false)
	w.q.gone = true
	v, err := w.opens(t, w.ana, p.ID)
	require.NoError(t, err, "a source taken out of Marmot takes nothing from who read it")
	assert.True(t, v.Mine)
	_, err = w.opens(t, w.ben, p.ID)
	require.ErrorIs(t, err, ErrNoData)
}

func TestAPageThatNeededTheWholeSourceAsksForItOfEveryoneWhoOpensIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.q.whole = true
	p := w.make(t)
	w.share(t, p, ShareWith{Person: w.ben}, false)
	for _, who := range []auth.Principal{w.ana, w.ben} {
		_, err := w.opens(t, who, p.ID)
		require.NoError(t, err)
	}
}

func TestSharingIsRefusedWhereItWouldShowNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	w.refuse(w.ben)
	require.ErrorIs(t, w.Share(t.Context(), w.ana, p.ID, ShareWith{Person: w.ben}, false), ErrCannotShare)
	for _, with := range []ShareWith{
		{}, {TeamID: "x"}, {TeamID: uuid.NewString()}, {Person: w.ana},
		{Person: auth.NewUserPrincipal(&user.User{ID: uuid.NewString(), Username: "nobody"})},
		{Person: auth.NewUserPrincipal(&user.User{ID: w.ben.ID(), Username: "anonymous"})},
	} {
		require.ErrorIs(t, w.Share(t.Context(), w.ana, p.ID, with, true), ErrNoSuchPerson)
	}
	s, err := w.Sharing(t.Context(), w.ana, p.ID)
	require.NoError(t, err)
	assert.Empty(t, s.Shares)

	w.refuse()
	w.share(t, p, ShareWith{Person: w.ben}, false)
	w.share(t, p, ShareWith{Person: w.ben}, true)
	w.share(t, p, ShareWith{Person: w.ben}, false)
	s, err = w.Sharing(t.Context(), w.ana, p.ID)
	require.NoError(t, err)
	assert.Equal(t, []Share{{Kind: SharedWithPerson, ID: w.ben.ID(), Name: "ben", Beyond: true}}, s.Shares)
}

func TestAPageSomeoneElseOpensIsInUse(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	w.share(t, p, ShareWith{Person: w.ben}, false)
	w.at = w.at.Add(100 * 24 * time.Hour)
	require.NoError(t, w.Sweep(t.Context(), w.at))
	require.True(t, w.listed(t)[0].Archived)
	_, err := w.opens(t, w.ben, p.ID)
	require.NoError(t, err)
	assert.False(t, w.listed(t)[0].Archived)
}

func TestFindingSomeoneToShareWith(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	_, err := w.db.Exec(t.Context(), `INSERT INTO users (username, name, active) VALUES
		('ben2@example.com', 'Ben', true), ('gone@example.com', 'Bennet', false), ('x@example.com', 'Ruben_Q', true), ('benno@example.com', '', true)`)
	require.NoError(t, err)
	w.team(t, "Bench")
	names := func(q string) []string {
		found, err := w.Find(t.Context(), w.ana, p.ID, q)
		require.NoError(t, err)
		out := []string{}
		for _, f := range found {
			out = append(out, f.Kind+" "+f.Name+" "+f.Username)
		}
		return out
	}
	assert.ElementsMatch(t, []string{"user ben ben", "user Ben ben2", "team Bench ", "user benno ", "user Ruben_Q "}, names("BEN"))
	for _, q := range []string{"", "b", "  b ", "%%", "__", "example.com", "anonymous", "ana"} {
		assert.Empty(t, names(q), q)
	}
	_, err = w.db.Exec(t.Context(), `INSERT INTO users (username, name, active) VALUES ('d1', 'dora@one.example', true), ('d2', 'dora@two.example', true), ('d3', 'Dina＠one.example', true)`)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"user dora d1", "user dora d2"}, names("dora"), "two that read alike are told apart")
	assert.Equal(t, []string{"user Dina "}, names("dina"))
	for _, q := range []string{"one", "two", "a@o", "dora@"} {
		assert.Empty(t, names(q), q)
	}
	w.share(t, p, ShareWith{Person: w.ben}, false)
	assert.Contains(t, names("ben"), "user Ben ", "whoever has it already is not offered")
	assert.NotContains(t, names("ben"), "user ben ")
	_, err = w.Find(t.Context(), w.ana, p.ID, "be\x00n")
	require.NoError(t, err, "a character Postgres cannot hold finds what it does without it")
	_, err = w.Find(t.Context(), w.ben, p.ID, "ben")
	require.ErrorIs(t, err, ErrNotFound)
	for i := range 12 {
		person(t, w.db, "carol"+string(rune('a'+i)))
	}
	assert.Len(t, names("carol"), 8)

	assert.True(t, w.listed(t)[0].Shared)
	v, err := w.opens(t, w.ana, p.ID)
	require.NoError(t, err)
	assert.True(t, v.Shared)
	v, err = w.opens(t, w.ben, p.ID)
	require.NoError(t, err)
	assert.False(t, v.Shared, "who else sees it is for its owner")
}
