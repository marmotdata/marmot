package datapage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
)

// post is an inbox for several sweeps at once. before runs ahead of every notice, inside the sweep.
type post struct {
	mu     sync.Mutex
	told   []notification.CreateNotificationInput
	before func(in notification.CreateNotificationInput) error
}

func (p *post) CreateSync(_ context.Context, in notification.CreateNotificationInput) (int, error) {
	if p.before != nil {
		if err := p.before(in); err != nil {
			return 0, err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.told = append(p.told, in)
	return 1, nil
}

// to is the titles a person was sent.
func (p *post) to(owner string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, in := range p.told {
		if in.Recipients[0].ID == owner {
			out = append(out, in.Title)
		}
	}
	return out
}

func (w *world) posting(p *post) *post {
	w.deps.Notifier = p
	return p
}

// another is one more page of a person, from an answer of its own.
func (w *world) another(t *testing.T, owner auth.Principal, from int64, title string) string {
	t.Helper()
	d := w.draft()
	d.MadeFrom, d.Title = from, title
	id, err := w.Make(t.Context(), owner, d)
	require.NoError(t, err)
	return id
}

func (w *world) archived(t *testing.T, id string) bool {
	t.Helper()
	var yes bool
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT archived_at IS NOT NULL FROM pages WHERE id = $1`, id).Scan(&yes))
	return yes
}

func (w *world) pages(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT count(*) FROM pages`).Scan(&n))
	return n
}

func TestTesterEachStepComesAtItsExactMoment(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	opened, tick := w.at, time.Microsecond
	sweep := func(at time.Time) {
		w.at = at
		require.NoError(t, w.Sweep(t.Context(), at))
	}
	sweep(opened.Add(90*aDay - tick))
	assert.False(t, w.archived(t, p.ID))
	archived := opened.Add(90 * aDay)
	sweep(archived)
	assert.True(t, w.archived(t, p.ID))
	sweep(archived.Add(23*aDay - tick))
	assert.Len(t, w.in.told, 1)
	sweep(archived.Add(23 * aDay))
	assert.Len(t, w.in.told, 2)
	sweep(archived.Add(31*aDay - tick))
	assert.Equal(t, 1, w.pages(t))
	sweep(archived.Add(31 * aDay))
	assert.Zero(t, w.pages(t))
}

func TestTesterSweepsAtOnceTellEveryOwnerOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	in := w.posting(&post{})
	var owners []auth.Principal
	for i := range 30 {
		o := person(t, w.db, fmt.Sprintf("p%d", i))
		owners = append(owners, o)
		w.fill(t, o.ID(), 1)
		w.fill(t, o.ID(), 1)
	}
	for n, at := range []time.Time{w.at.Add(90 * aDay), w.at.Add(113 * aDay), w.at.Add(121 * aDay)} {
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { assert.NoError(t, w.Sweep(t.Context(), at)) })
		}
		wg.Wait()
		for _, o := range owners {
			assert.Len(t, in.to(o.ID()), min(n+1, 2))
		}
	}
	assert.Zero(t, w.pages(t))
}

// The owner does something with the page at the very moment a sweep is archiving, warning about or deleting it.
func TestTesterUsingAPageDuringASweepKeepsIt(t *testing.T) {
	t.Parallel()
	use := map[string]func(w *world, p *Page) error{
		"open": func(w *world, p *Page) error { _, err := w.Open(context.Background(), w.ana, p.ID); return err },
		"edit": func(w *world, p *Page) error {
			if err := w.Edit(context.Background(), w.ana, p.ID, Edit{Version: p.Version, Title: "Mine", Parts: []PartEdit{at(1)}}); err != nil {
				return err
			}
			_, err := w.Open(context.Background(), w.ana, p.ID)
			return err
		},
		"refresh": func(w *world, p *Page) error {
			if err := w.Refresh(context.Background(), w.ana, p.ID, p.Version); err != nil {
				return err
			}
			_, err := w.Open(context.Background(), w.ana, p.ID)
			return err
		},
		"undo": func(w *world, p *Page) error {
			if err := w.Undo(context.Background(), w.ana, p.ID, p.Version); err != nil {
				return err
			}
			_, err := w.Open(context.Background(), w.ana, p.ID)
			return err
		},
	}
	for name, act := range use {
		for _, days := range []int{90, 113} {
			t.Run(fmt.Sprintf("%s on day %d", name, days), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
				in := w.posting(&post{})
				p := w.make(t)
				require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "Two", Parts: []PartEdit{at(0), at(1)}}))
				p = w.get(t, p.ID)
				opened := w.at
				if days == 113 {
					w.after(t, opened, 90)
				}
				w.at = opened.Add(time.Duration(days) * aDay)
				done := make(chan error, 1)
				in.before = func(notification.CreateNotificationInput) error {
					go func() { done <- act(w, p) }()
					time.Sleep(100 * time.Millisecond)
					return nil
				}
				require.NoError(t, w.Sweep(t.Context(), w.at))
				require.NoError(t, <-done)
				in.before = nil
				assert.False(t, w.archived(t, p.ID))
				again := w.at
				w.after(t, again, 89)
				assert.False(t, w.archived(t, p.ID))
				assert.Equal(t, 1, w.pages(t))
			})
		}
	}
	t.Run("delete", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		in := w.posting(&post{})
		p := w.make(t)
		w.at = w.at.Add(90 * aDay)
		done := make(chan error, 1)
		in.before = func(notification.CreateNotificationInput) error {
			go func() { done <- w.Delete(context.Background(), w.ana.ID(), p.ID) }()
			time.Sleep(100 * time.Millisecond)
			return nil
		}
		require.NoError(t, w.Sweep(t.Context(), w.at))
		require.NoError(t, <-done)
		assert.Zero(t, w.pages(t))
	})
}

func TestTesterOneInboxThatFailsHoldsUpNobodyElse(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	in := w.posting(&post{})
	mine, his := w.another(t, w.ana, 7, "a"), w.another(t, w.ben, 7, "b")
	opened := w.at
	in.before = func(n notification.CreateNotificationInput) error {
		if n.Recipients[0].ID == w.ana.ID() {
			return errors.New("no room")
		}
		return nil
	}
	for _, days := range []int{90, 113, 121} {
		w.at = opened.Add(time.Duration(days) * aDay)
		_ = w.Sweep(t.Context(), w.at)
		assert.False(t, w.archived(t, mine))
	}
	assert.Len(t, in.to(w.ben.ID()), 2)
	assert.Equal(t, 1, w.pages(t), "his %s went, mine %s stays", his, mine)
	in.before = nil
	require.NoError(t, w.Sweep(t.Context(), w.at))
	assert.Len(t, in.to(w.ana.ID()), 1)
}

func TestTesterTitlesOfAnyKindFitANotice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	prefs := &wants{db: w.db}
	svc := notification.NewService(notification.NewPostgresRepository(w.db), nil, notification.WithDB(w.db), notification.WithUserPreferencesProvider(prefs))
	titles := []string{
		strings.Repeat("W", 200), strings.Repeat("語", 200), strings.Repeat("👩‍👩‍👧‍👦", 28), "<b>bold</b> **stars** [link](https://example.com)", "“quoted” \\ %s %d", "a\u202eb\u200b",
	}
	for i, title := range titles {
		o := person(t, w.db, fmt.Sprintf("t%d", i))
		w.another(t, o, 7, title)
		w.deps.Notifier = svc
		at := w.at.Add(90 * aDay)
		require.NoError(t, w.Sweep(t.Context(), at), title)
		var got string
		require.NoError(t, w.db.QueryRow(t.Context(), `SELECT title FROM notifications WHERE user_id = $1`, o.ID()).Scan(&got))
		assert.True(t, strings.HasPrefix(got, "Your page “"), got)
		assert.True(t, strings.HasSuffix(got, "” was archived"), got)
	}
}

func TestTesterManyPagesAndOwners(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	in := w.posting(&post{})
	_, err := w.db.Exec(t.Context(), `
		WITH u AS (INSERT INTO users (username, name) SELECT 'm' || i, 'm' FROM generate_series(1, 1000) i RETURNING id),
		p AS (INSERT INTO pages (id, owner_id, current_version, last_version, last_viewed_at, created_at) SELECT gen_random_uuid(), u.id, 1, 1, $1, $1 FROM u, generate_series(1, 10) RETURNING id),
		k AS (SELECT gen_random_uuid() AS take, id FROM p),
		t AS (INSERT INTO page_takes (id, page_id, taken_at, class, results) SELECT take, id, $1, 'clean', '' FROM k RETURNING id, page_id)
		INSERT INTO page_versions (page_id, version, take_id, title, parts, created_at) SELECT page_id, 1, id, 'x', '', $1 FROM t`, w.at)
	require.NoError(t, err)
	for _, days := range []int{90, 113, 121} {
		start := time.Now()
		require.NoError(t, w.Sweep(t.Context(), w.at.Add(time.Duration(days)*aDay)))
		t.Logf("day %d: %s", days, time.Since(start))
	}
	assert.Zero(t, w.pages(t))
	assert.Len(t, in.told, 2000)
}

// After months off, a page is kept a week from its warning. The list must not give a day that has passed, since it says the page is deleted then unless it is opened.
func TestTesterTheListedDayOfDeletionIsNotInThePast(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.make(t)
	opened := w.at
	w.after(t, opened, 90)
	w.after(t, opened, 300)
	require.Len(t, w.in.told, 2)
	l := w.listed(t)
	require.Len(t, l, 1)
	assert.False(t, l[0].DeletedOn.Before(w.at), "the notice says %q while the list says %s", w.in.told[1].Message, l[0].DeletedOn.Format("2 January 2006"))
}

// The notice asks to open the page before a day. Whoever opens it on the evening before that day, where they are, has done as told.
func TestTesterOpeningBeforeTheDayNamedKeepsThePageWestOfGreenwich(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.at = time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	p := w.make(t)
	opened := w.at
	for _, days := range []int{90, 113, 120} {
		w.after(t, opened, days)
	}
	require.Contains(t, w.in.told[1].Message, "before 23 April 2027")
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	w.at = time.Date(2027, 4, 22, 22, 0, 0, 0, ny)
	_, err = w.Open(t.Context(), w.ana, p.ID)
	assert.NoError(t, err, "opened on 22 April at 22:00 in New York, a day named as before 23 April")
}

// Someone does as the notice says and opens the page, which cannot be read, such as while the server runs with a wrong key. That is no reason to delete it.
func TestTesterOpeningAPageThatCannotBeReadCountsAsOpening(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	opened := w.at
	w.after(t, opened, 90)

	right := w.seal
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	w.seal, err = newSealer(enc)
	require.NoError(t, err)
	w.at = opened.Add(100 * aDay)
	_, err = w.Open(t.Context(), w.ana, p.ID)
	require.ErrorIs(t, err, ErrUnreadable)
	for _, days := range []int{113, 121} {
		w.after(t, opened, days)
	}
	w.seal = right
	assert.Equal(t, 1, w.pages(t), "deleted as never opened, though its owner opened it on day 100")
}

// A server started without its key can show nobody a page, so it must not hold against them that nobody opened one.
func TestTesterAServerWithoutItsKeyDeletesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.make(t)
	opened := w.at
	bare, err := New(Deps{DB: w.db, Notifier: w.in})
	require.NoError(t, err)
	require.False(t, bare.Available())
	for _, days := range []int{90, 113, 121} {
		require.NoError(t, bare.Sweep(t.Context(), opened.Add(time.Duration(days)*aDay)))
	}
	assert.Equal(t, 1, w.pages(t), "deleted while there was no way to open it")
	for _, n := range w.in.told {
		assert.NotContains(t, n.Message, "pen it", "asks for what cannot be done")
	}
}

// wants reads what people switched off, as the server does.
type wants struct{ db *pgxpool.Pool }

func (p *wants) GetNotificationPreferences(ctx context.Context, id string) (map[string]bool, error) {
	all, err := p.GetNotificationPreferencesBatch(ctx, []string{id})
	return all[id], err
}

func (p *wants) GetNotificationPreferencesBatch(ctx context.Context, ids []string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	for _, id := range ids {
		var prefs map[string]bool
		if err := p.db.QueryRow(ctx, `SELECT COALESCE(preferences->'notifications', '{}'::jsonb) FROM users WHERE id::text = $1`, id).Scan(&prefs); err != nil {
			return nil, err
		}
		out[id] = prefs
	}
	return out, nil
}

// fullInbox is the notification tables while the database takes no notices.
type fullInbox struct {
	notification.Repository
	mu   sync.Mutex
	fail bool
	lost int
}

func (r *fullInbox) CreateBatch(ctx context.Context, to map[string]notification.Recipient, in notification.CreateNotificationInput, size int) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		r.lost++
		return 0, errors.New("no room")
	}
	return r.Repository.CreateBatch(ctx, to, in, size)
}

func (w *world) received(t *testing.T, owner string) int {
	t.Helper()
	var n int
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT count(*) FROM notifications WHERE user_id = $1`, owner).Scan(&n))
	return n
}

func (w *world) realInbox(t *testing.T) *fullInbox {
	t.Helper()
	repo := &fullInbox{Repository: notification.NewPostgresRepository(w.db)}
	svc := notification.NewService(repo, nil, notification.WithDB(w.db), notification.WithUserPreferencesProvider(&wants{db: w.db}))
	svc.Start(context.Background())
	t.Cleanup(svc.Stop)
	w.deps.Notifier = svc
	return repo
}

func TestTesterTheRealInboxGetsBothNotices(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.realInbox(t)
	p := w.make(t)
	opened := w.at
	w.after(t, opened, 90)
	require.Eventually(t, func() bool { return w.received(t, w.ana.ID()) == 1 }, 5*time.Second, 10*time.Millisecond)
	var link string
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT data->>'link' FROM notifications`).Scan(&link))
	assert.Equal(t, "/pages/"+p.ID, link)
	w.after(t, opened, 113)
	require.Eventually(t, func() bool { return w.received(t, w.ana.ID()) == 2 }, 5*time.Second, 10*time.Millisecond)
	w.after(t, opened, 121)
	assert.Zero(t, w.pages(t))
}

// The real service queues a notice and answers at once, so it says nothing of one it could not deliver.
func TestTesterNoPageIsDeletedWhenTheRealInboxTookNoNotice(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	repo := w.realInbox(t)
	repo.fail = true
	w.make(t)
	opened := w.at
	for _, days := range []int{90, 113, 121} {
		w.at = opened.Add(time.Duration(days) * aDay)
		_ = w.Sweep(t.Context(), w.at)
		time.Sleep(100 * time.Millisecond)
	}
	assert.Zero(t, w.received(t, w.ana.ID()))
	assert.Equal(t, 1, w.pages(t), "deleted, and its owner never got a notice")
}

// Whoever switched system notices off is told nothing, so their page stays in the archive, with no day it is deleted. Once they switch them on, they are told and have their week.
func TestTesterSomeoneWhoSwitchedNoticesOffLosesNoPageUntold(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.realInbox(t)
	prefer := func(on string) {
		_, err := w.db.Exec(t.Context(), `UPDATE users SET preferences = jsonb_build_object('notifications', jsonb_build_object('system', $2::boolean)) WHERE id = $1`, w.ana.ID(), on)
		require.NoError(t, err)
	}
	prefer("false")
	w.make(t)
	opened := w.at
	for _, days := range []int{90, 113, 121, 400} {
		w.after(t, opened, days)
		l := w.listed(t)
		require.Len(t, l, 1, "deleted, and its owner was told nothing")
		assert.True(t, l[0].Archived)
		assert.Nil(t, l[0].DeletedOn)
	}
	assert.Zero(t, w.received(t, w.ana.ID()))

	prefer("true")
	w.after(t, opened, 401)
	assert.Equal(t, 1, w.received(t, w.ana.ID()))
	assert.NotNil(t, w.listed(t)[0].DeletedOn)
	w.after(t, opened, 408)
	assert.Equal(t, 1, w.pages(t))
	w.after(t, opened, 409)
	assert.Zero(t, w.pages(t))
}

func TestTesterAnOwnerWhoIsGoneHoldsUpNobody(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	gone := auth.NewUserPrincipal(&user.User{ID: uuid.NewString(), Username: "gone"})
	w.fill(t, gone.ID(), 1)
	w.make(t)
	opened := w.at
	for _, days := range []int{90, 113, 121} {
		w.after(t, opened, days)
	}
	assert.Zero(t, w.pages(t))
	assert.Len(t, w.in.told, 2)
}

// A page is stopped from being refreshed twice by a claim. Archiving in the middle of one must neither end it nor lose its result.
func TestTesterASweepInTheMiddleOfARefresh(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	opened := w.at
	w.at = opened.Add(121 * aDay)
	w.q.wait = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- w.Refresh(context.Background(), w.ana, p.ID, p.Version) }()
	require.Eventually(t, func() bool { return w.q.count() == 3 }, 5*time.Second, 5*time.Millisecond)
	require.NoError(t, w.Sweep(t.Context(), w.at))
	close(w.q.wait)
	require.NoError(t, <-done)
	got := w.get(t, p.ID)
	assert.Equal(t, 2, got.Version)
	assert.False(t, w.archived(t, p.ID))
}
