package datapage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/ratelimit"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/sqlguard"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/safetext"
)

// ErrTooOften means the person refreshed more pages than they may in an hour.
var ErrTooOften = errors.New("too many refreshes")

const (
	maxRows = 1000
	// maxHeld is the most the rows of all of a page's results hold together.
	maxHeld          = 2 << 20
	refreshesPerHour = 10
	// runFor bounds how long all of a page's queries take together, and claimFor how long a refresh that died keeps the next one waiting.
	runFor   = 5 * time.Minute
	claimFor = runFor + time.Minute
)

// Queries runs a statement as a person: planned, authorised and logged like any other query. dataquery.Service is one.
type Queries interface {
	Query(ctx context.Context, principal auth.Principal, input dataquery.QueryInput, client string) (*dataquery.QueryResult, error)
	// Admits reports whether a person may query anything at all.
	Admits(ctx context.Context, principal auth.Principal) bool
	// MayRead reports whether a person may query these resources of a source, or gives dataquery.ErrSourceNotFound for one that is gone.
	MayRead(ctx context.Context, principal auth.Principal, source string, resources []string) (bool, error)
}

// Result is what one of a page's queries returned, as it is kept.
type Result struct {
	Query
	Columns []Column   `json:"columns"`
	Rows    [][]string `json:"rows"`
	// Truncated is set when the source had more rows than are kept.
	Truncated bool `json:"truncated,omitempty"`
	// Resources are the tables the query read, as the query service named them.
	Resources []string `json:"resources,omitempty"`
	// WholeSource is set when the query needed access to all of its source, which Resources does not say: a table may be missing there, or access was not decided by table.
	WholeSource bool `json:"whole_source,omitempty"`
	// Units is the unit of each column where the catalogue stated one when the query ran.
	Units []string `json:"units,omitempty"`
	// Listed are the columns of the catalogue that the statement or its result named when it ran, which tells when one of them was renamed or taken out since.
	Listed []string `json:"listed,omitempty"`
	// Was is the figure the result led with before the last refresh, when that changed it.
	Was *Was `json:"was,omitempty"`
	// WasClean is whether nothing on the page was sensitive or internal when Was was read. People outside Marmot see no other.
	WasClean bool `json:"was_clean,omitempty"`
	// QueryID is the query's id in the query log.
	QueryID string `json:"query_id"`
	// Failed is why the query did not run when the page's results were last read, one of the reasons below, or empty when it did.
	Failed string `json:"failed,omitempty"`
	// ReadAt is when the rows were read, for a result whose query did not run since. Absent when they are as old as the page's results.
	ReadAt time.Time `json:"read_at,omitzero"`
}

// Why a query did not run, by the codes the API refuses with.
const (
	FailedDenied = "not_allowed"
	FailedGone   = "source_gone"
	FailedSource = "source_failed"
)

// Unread reports whether the query never ran for this page, so the result has no rows and its columns are only what the answer called them.
func (r Result) Unread() bool { return r.Failed != "" && r.ReadAt.IsZero() }

// readAt is when a result was read, on a page whose results were read at takenAt.
func (r Result) readAt(takenAt time.Time) time.Time {
	if r.ReadAt.IsZero() {
		return takenAt
	}
	return r.ReadAt
}

// Was is a figure as an earlier run gave it, and when that was read.
type Was struct {
	Value string    `json:"value"`
	At    time.Time `json:"read_at"`
} // @name DataPageWas

// Column is one column of a result.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

// QueryError is a page's query that did not run, where the page is left as it was or not made for it.
type QueryError struct {
	Source string
	err    error
}

func (e *QueryError) Error() string { return fmt.Sprintf("reading %s for a page: %v", e.Source, e.err) }
func (e *QueryError) Unwrap() error { return e.err }

// reason is what a page keeps of the error.
func (e *QueryError) reason() string {
	switch {
	case errors.Is(e.err, dataquery.ErrDenied):
		return FailedDenied
	case errors.Is(e.err, dataquery.ErrSourceNotFound):
		return FailedGone
	}
	return FailedSource
}

// Page is a page as its owner sees it.
type Page struct {
	ID      string
	Version int
	Title   string
	Parts   []Part
	Results []Result
	TakenAt time.Time
	CanUndo bool

	takeID string
	// held is what Marmot found of the results when they were read
	held sensitivity.Held
}

// ReadAt is when one of the page's results was read, which is before the others when its query did not run since.
func (p *Page) ReadAt(r Result) time.Time { return r.readAt(p.TakenAt) }

// WrittenFor is when the figures some words were written for were read. A result that could not be read again may have changed under words that otherwise still stand.
func (p *Page) WrittenFor(words Part) time.Time {
	at := words.WrittenFor
	for _, r := range p.Results {
		if t := p.ReadAt(r); t.Before(at) {
			at = t
		}
	}
	return at
}

// Reader is what pages need of the code that reads query results for chat answers.
type Reader interface {
	// Unheld gives the figures in a text that neither results nor what the person asked hold.
	Unheld(text, asked string, results []Result) []string
	// Again is a query about to run again, without what was said of it that only held for the rows it returned before.
	Again(q Query) Query
	// Changed gives the figure a result led with, such as a count or a total, when the result now leads with another one of the same kind.
	Changed(before, now Result) (was string, changed bool)
}

// Catalog reads what the catalogue says of the tables a statement read.
type Catalog interface {
	// Units is the unit of each of the result's columns.
	Units(ctx context.Context, statement string, columns, tables []string) []string
	// Said is what the catalogue says today of what the statement reads.
	Said(ctx context.Context, statement string, columns, tables []string) (Said, error)
}

// Said is what the catalogue says of the tables and columns a statement reads.
type Said struct {
	// Listed is the columns that the statement or its result names.
	Listed []string
	// Labels are the tags and glossary terms on the tables and on the columns it reads.
	Labels []Label
	// PickedBy is the sensitive column or table it picks its rows by, or empty.
	PickedBy string
}

// Label is a tag or a glossary term.
type Label struct {
	// On is the table or column that has it, such as parcels.cost.
	On   string
	Name string
	// Term is set for a glossary term, which can have tags of its own.
	Term bool
}

// Deps is what pages are made with.
type Deps struct {
	DB         *pgxpool.Pool
	Encryptor  *crypto.Encryptor
	Queries    Queries
	Classifier sensitivity.Classifier
	Reader     Reader
	Catalog    Catalog
	Notifier   Notifier
	// Person is an account as it signs in, for asking what the owner of a page may query when someone else looks at it.
	Person func(ctx context.Context, userID string) (auth.Principal, error)
	// Now is the clock, the machine's own when nil.
	Now func() time.Time
}

// Service makes, keeps and refreshes pages. Every method but those of the audience (audience.go) and of links (link.go) is scoped to the owner.
type Service struct {
	store     *store
	seal      *sealer
	deps      Deps
	refreshes *ratelimit.Limiter
	openings  *ratelimit.Limiter
	searches  *ratelimit.Limiter
	open      chan struct{}
	sweeper   *background.SingletonTask
	now       func() time.Time
}

// New returns the service. Without an encryption key it makes no pages.
func New(deps Deps) (*Service, error) {
	seal, err := newSealer(deps.Encryptor)
	if err != nil {
		return nil, err
	}
	now := deps.Now
	if now == nil {
		// The database keeps microseconds
		now = func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }
	}
	return &Service{
		store: &store{db: deps.DB}, seal: seal, deps: deps,
		refreshes: ratelimit.New(refreshesPerHour, refreshesPerHour/60.0),
		openings:  ratelimit.New(viewsPerMinute, viewsPerMinute),
		searches:  ratelimit.New(searchesPerMinute, searchesPerMinute),
		open:      make(chan struct{}, maxOpen),
		now:       now,
	}, nil
}

// Available reports whether pages can be kept, which takes an encryption key.
func (s *Service) Available() bool { return s.seal != nil }

// ErrNotAPerson refuses a page to someone without a user of their own, such as everyone who has not signed in, who all share one.
var ErrNotAPerson = errors.New("a page belongs to a person who is signed in")

func isPerson(p auth.Principal) bool {
	if p.Type() != auth.PrincipalTypeUser || p.AsUser() == nil {
		return false
	}
	// Both names are reserved for users built in memory
	name := p.AsUser().Username
	return name != "anonymous" && name != "operator"
}

// validID reports whether id is written as Marmot writes a page's.
func validID(id string) bool { return len(id) == 36 && uuid.Validate(id) == nil }

// Make runs a draft's queries as its owner and keeps the page they give, or returns the id of the one already made from the same answer. When a query does not run there is no page, but for an extra one, which the page then says is missing.
func (s *Service) Make(ctx context.Context, owner auth.Principal, d Draft) (string, error) {
	if s.seal == nil {
		return "", ErrNoKey
	}
	if !isPerson(owner) {
		return "", ErrNotAPerson
	}
	if err := d.check(); err != nil {
		return "", err
	}
	if d.MadeFrom > 0 {
		id, err := s.store.madeFrom(ctx, owner.ID(), d.MadeFrom)
		if !errors.Is(err, ErrNotFound) {
			return id, err
		}
	}
	if err := s.store.room(ctx, owner.ID()); err != nil {
		return "", err
	}
	id := uuid.NewString()
	results, takenAt, held, err := s.take(ctx, owner, id, d.Queries, func(i int, failed *QueryError) (Result, bool) {
		q := d.Queries[i]
		r := Result{Query: q, Failed: failed.reason()}
		for _, name := range q.Named {
			r.Columns = append(r.Columns, Column{Name: safetext.Line(name)})
		}
		return r, q.Extra
	})
	if err != nil {
		return "", err
	}
	same, whole := d.Same(results)
	if !same {
		for i, r := range results {
			results[i].Query = s.deps.Reader.Again(r.Query)
		}
	}
	var parts []Part
	if d.Words != "" {
		words := Part{Kind: KindWords, Text: d.Words, WrittenFor: d.WrittenFor, Class: d.Holds.Class.Known(), Why: d.Holds.Why}
		open := s.unheld(d.Words, d.Asked, results)
		switch {
		case same && slices.ContainsFunc(results, Result.Unread):
			// What there is is what the words were written for, and the page says itself what is missing
			words.WrittenFor, words.Stale = takenAt, open
		case same && (whole || len(open) == 0):
			words.WrittenFor = takenAt
		default:
			// Where all the answer showed is the same, a figure it does not account for may be from earlier in the chat, so it is named and the words stay
			words.Stale, words.Hidden = open, !same && len(open) > 0
		}
		parts = append(parts, words)
	}
	for i := range results {
		parts = append(parts, Part{Kind: KindResult, Result: i})
	}
	t, err := s.sealTake(id, owner.ID(), results, takenAt, held)
	if err != nil {
		return "", err
	}
	v, err := s.sealVersion(id, d.Title, parts, t.id, 1)
	if err != nil {
		return "", err
	}
	return s.store.create(ctx, id, owner.ID(), d.MadeFrom, *v, *t)
}

// unheld is the figures in a text that neither what was read of results nor what the person asked hold.
func (s *Service) unheld(text, asked string, results []Result) []string {
	return s.deps.Reader.Unheld(text, asked, slices.DeleteFunc(slices.Clone(results), Result.Unread))
}

// take runs queries one after another, as the owner. For one that does not run, instead gives the result that stands in its place, or false when nothing is taken without it.
func (s *Service) take(ctx context.Context, owner auth.Principal, pageID string, queries []Query, instead func(i int, failed *QueryError) (Result, bool)) ([]Result, time.Time, sensitivity.Held, error) {
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, runFor)
	defer cancel()
	// The page says its figures are of this moment, so it is taken before the first query and never claims more than is so
	takenAt := s.now()
	held := sensitivity.Held{Class: sensitivity.Clean}
	results := make([]Result, len(queries))
	// Extra ones come last, so that a slow one takes no time from those a page cannot be made without
	order := make([]int, 0, len(queries))
	for _, extra := range []bool{false, true} {
		for i, q := range queries {
			if q.Extra == extra {
				order = append(order, i)
			}
		}
	}
	for _, i := range order {
		r, found, err := s.run(ctx, owner, pageID, queries[i])
		var failed *QueryError
		if errors.As(err, &failed) && caller.Err() == nil {
			if stand, ok := instead(i, failed); ok {
				log.Info().Err(err).Str("page", pageID).Msg("A page goes without what one of its queries returns now")
				results[i] = stand
				continue
			}
		}
		if err != nil {
			return nil, takenAt, held, err
		}
		results[i], held = r, held.With(found)
	}
	return results, takenAt, held, fit(results)
}

// run runs one query of a page and gives what Marmot found of its result. An error of the query itself is a QueryError.
func (s *Service) run(ctx context.Context, owner auth.Principal, pageID string, q Query) (Result, sensitivity.Held, error) {
	var none sensitivity.Held
	if err := sqlguard.CheckReadOnly(q.Statement); err != nil {
		return Result{}, none, &QueryError{Source: q.Source, err: fmt.Errorf("%w: %w", dataquery.ErrQueryFailed, err)}
	}
	out, err := s.deps.Queries.Query(ctx, owner, dataquery.QueryInput{
		Source: q.Source, Statement: q.Statement, MaxRows: maxRows, Origin: "page:" + pageID, Credential: auth.CredentialSession,
	}, dataquery.ClientPage)
	if err != nil {
		return Result{}, none, &QueryError{Source: q.Source, err: err}
	}
	r := Result{Query: q, Columns: make([]Column, 0, len(out.Columns)), Rows: make([][]string, 0, len(out.Rows)), Truncated: out.Truncated, Resources: out.ReferencedMRNs, WholeSource: out.WholeSource, QueryID: out.QueryID}
	names := make([]string, 0, len(out.Columns))
	for _, c := range out.Columns {
		name := safetext.Line(c.Name)
		r.Columns = append(r.Columns, Column{Name: name, Type: c.Type})
		names = append(names, name)
	}
	for _, row := range out.Rows {
		cells := make([]string, len(out.Columns))
		for i := range cells {
			if i < len(row) {
				cells[i] = cell(row[i])
			}
		}
		r.Rows = append(r.Rows, cells)
	}
	r.Units = s.deps.Catalog.Units(ctx, q.Statement, names, out.ReferencedMRNs)
	said, err := s.deps.Catalog.Said(ctx, q.Statement, names, out.ReferencedMRNs)
	if err != nil {
		return Result{}, none, fmt.Errorf("reading the catalog for a page: %w", err)
	}
	r.Listed = said.Listed
	return r, s.deps.Classifier.Classify(ctx, sensitivity.Origin{
		Kind: sensitivity.Rows, Source: q.Source, Statement: q.Statement, MRNs: out.ReferencedMRNs, Columns: names,
	}), nil
}

// fit cuts results from their ends until all of them together hold at most maxHeld, and says so on each it cuts. Small ones stay whole, and what they leave is shared by the larger. A result that cannot keep even its first row is refused.
func fit(results []Result) error {
	sizes := make([][]int, len(results))
	totals := make([]int, len(results))
	order := make([]int, len(results))
	for i, r := range results {
		order[i] = i
		for _, row := range r.Rows {
			raw, err := json.Marshal(row)
			if err != nil {
				return fmt.Errorf("measuring a result: %w", err)
			}
			sizes[i], totals[i] = append(sizes[i], len(raw)+1), totals[i]+len(raw)+1
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return totals[a] - totals[b] })
	left := maxHeld
	for n, i := range order {
		share, used, rows := left/(len(order)-n), 0, 0
		for _, size := range sizes[i] {
			if used+size > share {
				break
			}
			used, rows = used+size, rows+1
		}
		if rows == 0 && len(sizes[i]) > 0 {
			return ErrTooBig
		}
		if rows < len(results[i].Rows) {
			results[i].Rows, results[i].Truncated = results[i].Rows[:rows], true
		}
		left -= used
	}
	return nil
}

// cell is a value as an answer's card shows it: on one line, without characters nobody can see. NULL is empty, as it is there.
func cell(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(safetext.Clean(fmt.Sprintf("%v", v)), "\n", " "))
}

// takeOf binds results to their page, its owner and when they were read, so none of these can be changed beside them.
func takeOf(pageID, ownerID, takeID string, takenAt time.Time) string {
	return fmt.Sprintf("take:%s:%s:%s:%d", pageID, ownerID, takeID, takenAt.UnixMicro())
}

func partsOf(pageID, takeID string) string { return "parts:" + pageID + ":" + takeID }

func (s *Service) sealTake(pageID, ownerID string, results []Result, takenAt time.Time, held sensitivity.Held) (*takeRow, error) {
	t := &takeRow{id: uuid.NewString(), takenAt: takenAt, class: string(held.Class.Known()), why: held.Why}
	var err error
	t.results, err = s.seal.seal(results, takeOf(pageID, ownerID, t.id, takenAt))
	return t, err
}

func (s *Service) sealVersion(pageID, title string, parts []Part, takeID string, version int) (*versionRow, error) {
	v := &versionRow{version: version, takeID: takeID, title: title, createdAt: s.now()}
	var err error
	v.parts, err = s.seal.seal(parts, partsOf(pageID, takeID))
	return v, err
}

func (s *Service) read(ctx context.Context, ownerID, id string) (*Page, error) {
	if s.seal == nil {
		return nil, ErrNoKey
	}
	if !validID(id) {
		return nil, ErrNotFound
	}
	row, err := s.store.page(ctx, ownerID, id)
	if err != nil {
		return nil, err
	}
	p := &Page{ID: row.id, Version: row.version, Title: row.title, TakenAt: row.take.takenAt, CanUndo: row.canUndo, takeID: row.takeID, held: sensitivity.Held{Class: sensitivity.Class(row.take.class).Known(), Why: row.take.why}}
	if err := s.seal.open(row.take.results, takeOf(row.id, ownerID, row.take.id, row.take.takenAt), &p.Results); err != nil {
		return nil, err
	}
	if err := s.seal.open(row.parts, partsOf(row.id, row.takeID), &p.Parts); err != nil {
		return nil, err
	}
	for _, part := range p.Parts {
		if part.Kind == KindResult && (part.Result < 0 || part.Result >= len(p.Results)) {
			return nil, fmt.Errorf("page %s shows a result it does not hold", p.ID)
		}
	}
	return p, nil
}

// List is the owner's pages, those opened last first and archived ones at the end.
func (s *Service) List(ctx context.Context, ownerID string) ([]Summary, error) {
	return s.store.list(ctx, ownerID, s.now())
}

// Edit changes a page's title, words and order. It can neither name a statement nor touch a result.
func (s *Service) Edit(ctx context.Context, owner auth.Principal, id string, e Edit) error {
	p, err := s.own(ctx, owner, id)
	if err != nil {
		return err
	}
	if p.Version != e.Version {
		return ErrChanged
	}
	title, parts, err := e.apply(p.Parts, p.TakenAt, func(text string) []string { return s.unheld(text, "", p.Results) })
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(parts, func(part Part) bool { return part.Kind == KindWords || !p.Results[part.Result].Unread() }) {
		return fmt.Errorf("%w: a page needs more on it than a result that is missing", ErrInvalid)
	}
	// Saving without a change is no step for undo to take back
	if title == p.Title && reflect.DeepEqual(parts, p.Parts) {
		return nil
	}
	v, err := s.sealVersion(p.ID, title, parts, p.takeID, 0)
	if err != nil {
		return err
	}
	return s.store.next(ctx, owner.ID(), p.ID, p.Version, *v, nil)
}

// Undo steps back to the page as it was before its last change.
func (s *Service) Undo(ctx context.Context, owner auth.Principal, id string, version int) error {
	if _, err := s.own(ctx, owner, id); err != nil {
		return err
	}
	return s.store.undo(ctx, owner.ID(), id, version)
}

// Delete removes the page and everything kept for it.
func (s *Service) Delete(ctx context.Context, ownerID, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	return s.store.remove(ctx, ownerID, id)
}

// needed is the results a refresh reads again, with the page's parts numbered to match: those on the page, or all of them while its words give a figure from one that was taken off, which could not be checked otherwise. One that was never read may hold any figure Marmot wrote.
func (s *Service) needed(parts []Part, results []Result) ([]Part, []Result) {
	shown, kept := onPage(parts)
	on := make([]Result, 0, len(kept))
	for _, i := range kept {
		on = append(on, results[i])
	}
	for _, p := range parts {
		if p.Kind != KindWords || len(on) == len(results) {
			continue
		}
		unread := p.Class != "" && slices.ContainsFunc(results, Result.Unread) && !slices.ContainsFunc(on, Result.Unread)
		if unread || len(s.unheld(p.Text, "", on)) > len(s.unheld(p.Text, "", results)) {
			return parts, results
		}
	}
	return shown, on
}

// Refresh runs the queries of what the page shows once more, as its owner. A result whose query does not run stays as it was read before, and when none of them runs, so does the page.
func (s *Service) Refresh(ctx context.Context, owner auth.Principal, id string, version int) error {
	p, err := s.own(ctx, owner, id)
	if err != nil {
		return err
	}
	if p.Version != version {
		return ErrChanged
	}
	now := s.now()
	until := now.Add(claimFor)
	if err := s.store.claim(ctx, owner.ID(), p.ID, now, until); err != nil {
		return err
	}
	defer func() {
		if err := s.store.release(context.WithoutCancel(ctx), p.ID, until); err != nil {
			log.Warn().Err(err).Str("page", p.ID).Msg("Could not end a page's refresh")
		}
	}()
	if !s.refreshes.Allow(owner.ID(), now) {
		return ErrTooOften
	}
	parts, before := s.needed(p.Parts, p.Results)
	if len(before) == 0 {
		return nil
	}
	queries := make([]Query, 0, len(before))
	for _, r := range before {
		queries = append(queries, s.deps.Reader.Again(r.Query))
	}
	var failed *QueryError
	missed := 0
	results, takenAt, held, err := s.take(ctx, owner, p.ID, queries, func(i int, f *QueryError) (Result, bool) {
		r := before[i]
		if !r.Unread() {
			r.ReadAt = p.ReadAt(r)
		}
		r.Failed, failed, missed = f.reason(), f, missed+1
		return r, true
	})
	if err != nil {
		return err
	}
	if missed == len(results) {
		return failed
	}
	if missed > 0 {
		// The page still shows what was found then
		held = held.With(p.held)
	}
	said, labels, pickedBy := s.said(ctx, p)
	internal, err := s.internal(ctx, labels)
	if err != nil {
		return err
	}
	wasClean := said.With(p.held).Class == sensitivity.Clean && internal == "" && pickedBy == ""
	for i := range results {
		if before[i].Unread() || results[i].Failed != "" {
			continue
		}
		if was, changed := s.deps.Reader.Changed(before[i], results[i]); changed {
			results[i].Was, results[i].WasClean = &Was{Value: was, At: p.ReadAt(before[i])}, wasClean
		}
	}
	// Words were written for a take as a whole: a result not read again says nothing of them
	same := len(before) == len(p.Results) && sameResults(before, results)
	found := false
	for i, r := range before {
		found = found || r.Unread() && !results[i].Unread()
	}
	parts = refreshed(parts, p.TakenAt, takenAt, same, found,
		func(text string) []string { return s.unheld(text, "", before) },
		func(text string) []string { return s.unheld(text, "", results) })
	t, err := s.sealTake(p.ID, owner.ID(), results, takenAt, held)
	if err != nil {
		return err
	}
	v, err := s.sealVersion(p.ID, p.Title, parts, t.id, 0)
	if err != nil {
		return err
	}
	return s.store.next(ctx, owner.ID(), p.ID, p.Version, *v, t)
}

// sameResults reports whether two runs of the same queries returned the same rows in the same order.
func sameResults(a, b []Result) bool {
	return slices.EqualFunc(a, b, func(a, b Result) bool {
		return a.Unread() == b.Unread() && a.Truncated == b.Truncated && slices.Equal(a.Columns, b.Columns) && slices.EqualFunc(a.Rows, b.Rows, slices.Equal[[]string])
	})
}
