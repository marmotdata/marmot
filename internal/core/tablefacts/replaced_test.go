package tablefacts

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

type replacedBench struct {
	*bench
	people map[string]string
}

func newReplacedBench(t *testing.T, people ...string) *replacedBench {
	t.Helper()
	b := &replacedBench{newBench(t), map[string]string{}}
	for _, name := range people {
		id := uuid.NewString()
		b.exec(`INSERT INTO users (id, username, name, active) VALUES ($1, $2, $2, true)`, id, name)
		b.people[name] = id
	}
	return b
}

func (b *replacedBench) say(old, by *asset.Asset, who string) (bool, error) {
	b.Helper()
	b.now = b.now.Add(24 * time.Hour)
	return b.reader.SayReplaced(context.Background(), old, by, b.people[who], who)
}

func (b *replacedBench) said(old, by *asset.Asset, who string) bool {
	b.Helper()
	news, err := b.say(old, by, who)
	require.NoError(b, err)
	return news
}

func (b *replacedBench) read(sees Sees, assets ...*asset.Asset) map[string]*asset.Replaced {
	b.Helper()
	ids := make([]string, len(assets))
	for i, a := range assets {
		ids[i] = a.ID
	}
	out, err := b.reader.Replaced(context.Background(), sees, ids...)
	require.NoError(b, err)
	return out
}

func (b *replacedBench) of(a *asset.Asset) *asset.Replaced {
	b.Helper()
	return b.read(SeesAll(true), a)[a.ID]
}

func TestOnlyAnOwnerOrASecondPersonConfirmsThatATableIsReplaced(t *testing.T) {
	t.Parallel()
	b := newReplacedBench(t, "Ana", "Bob", "Cyd")
	free, owned, teams, left, next := b.table("free", "id integer"), b.table("owned", "id integer"), b.table("teams", "id integer"), b.table("left_behind", "id integer"), b.table("next", "id integer")
	b.exec(`INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, $2)`, owned.ID, b.people["Bob"])
	b.exec(`INSERT INTO teams (id, name) VALUES ('00000000-0000-0000-0000-0000000000aa', 'Shop')`)
	b.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ('00000000-0000-0000-0000-0000000000aa', $1, 'member', 'manual')`, b.people["Bob"])
	b.exec(`INSERT INTO asset_owners (asset_id, team_id) VALUES ($1, '00000000-0000-0000-0000-0000000000aa')`, teams.ID)

	assert.True(t, b.said(free, next, "Ana"))
	is := b.of(free)
	require.NotNil(t, is)
	assert.False(t, is.Confirmed)
	assert.Empty(t, is.Newer, "one person's word alone moves nothing")
	assert.Equal(t, "Replaced by next ("+*next.MRN+"), as Ana said on 21 December 2026, which nobody else has confirmed.", is.Line())
	assert.Equal(t, is.Line(), is.Advice())
	assert.False(t, b.said(free, next, "Ana"))
	assert.False(t, b.of(free).Confirmed, "saying it twice is no second person")
	assert.False(t, b.said(free, next, "Bob"))
	is = b.of(free)
	assert.Equal(t, "Replaced by next ("+*next.MRN+"), as Ana said on 21 December 2026 and Bob confirmed.", is.Line())
	assert.Equal(t, []string{next.ID}, is.Newer)

	for _, a := range []*asset.Asset{owned, teams} {
		assert.True(t, b.said(a, next, "Ana"))
		b.said(a, next, "Cyd")
		is = b.of(a)
		assert.False(t, is.Confirmed, "it has an owner, who alone confirms it")
		assert.Contains(t, is.Line(), "none of its owners has confirmed")
		for who, may := range map[string]bool{"Ana": false, "Cyd": false, "Bob": true} {
			got, err := b.reader.MayConfirm(t.Context(), a.ID, b.people[who], is)
			require.NoError(t, err)
			assert.Equal(t, may, got, who)
		}
		b.said(a, next, "Bob")
		assert.Equal(t, "Bob", b.of(a).ConfirmedBy)
		require.NoError(t, b.reader.TakeBackReplaced(t.Context(), a.ID))
		assert.Nil(t, b.of(a))
		assert.False(t, b.said(a, next, "Bob"), "an owner's own word is no news to the owners")
		assert.True(t, b.of(a).Confirmed)
		assert.Empty(t, b.of(a).ConfirmedBy)
	}

	b.exec(`INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, $2)`, left.ID, b.people["Cyd"])
	b.exec(`UPDATE users SET active = false WHERE id = $1`, b.people["Cyd"])
	b.said(left, next, "Ana")
	b.said(left, next, "Bob")
	assert.True(t, b.of(left).Confirmed, "whoever owned it is gone, so a second person answers for it")
}

func TestAnotherWordStartsAnew(t *testing.T) {
	t.Parallel()
	b := newReplacedBench(t, "Ana", "Bob")
	old, one, two := b.table("old", "id integer"), b.table("one", "id integer"), b.table("two", "id integer")
	b.said(old, one, "Ana")
	b.said(old, one, "Bob")
	assert.True(t, b.said(old, two, "Bob"))
	is := b.of(old)
	assert.Equal(t, two.ID, is.ID)
	assert.False(t, is.Confirmed)
	_, err := b.say(old, old, "Ana")
	assert.ErrorIs(t, err, ErrNotATable)
	topic := *one
	topic.Type = "Topic"
	_, err = b.say(old, &topic, "Ana")
	assert.ErrorIs(t, err, ErrNotATable)
}

func TestTablesThatReplaceEachOtherNeverLoop(t *testing.T) {
	t.Parallel()
	b := newReplacedBench(t, "Ana", "Bob")
	v1, v2, v3, v0 := b.table("v1", "id integer"), b.table("v2", "id integer"), b.table("v3", "id integer"), b.table("v0", "id integer")
	both := func(old, by *asset.Asset) {
		b.said(old, by, "Ana")
		b.said(old, by, "Bob")
	}
	both(v1, v2)
	both(v2, v3)
	b.said(v0, v1, "Ana")
	is := b.of(v1)
	assert.Equal(t, []string{v3.ID, v2.ID}, is.Newer)
	assert.Equal(t, "Replaced by v2 ("+*v2.MRN+"), as Ana said on 21 December 2026 and Bob confirmed. That one is replaced in turn by v3 ("+*v3.MRN+"), as Ana said on 23 December 2026 and Bob confirmed.", is.Line())
	assert.Empty(t, b.of(v0).Newer, "nobody confirmed the first step")
	assert.Equal(t, v3.ID, b.of(v0).Then.ID)

	_, err := b.say(v3, v1, "Ana")
	assert.ErrorIs(t, err, ErrSaidOpposite)
	assert.Nil(t, b.of(v3), "nothing of it is kept")

	// Two servers of an older release, or a merge, could still leave one
	b.exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source, measured_at) VALUES ($1, '', 'refused', jsonb_build_object('to', $2::text, 'mrn', $3::text, 'by', 'Ana'), 'replaced by', now())`, v3.ID, v1.ID, *v1.MRN)
	for range 20 {
		got := b.read(SeesAll(true), v0, v1, v2, v3)
		assert.Nil(t, got[v3.ID], "the word nobody confirmed gives way")
		assert.Equal(t, []string{v3.ID, v2.ID}, got[v1.ID].Newer)
		assert.Equal(t, v1.ID, got[v0.ID].ID)
	}
}

func TestWhatReplacesATableIsToldOnlyToThoseWhoMayViewIt(t *testing.T) {
	t.Parallel()
	b := newReplacedBench(t, "Ana", "Bob")
	v1, v2, v3 := b.table("v1", "id integer"), b.table("v2", "id integer"), b.table("v3", "id integer")
	for _, pair := range [][2]*asset.Asset{{v1, v2}, {v2, v3}} {
		b.said(pair[0], pair[1], "Ana")
		b.said(pair[0], pair[1], "Bob")
	}
	assert.Empty(t, b.read(SeesAll(false), v1, v2))
	assert.Nil(t, b.read(allBut(*v2.MRN), v1)[v1.ID], "nor is what lies behind it")
	got := b.read(allBut(*v3.MRN), v1, v2)
	assert.Nil(t, got[v2.ID])
	assert.Nil(t, got[v1.ID].Then)
	assert.Equal(t, []string{v2.ID}, got[v1.ID].Newer)
}

func TestWhatReplacesATableFollowsBoth(t *testing.T) {
	t.Parallel()
	b := newReplacedBench(t, "Ana")
	ctx := context.Background()
	old, by, heir := b.table("old", "id integer"), b.table("by", "id integer"), b.table("heir", "id integer")
	b.said(old, by, "Ana")

	require.NoError(t, b.assets.MoveMRN(ctx, by.ID, "mrn://asset/table/postgresql/db.shop.renamed", "renamed"))
	b.exec(`UPDATE assets SET name = 'renamed' WHERE id = $1`, by.ID)
	assert.Equal(t, "renamed", b.of(old).Name)
	require.NoError(t, b.assets.MoveMRN(ctx, old.ID, "mrn://asset/table/postgresql/db.shop.older", "renamed"))
	assert.NotNil(t, b.of(old))

	b.exec(`UPDATE assets SET is_stub = true WHERE id = $1`, by.ID)
	assert.Nil(t, b.of(old), "nothing is there but its name")
	b.exec(`UPDATE assets SET is_stub = false WHERE id = $1`, by.ID)
	assert.NotNil(t, b.of(old))

	_, err := b.assets.Merge(ctx, by.ID, heir.ID)
	require.NoError(t, err)
	assert.Equal(t, heir.ID, b.of(old).ID, "it is that one now")

	require.NoError(t, b.assets.Delete(ctx, heir.ID))
	assert.Nil(t, b.of(old))
	name := "heir"
	again, err := b.assets.Create(ctx, asset.CreateInput{Name: &name, MRN: heir.MRN, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "test"})
	require.NoError(t, err)
	require.NotEqual(t, heir.ID, again.ID)

	_, err = b.assets.PutAway(ctx, []string{"mrn://asset/table/postgresql/db.shop.older"})
	require.NoError(t, err)
	assert.Nil(t, b.of(old))

	b.said(again, b.table("last", "id integer"), "Ana")
	require.NoError(t, b.assets.Delete(ctx, again.ID))
	assert.Nil(t, b.of(again), "a table that somebody deletes leaves nothing")
}

func TestATableMergedIntoWhatReplacedItIsNotReplaced(t *testing.T) {
	t.Parallel()
	b := newReplacedBench(t, "Ana")
	old, by := b.table("old", "id integer"), b.table("by", "id integer")
	b.said(old, by, "Ana")
	_, err := b.assets.Merge(t.Context(), old.ID, by.ID)
	require.NoError(t, err)
	assert.Nil(t, b.of(by))
}

func TestWhatPeopleSayOfATableIsNoLineOfIt(t *testing.T) {
	t.Parallel()
	b := newReplacedBench(t, "Ana")
	old, by := b.table("old", "id integer"), b.table("by", "id integer")
	b.exec(`INSERT INTO shop.old SELECT n FROM generate_series(1, 20) n`)
	b.check()
	before := b.facts(old)
	b.said(old, by, "Ana")
	assert.Equal(t, before, b.facts(old))
	b.check()
	assert.NotNil(t, b.of(old), "a run leaves it")
}

func TestTheReaderIsOptional(t *testing.T) {
	var none *Reader
	got, err := none.Replaced(t.Context(), SeesAll(true), "a")
	assert.NoError(t, err)
	assert.Nil(t, got)
	assert.NoError(t, none.TakeBackReplaced(t.Context(), "a"))
}
