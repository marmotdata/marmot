package datapage

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// fill gives a person one more page, whose results take n bytes.
func (w *world) fill(t *testing.T, ownerID string, n int64) {
	t.Helper()
	page, take := uuid.NewString(), uuid.NewString()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO pages (id, owner_id, current_version, last_version, last_viewed_at, created_at) VALUES ($1, $2, 1, 1, $3, $3)`, []any{page, ownerID, w.at}},
		{`INSERT INTO page_takes (id, page_id, taken_at, class, results) VALUES ($1, $2, $3, 'clean', convert_to(repeat('x', $4), 'UTF8'))`, []any{take, page, w.at, n}},
		{`INSERT INTO page_versions (page_id, version, take_id, title, parts, created_at) VALUES ($1, 1, $2, 'x', '', $3)`, []any{page, take, w.at}},
	} {
		_, err := w.db.Exec(t.Context(), q.sql, q.args...)
		require.NoError(t, err)
	}
}

// stored is the bytes a person's results take, and those of what their pages say.
func (w *world) stored(t *testing.T, ownerID string) (takes, parts int64) {
	t.Helper()
	require.NoError(t, w.db.QueryRow(t.Context(), `
		SELECT (SELECT COALESCE(sum(octet_length(t.results)), 0) FROM page_takes t JOIN pages p ON p.id = t.page_id WHERE p.owner_id = $1),
			(SELECT COALESCE(sum(octet_length(v.parts)), 0) FROM page_versions v JOIN pages p ON p.id = v.page_id WHERE p.owner_id = $1)`, ownerID).Scan(&takes, &parts))
	return takes, parts
}

// The words were written for the 24th. The rows changed on the 25th and came back unchanged on the 26th, which says nothing of whether they are those of the 24th.
func TestTesterWordsKeepTheirDateWhenChangedRowsComeBackTheSame(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.draft()
	d.Words = "42 parcels are late, and Leeds has the most."
	id, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	written := w.at

	w.q.set(byDepot, []any{"Leeds", int64(2)}, []any{"Hull", int64(40)})
	p := w.refresh(t, w.get(t, id))
	require.Empty(t, p.Parts[0].Stale)
	require.True(t, written.Equal(p.Parts[0].WrittenFor))

	p = w.refresh(t, p)
	assert.Equal(t, written, p.Parts[0].WrittenFor.UTC(), "words written for other rows now claim to be written for today's")
}

// The words speak of the table by depot, which was taken off, so a refresh does not read it.
func TestTesterWordsKeepTheirDateWhenWhatTheySpeakOfIsNotReadAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.draft()
	d.Words = "42 parcels are late, and Leeds has the most."
	id, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	written := w.at
	require.NoError(t, w.Edit(t.Context(), w.ana, id, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(0), at(1)}}))

	w.q.set(byDepot, []any{"Leeds", int64(2)}, []any{"Hull", int64(40)})
	p := w.refresh(t, w.get(t, id))
	assert.Equal(t, written, p.Parts[0].WrittenFor.UTC(), "words claim to be written for figures one of which was not read")
}

// groupedReader is digitReader for figures with commas.
type groupedReader struct{ digitReader }

var grouped = regexp.MustCompile(`\d[\d,]*`)

func (r groupedReader) Unheld(text, _ string, results []Result) []string {
	var out []string
	for _, f := range grouped.FindAllString(text, -1) {
		if len(r.digitReader.Unheld(strings.ReplaceAll(f, ",", ""), "", results)) > 0 {
			out = append(out, f)
		}
	}
	return out
}

// A figure is given back by Unheld as the text writes it, so the same false figure written another way is not found among the stale ones.
func TestTesterAStaleFigureWrittenAnotherWayStaysHidden(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.deps.Reader = groupedReader{}
	w.q.set(overall, []any{int64(1042)})
	d := w.draft()
	d.Words = "1,042 parcels are late."
	id, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	w.q.set(overall, []any{int64(7)})
	p := w.refresh(t, w.get(t, id))
	require.Equal(t, []string{"1,042"}, p.Parts[0].Stale)

	require.NoError(t, w.Edit(t.Context(), w.ana, id, Edit{Version: p.Version, Title: "x", Parts: []PartEdit{says(0, "1042 parcels are late."), at(1)}}))
	assert.NotEmpty(t, w.get(t, id).Parts[0].Stale, "1042 is shown over a result of 7, dated as read with it")
}

// A double click on Make a page with one place left.
func TestTesterTheSameAnswerTwiceAtOnceInTheLastPlace(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for range maxPages - 1 {
		w.fill(t, w.ana.ID(), 1)
	}
	w.q.wait = make(chan struct{})
	type made struct {
		id  string
		err error
	}
	done := make(chan made, 2)
	for range 2 {
		go func() {
			id, err := w.Make(t.Context(), w.ana, w.draft())
			done <- made{id, err}
		}()
	}
	require.Eventually(t, func() bool { return w.q.count() == 2 }, 5*time.Second, 5*time.Millisecond)
	close(w.q.wait)
	a, b := <-done, <-done
	require.NoError(t, a.err)
	require.NoError(t, b.err)
	assert.Equal(t, a.id, b.id)
}

// Everyone who has not signed in shares one user, so a page of theirs is open to all of them.
func TestTesterOnlyAPersonOwnsAPage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for name, who := range map[string]auth.Principal{
		"anonymous": auth.NewUserPrincipal(&user.User{ID: uuid.Nil.String(), Username: "anonymous"}),
		"operator":  auth.NewOperatorPrincipal(),
	} {
		t.Run(name, func(t *testing.T) {
			before := w.q.count()
			d := w.draft()
			d.MadeFrom = 0
			_, err := w.Make(t.Context(), who, d)
			assert.Error(t, err)
			assert.Equal(t, before, w.q.count(), "queries ran for a page that could not be kept")
		})
	}
}

func TestTesterWordsCountTowardsWhatAPersonMayKeep(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	takes, parts := w.stored(t, w.ana.ID())
	w.fill(t, w.ana.ID(), maxPersonBytes-takes-parts)

	for range keptVersions {
		edits := []PartEdit{}
		for range maxParts {
			var b strings.Builder
			for range maxWords {
				b.WriteRune(rune(0x4E00 + rand.IntN(20000))) //nolint:gosec // any text does
			}
			text := b.String()
			edits = append(edits, PartEdit{Text: &text})
		}
		if err := w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: "x", Parts: edits}); err != nil {
			require.ErrorIs(t, err, ErrTooMuchStored)
			break
		}
		p = w.get(t, p.ID)
	}
	takes, parts = w.stored(t, w.ana.ID())
	assert.LessOrEqual(t, takes+parts, int64(maxPersonBytes), "one page's words took %d bytes more", parts)
}

// A page keeps two results, so a third takes the place of one, and the person ends with no more than they had.
func TestTesterARefreshThatNeedsNoMoreRoomIsNotRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	rows := make([][]any, 1000)
	for i := range rows {
		rows[i] = []any{uuid.NewString(), int64(i)}
	}
	w.q.set(byDepot, rows...)
	p := w.refresh(t, w.make(t))
	takes, _ := w.stored(t, w.ana.ID())
	w.fill(t, w.ana.ID(), maxPersonBytes-takes-1000)

	require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, p.Version))
	takes, _ = w.stored(t, w.ana.ID())
	assert.LessOrEqual(t, takes, int64(maxPersonBytes))
}

func TestTesterTwoPeopleAtOnceStayUnderTheInstanceBound(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const some = 1000
	for i := range 8 {
		n := int64(maxTotalBytes / 8)
		if i == 0 {
			n -= some
		}
		w.fill(t, uuid.NewString(), n)
	}
	ctx := t.Context()
	done := make(chan error, 2)
	var changing atomic.Int32
	for _, who := range []auth.Principal{w.ana, w.ben} {
		go func() {
			done <- within(ctx, w.db, who.ID(), func(tx pgx.Tx) error {
				assert.Equal(t, int32(1), changing.Add(1), "one change waits for the other")
				defer changing.Add(-1)
				page := uuid.NewString()
				if _, err := tx.Exec(ctx, `INSERT INTO pages (id, owner_id, current_version, last_version, last_viewed_at, created_at) VALUES ($1, $2, 1, 1, now(), now())`, page, who.ID()); err != nil {
					return err
				}
				time.Sleep(200 * time.Millisecond)
				return insertTake(ctx, tx, page, takeRow{id: uuid.NewString(), takenAt: w.at, class: "clean", results: make([]byte, some)})
			})
		}()
	}
	refused := 0
	for range 2 {
		if err := <-done; err != nil {
			require.ErrorIs(t, err, ErrInstanceFull)
			refused++
		}
	}
	assert.Equal(t, 1, refused)
	var total int64
	require.NoError(t, w.db.QueryRow(ctx, `SELECT sum(octet_length(results)) FROM page_takes`).Scan(&total))
	assert.LessOrEqual(t, total, int64(maxTotalBytes))
}

// Someone with no room left can press Make as often as they like, and each time the source answers for nothing.
func TestTesterNoQueryRunsForAPageThereIsNoRoomFor(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for range maxPages {
		w.fill(t, w.ana.ID(), 1)
	}
	_, err := w.Make(t.Context(), w.ana, w.draft())
	require.ErrorIs(t, err, ErrTooManyPages)
	assert.Zero(t, w.q.count())
}

func TestTesterAnIdInAnotherFormIsNotAnError(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	_, err := w.Open(t.Context(), w.ana, "urn:uuid:"+p.ID)
	if err != nil {
		require.ErrorIs(t, err, ErrNotFound)
	}
	if err := w.Delete(t.Context(), w.ana.ID(), "urn:uuid:"+p.ID); err != nil {
		require.ErrorIs(t, err, ErrNotFound)
	}
}

// The results are sealed; when they were read and whose they are is not.
func TestTesterADatabaseWriterNeitherRedatesNorHandsOverAPage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	_, err := w.db.Exec(t.Context(), `UPDATE page_takes SET taken_at = taken_at + interval '30 days' WHERE page_id = $1`, p.ID)
	require.NoError(t, err)
	_, err = w.Open(t.Context(), w.ana, p.ID)
	assert.Error(t, err, "old figures open under a new date")

	_, err = w.db.Exec(t.Context(), `UPDATE page_takes SET taken_at = $2 WHERE page_id = $1`, p.ID, p.TakenAt)
	require.NoError(t, err)
	_, err = w.db.Exec(t.Context(), `UPDATE pages SET owner_id = $2 WHERE id = $1`, p.ID, w.ben.ID())
	require.NoError(t, err)
	_, err = w.Open(t.Context(), w.ben, p.ID)
	assert.Error(t, err, "ana's page opens for ben")
}
