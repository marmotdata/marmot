package datapage

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	byDepot = "SELECT depot, count(*) AS parcels FROM parcels GROUP BY depot"
	overall = "SELECT count(*) AS parcels FROM parcels"
)

// fakeQueries answers each statement from a map and counts what ran.
type fakeQueries struct {
	mu      sync.Mutex
	rows    map[string][][]any
	columns map[string][]string
	fail    map[string]error
	ran     []dataquery.QueryInput
	wait    chan struct{}
	// refused are the ids of people who may query nothing, and gone is set once the source is taken out
	refused map[string]bool
	gone    bool
	// whole is what the query service says of a plan that leaves out a table.
	whole bool
}

func (f *fakeQueries) Admits(_ context.Context, p auth.Principal) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.refused[p.ID()]
}

func (f *fakeQueries) MayRead(ctx context.Context, p auth.Principal, source string, resources []string) (bool, error) {
	if !f.Admits(ctx, p) {
		return false, nil
	}
	if f.gone {
		return false, dataquery.ErrSourceNotFound
	}
	need := []string{"mrn://asset/postgresql/table/parcels"}
	if f.whole {
		need = append(need, dataquery.SourceMRN("depots"))
	}
	return source == "depots" && slices.Equal(resources, need), nil
}

func (f *fakeQueries) Query(ctx context.Context, _ auth.Principal, in dataquery.QueryInput, client string) (*dataquery.QueryResult, error) {
	f.mu.Lock()
	f.ran = append(f.ran, in)
	wait, err := f.wait, f.fail[in.Statement]
	out := &dataquery.QueryResult{QueryID: fmt.Sprintf("q%d-%s", len(f.ran), client), Rows: f.rows[in.Statement], ReferencedMRNs: []string{"mrn://asset/postgresql/table/parcels"}, WholeSource: f.whole}
	for _, c := range f.columns[in.Statement] {
		out.Columns = append(out.Columns, dataquery.QueryColumn{Name: c})
	}
	f.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	out.RowCount = int64(len(out.Rows))
	return out, nil
}

func (f *fakeQueries) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ran)
}

func (f *fakeQueries) set(statement string, rows ...[]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[statement] = rows
}

type fixedClass sensitivity.Class

func (c fixedClass) Classify(_ context.Context, o sensitivity.Origin) sensitivity.Held {
	return sensitivity.Held{Class: sensitivity.Class(c), Why: "Read " + strings.Join(o.Columns, ",")}
}

var digits = regexp.MustCompile(`\d+`)

type digitReader struct{}

func (digitReader) Again(q Query) Query { return q }

// Changed compares results of one cell.
func (digitReader) Changed(before, now Result) (string, bool) {
	if len(before.Rows) != 1 || len(now.Rows) != 1 || len(before.Columns) != 1 {
		return "", false
	}
	return before.Rows[0][0], before.Rows[0][0] != now.Rows[0][0]
}

// Unheld is every number of a text that no cell is.
func (digitReader) Unheld(text, _ string, results []Result) []string {
	var out []string
	for _, n := range digits.FindAllString(text, -1) {
		if !slices.ContainsFunc(results, func(r Result) bool {
			return slices.ContainsFunc(r.Rows, func(row []string) bool { return slices.Contains(row, n) })
		}) {
			out = append(out, n)
		}
	}
	return out
}

type world struct {
	cat *fakeCatalog
	*Service
	db  *pgxpool.Pool
	q   *fakeQueries
	at  time.Time
	in  *inbox
	ana auth.Principal
	ben auth.Principal
}

// fakeCatalog names the columns of every statement the same.
type fakeCatalog struct {
	listed []string
	labels []Label
	err    error
}

var usual = []string{"parcels.depot", "parcels.late"}

func (*fakeCatalog) Units(context.Context, string, []string, []string) []string { return nil }
func (c *fakeCatalog) Said(context.Context, string, []string, []string) (Said, error) {
	return Said{Listed: c.listed, Labels: c.labels}, c.err
}

func newWorld(t *testing.T) *world {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	w := &world{db: pgtest.TempDB(t), at: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), in: &inbox{}, cat: &fakeCatalog{listed: usual}}
	w.q = &fakeQueries{
		rows:    map[string][][]any{byDepot: {{"Leeds", int64(40)}, {"Hull", int64(2)}}, overall: {{int64(42)}}},
		columns: map[string][]string{byDepot: {"depot", "parcels"}, overall: {"parcels"}},
		fail:    map[string]error{},
	}
	w.Service, err = New(Deps{DB: w.db, Encryptor: enc, Queries: w.q, Classifier: fixedClass(sensitivity.Clean), Reader: digitReader{}, Notifier: w.in, Catalog: w.cat})
	require.NoError(t, err)
	w.now = func() time.Time { return w.at }
	w.deps.Person = func(_ context.Context, id string) (auth.Principal, error) {
		if id != w.ana.ID() {
			return w.ben, nil
		}
		return w.ana, nil
	}
	w.ana, w.ben = person(t, w.db, "ana"), person(t, w.db, "ben")
	return w
}

func person(t *testing.T, db *pgxpool.Pool, name string) auth.Principal {
	t.Helper()
	var id string
	require.NoError(t, db.QueryRow(context.Background(), `INSERT INTO users (username, name) VALUES ($1, $1) RETURNING id::text`, name).Scan(&id))
	return auth.NewUserPrincipal(&user.User{ID: id, Username: name, Name: name})
}

func (w *world) draft() Draft {
	return Draft{
		Title: "How many parcels are late?", MadeFrom: 7, Words: "42 parcels are late, 40 of them at Leeds.", WrittenFor: w.at.Add(-time.Hour),
		Holds:   sensitivity.Held{Class: sensitivity.Clean},
		Queries: []Query{{Source: "depots", Statement: overall}, {Source: "depots", Statement: byDepot, Chart: &Chart{Kind: "bar", X: "depot", Y: "parcels"}}},
		Same:    func([]Result) (bool, bool) { return true, true },
	}
}

func (w *world) make(t *testing.T) *Page {
	t.Helper()
	id, err := w.Make(t.Context(), w.ana, w.draft())
	require.NoError(t, err)
	return w.get(t, id)
}

func (w *world) get(t *testing.T, id string) *Page {
	t.Helper()
	v, err := w.Open(t.Context(), w.ana, id)
	require.NoError(t, err)
	return v.Page
}

// refresh moves the clock on and refreshes.
func (w *world) refresh(t *testing.T, p *Page) *Page {
	t.Helper()
	w.at = w.at.Add(24 * time.Hour)
	require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, p.Version))
	return w.get(t, p.ID)
}

func at(i int) PartEdit { return PartEdit{Part: &i} }

func says(i int, text string) PartEdit { return PartEdit{Part: &i, Text: &text} }

func TestMakingAPageRunsItsQueriesAndLookingAtItRunsNone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)

	assert.Equal(t, "How many parcels are late?", p.Title)
	require.Len(t, p.Parts, 3)
	assert.Equal(t, Part{Kind: KindWords, Text: "42 parcels are late, 40 of them at Leeds.", WrittenFor: w.at, Class: sensitivity.Clean}, p.Parts[0])
	assert.Equal(t, []Part{{Kind: KindResult}, {Kind: KindResult, Result: 1}}, p.Parts[1:])
	assert.Equal(t, [][]string{{"Leeds", "40"}, {"Hull", "2"}}, p.Results[1].Rows)
	assert.Equal(t, "q2-page", p.Results[1].QueryID)
	assert.True(t, w.at.Equal(p.TakenAt))
	assert.False(t, p.CanUndo)

	require.Equal(t, 2, w.q.count())
	assert.Equal(t, "page:"+p.ID, w.q.ran[0].Origin)
	assert.EqualValues(t, 1000, w.q.ran[0].MaxRows)
	for range 5 {
		w.get(t, p.ID)
	}
	_, err := w.List(t.Context(), w.ana.ID())
	require.NoError(t, err)
	assert.Equal(t, 2, w.q.count(), "looking at a page ran a query")
}

func TestOneAnswerMakesOnePage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: "Late parcels", Parts: []PartEdit{at(0), at(1)}}))
	edited := w.get(t, p.ID)
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: edited.Version, Title: "Late parcels", Parts: []PartEdit{says(0, edited.Parts[0].Text), at(1)}}))
	assert.Equal(t, edited.Version, w.get(t, p.ID).Version, "saving without a change is a step to undo")
	again, err := w.Make(t.Context(), w.ana, w.draft())
	require.NoError(t, err)
	assert.Equal(t, p.ID, again)
	assert.Equal(t, "Late parcels", w.get(t, p.ID).Title)
	assert.Equal(t, 2, w.q.count())

	var wg sync.WaitGroup
	ids := make([]string, 4)
	for i := range ids {
		wg.Go(func() {
			d := w.draft()
			d.MadeFrom = 8
			ids[i], _ = w.Make(t.Context(), w.ana, d)
		})
	}
	wg.Wait()
	assert.NotEmpty(t, ids[0])
	assert.Len(t, slices.Compact(ids), 1)
}

func TestNoPageWithoutEveryResult(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.q.fail[byDepot] = dataquery.ErrDenied
	_, err := w.Make(t.Context(), w.ana, w.draft())
	require.ErrorIs(t, err, dataquery.ErrDenied)
	var failed *QueryError
	require.ErrorAs(t, err, &failed)
	assert.Equal(t, "depots", failed.Source)

	d := w.draft()
	d.Queries[0].Statement = "DELETE FROM parcels"
	_, err = w.Make(t.Context(), w.ana, d)
	require.ErrorAs(t, err, &failed)

	pages, err := w.List(t.Context(), w.ana.ID())
	require.NoError(t, err)
	assert.Empty(t, pages)
}

func TestWordsWhoseFiguresAreGoneAreHiddenWhenAPageIsMade(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.q.set(overall, []any{int64(43)})
	d := w.draft()
	d.Same = func([]Result) (bool, bool) { return false, false }
	id, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	p := w.get(t, id)
	assert.Equal(t, []string{"42"}, p.Parts[0].Stale)
	assert.True(t, p.Parts[0].Hidden)
	assert.True(t, d.WrittenFor.Equal(p.Parts[0].WrittenFor))
}

func TestWordsKeepTheirDateWhenOneOfTheirFiguresCannotBeChecked(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	d := w.draft()
	d.Words = "42 parcels are late, of 900 this week."
	d.Same = func([]Result) (bool, bool) { return true, false }
	id, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	words := w.get(t, id).Parts[0]
	assert.Equal(t, []string{"900"}, words.Stale)
	assert.False(t, words.Hidden, "a figure from another lookup is no reason to hide an answer")
	assert.True(t, d.WrittenFor.Equal(words.WrittenFor))

	d.MadeFrom, d.Words = 8, "42 parcels are late."
	id, err = w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)
	assert.True(t, w.at.Equal(w.get(t, id).Parts[0].WrittenFor))
}

func TestOnlyTheOwnerReachesAPage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	ctx := t.Context()
	_, err := w.Open(ctx, w.ben, p.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, w.Edit(ctx, w.ben, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(0)}}), ErrNotFound)
	require.ErrorIs(t, w.Refresh(ctx, w.ben, p.ID, 1), ErrNotFound)
	require.ErrorIs(t, w.Undo(ctx, w.ben, p.ID, 1), ErrNotFound)
	require.ErrorIs(t, w.Delete(ctx, w.ben.ID(), p.ID), ErrNotFound)
	_, err = w.Open(ctx, w.ana, "not-an-id")
	require.ErrorIs(t, err, ErrNotFound)
	pages, err := w.List(ctx, w.ben.ID())
	require.NoError(t, err)
	assert.Empty(t, pages)
	// The same answer of another person is another page
	id, err := w.Make(ctx, w.ben, w.draft())
	require.NoError(t, err)
	assert.NotEqual(t, p.ID, id)
	assert.Equal(t, 4, w.q.count())
}

func TestEditingChangesWordsAndOrderAndNoResult(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	note := "Ask Hull why."
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: " Late \u202eparcels ", Parts: []PartEdit{at(2), {Text: &note}, says(0, "Leeds has 40.")}}))
	got := w.get(t, p.ID)
	assert.Equal(t, "Late parcels", got.Title)
	require.Len(t, got.Parts, 3)
	assert.Equal(t, 1, got.Parts[0].Result)
	assert.Equal(t, note, got.Parts[1].Text)
	assert.Empty(t, got.Parts[1].Class)
	assert.Equal(t, "Leeds has 40.", got.Parts[2].Text)
	assert.Equal(t, sensitivity.Clean, got.Parts[2].Class, "words a model wrote keep what it had read after an edit")
	assert.Equal(t, p.Results, got.Results)
	assert.True(t, got.CanUndo)

	bad, far := "x", 9
	for name, e := range map[string]Edit{
		"no title":        {Version: 2, Title: " ", Parts: []PartEdit{at(0)}},
		"no parts":        {Version: 2, Title: "x"},
		"a part twice":    {Version: 2, Title: "x", Parts: []PartEdit{at(0), at(0)}},
		"no such part":    {Version: 2, Title: "x", Parts: []PartEdit{{Part: &far}}},
		"text on results": {Version: 2, Title: "x", Parts: []PartEdit{{Part: new(int), Text: &bad}}},
		"nothing new":     {Version: 2, Title: "x", Parts: []PartEdit{{}}},
		"empty words":     {Version: 2, Title: "x", Parts: []PartEdit{says(1, "  ")}},
		"long words":      {Version: 2, Title: "x", Parts: []PartEdit{says(1, strings.Repeat("a", maxWords+1))}},
	} {
		require.ErrorIs(t, w.Edit(t.Context(), w.ana, p.ID, e), ErrInvalid, name)
	}
	require.ErrorIs(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(0)}}), ErrChanged)
	assert.Equal(t, 2, w.q.count())
}

func TestAnOwnersUnitStaysWithItsResult(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	i := slices.IndexFunc(p.Parts, func(part Part) bool { return part.Kind == KindResult })
	unit := func(p *Page, s string) error {
		parts := []PartEdit{}
		for n := range p.Parts {
			parts = append(parts, at(n))
		}
		parts[i].Unit = &s
		return w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: p.Title, Parts: parts})
	}
	for in, want := range map[string]string{"€": "EUR", "£": "GBP", "": "", "kg": "kg", "m²": "m²", "Stück": "Stück", "req/s": "req/s"} {
		require.NoError(t, unit(p, in), in)
		p = w.get(t, p.ID)
		require.NotNil(t, p.Parts[i].Unit)
		assert.Equal(t, want, *p.Parts[i].Unit)
	}
	kept := *p.Parts[i].Unit
	p = w.refresh(t, p)
	assert.Equal(t, kept, *p.Parts[i].Unit)
	for _, bad := range []string{"10", "x.example", "a unit", "<b>", "averylongunitname", "$ 5"} {
		require.ErrorIs(t, unit(p, bad), ErrUnit, bad)
	}
	words := slices.IndexFunc(p.Parts, func(part Part) bool { return part.Kind == KindWords })
	require.ErrorIs(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: "x", Parts: []PartEdit{{Part: &words, Unit: &kept}}}), ErrInvalid)
}

func TestUndoStepsBackAsFarAsResultsAreKept(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	require.ErrorIs(t, w.Undo(t.Context(), w.ana, p.ID, p.Version), ErrNothingToUndo)
	for i := range 3 {
		w.q.set(overall, []any{int64(50 + i)})
		p = w.refresh(t, p)
	}
	assert.Equal(t, "52", p.Results[0].Rows[0][0])
	require.True(t, p.CanUndo)
	require.ErrorIs(t, w.Undo(t.Context(), w.ana, p.ID, p.Version-1), ErrChanged)
	require.NoError(t, w.Undo(t.Context(), w.ana, p.ID, p.Version))
	back := w.get(t, p.ID)
	assert.Equal(t, "51", back.Results[0].Rows[0][0])
	assert.True(t, w.at.Add(-24*time.Hour).Equal(back.TakenAt), "the page shows the date of the figures it went back to")
	assert.False(t, back.CanUndo)

	// A number is not used twice, so what another tab still shows cannot pass for the page as it is
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: back.Version, Title: "New", Parts: []PartEdit{at(0)}}))
	assert.Greater(t, w.get(t, p.ID).Version, p.Version)

	for i := range 15 {
		cur := w.get(t, p.ID)
		require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: cur.Version, Title: fmt.Sprint("Title ", i), Parts: []PartEdit{at(0)}}))
	}
	steps := 0
	for cur := w.get(t, p.ID); cur.CanUndo; cur = w.get(t, p.ID) {
		require.NoError(t, w.Undo(t.Context(), w.ana, p.ID, cur.Version))
		steps++
	}
	assert.Equal(t, keptVersions-1, steps)
}

func TestARefreshTellsWhichWordsStillStand(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	target := "Our target is 30."
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(0), {Text: &target}, at(1), at(2)}}))

	// The same rows again: the words are as good as new
	p = w.refresh(t, w.get(t, p.ID))
	assert.Empty(t, p.Parts[0].Stale)
	assert.True(t, w.at.Equal(p.Parts[0].WrittenFor))
	made := w.at

	// Another row changed, the words' figures did not: they stand, for the day they were written
	w.q.set(byDepot, []any{"Leeds", int64(40)}, []any{"Hull", int64(1)}, []any{"York", int64(1)})
	p = w.refresh(t, p)
	assert.Empty(t, p.Parts[0].Stale)
	assert.True(t, made.Equal(p.Parts[0].WrittenFor))

	w.q.set(overall, []any{int64(50)})
	p = w.refresh(t, p)
	assert.Equal(t, []string{"42"}, p.Parts[0].Stale)
	assert.True(t, p.Parts[0].Hidden)
	assert.Empty(t, p.Parts[1].Stale, "a figure the owner typed is not the results' to disprove")

	// Words their owner changed come back, with the figure they left in still named, also after another refresh
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: "x", Parts: []PartEdit{says(0, "Still 42."), at(2), at(3)}}))
	p = w.get(t, p.ID)
	assert.Equal(t, []string{"42"}, p.Parts[0].Stale)
	assert.False(t, p.Parts[0].Hidden)
	w.q.set(overall, []any{int64(51)})
	p = w.refresh(t, p)
	assert.Equal(t, []string{"42"}, p.Parts[0].Stale)
	assert.False(t, p.Parts[0].Hidden)
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: "x", Parts: []PartEdit{says(0, "Now 51."), at(1), at(2)}}))
	assert.Empty(t, w.get(t, p.ID).Parts[0].Stale)
}

func TestARefreshReadsOnlyWhatThePageNeeds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	// The table by depot is taken off, but the words give its 40
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "x", Parts: []PartEdit{at(0), at(1)}}))
	p = w.refresh(t, w.get(t, p.ID))
	assert.Equal(t, 4, w.q.count())
	assert.Empty(t, p.Parts[0].Stale)

	// Without the words, only the chart is left to read, now under another number
	require.NoError(t, w.Undo(t.Context(), w.ana, p.ID, p.Version))
	p = w.get(t, p.ID)
	require.NoError(t, w.Undo(t.Context(), w.ana, p.ID, p.Version))
	p = w.get(t, p.ID)
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: "x", Parts: []PartEdit{at(2)}}))
	p = w.refresh(t, w.get(t, p.ID))
	assert.Equal(t, 5, w.q.count())
	require.Len(t, p.Results, 1)
	assert.Equal(t, byDepot, p.Results[p.Parts[0].Result].Statement)
}

func TestARefreshThatFailsLeavesThePage(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	w.q.fail[byDepot], w.q.fail[overall] = errors.New("connection refused"), errors.New("connection refused")
	w.at = w.at.Add(time.Hour)
	require.Error(t, w.Refresh(t.Context(), w.ana, p.ID, 1))
	assert.Equal(t, p, w.get(t, p.ID))
	w.q.fail = map[string]error{}
	require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, 1), "a failed refresh lets the next one start")
}

func TestOneRefreshAtATimeAndTenAnHour(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	w.q.wait = make(chan struct{})
	done := make(chan error)
	go func() { done <- w.Refresh(t.Context(), w.ana, p.ID, 1) }()
	require.Eventually(t, func() bool { return w.q.count() == 3 }, 5*time.Second, 5*time.Millisecond)
	require.ErrorIs(t, w.Refresh(t.Context(), w.ana, p.ID, 1), ErrBusy)
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: 1, Title: "Meanwhile", Parts: []PartEdit{at(0), at(1)}}))
	close(w.q.wait)
	require.ErrorIs(t, <-done, ErrChanged, "a refresh does not write over an edit made while it ran")
	w.q.wait = nil
	for i := range refreshesPerHour - 1 {
		require.NoError(t, w.Refresh(t.Context(), w.ana, p.ID, w.get(t, p.ID).Version), i)
	}
	require.ErrorIs(t, w.Refresh(t.Context(), w.ana, p.ID, w.get(t, p.ID).Version), ErrTooOften)
}

func TestNothingAPageHoldsIsReadableInTheDatabase(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	d := w.draft()
	d.MadeFrom = 9
	w.q.set(overall, []any{int64(1)})
	other, err := w.Make(t.Context(), w.ana, d)
	require.NoError(t, err)

	var results, parts []byte
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT t.results, v.parts FROM page_takes t JOIN page_versions v ON v.take_id = t.id WHERE t.page_id = $1`, p.ID).Scan(&results, &parts))
	for _, s := range []string{"Leeds", "parcels", "SELECT"} {
		assert.NotContains(t, string(results)+string(parts), s)
	}
	// One page's results in the place of another's do not open
	_, err = w.db.Exec(t.Context(), `UPDATE page_takes SET results = $2 WHERE page_id = $1`, other, results)
	require.NoError(t, err)
	_, err = w.Open(t.Context(), w.ana, other)
	require.ErrorIs(t, err, ErrUnreadable)
}

func TestWhatIsKeptIsBounded(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for i := range maxPages {
		d := w.draft()
		d.MadeFrom = int64(100 + i)
		_, err := w.Make(t.Context(), w.ana, d)
		require.NoError(t, err)
	}
	_, err := w.Make(t.Context(), w.ana, w.draft())
	require.ErrorIs(t, err, ErrTooManyPages)

	w.q.set(overall, []any{strings.Repeat("x", maxHeld+1)})
	_, err = w.Make(t.Context(), w.ben, w.draft())
	require.ErrorIs(t, err, ErrTooBig)

	pages, err := w.List(t.Context(), w.ana.ID())
	require.NoError(t, err)
	for _, p := range pages {
		require.NoError(t, w.Delete(t.Context(), w.ana.ID(), p.ID))
	}
	var left int
	require.NoError(t, w.db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM pages) + (SELECT count(*) FROM page_takes) + (SELECT count(*) FROM page_versions)`).Scan(&left))
	assert.Zero(t, left)
}

func TestWithoutAKeyThereAreNoPages(t *testing.T) {
	t.Parallel()
	s, err := New(Deps{Queries: &fakeQueries{}})
	require.NoError(t, err)
	_, err = s.Make(t.Context(), auth.NewUserPrincipal(&user.User{ID: "x"}), Draft{})
	require.ErrorIs(t, err, ErrNoKey)
}

func TestRowsThatFitAreKeptAndTheRestSaidToBeMissing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	rows := make([][]any, 900)
	for i := range rows {
		rows[i] = []any{strings.Repeat("é", 2000), int64(i)}
	}
	w.q.set(byDepot, rows...)
	p := w.make(t)
	assert.Equal(t, [][]string{{"42"}}, p.Results[0].Rows)
	assert.False(t, p.Results[0].Truncated, "a small result stays whole beside a large one")
	assert.True(t, p.Results[1].Truncated)
	assert.InDelta(t, maxHeld/4010, len(p.Results[1].Rows), 5)
	assert.Equal(t, "3", p.Results[1].Rows[3][1])
}

func TestWhatTheOwnerWroteIsNeverHidden(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	note := "Ring Leeds about the 42."
	require.NoError(t, w.Edit(t.Context(), w.ana, p.ID, Edit{Version: p.Version, Title: p.Title, Parts: []PartEdit{at(0), at(1), at(2), {Text: &note}}}))
	w.q.set(overall, []any{int64(43)})
	p = w.refresh(t, w.get(t, p.ID))
	assert.True(t, p.Parts[0].Hidden)
	assert.False(t, p.Parts[3].Hidden)
	assert.Equal(t, []string{"42"}, p.Parts[3].Stale)
}

func TestARefreshSaysWhatAFigureWas(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	p := w.make(t)
	first := p.TakenAt
	assert.Nil(t, p.Results[0].Was)

	w.q.set(overall, []any{int64(50)})
	p = w.refresh(t, p)
	require.NotNil(t, p.Results[0].Was)
	assert.Equal(t, "42", p.Results[0].Was.Value)
	assert.True(t, first.Equal(p.Results[0].Was.At))

	p = w.refresh(t, p)
	assert.Nil(t, p.Results[0].Was, "the last refresh changed nothing")
	require.NoError(t, w.Undo(t.Context(), w.ana, p.ID, p.Version))
	assert.NotNil(t, w.get(t, p.ID).Results[0].Was, "the page is as it was after the first one")
}
