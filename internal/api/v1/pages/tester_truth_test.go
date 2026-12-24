package pages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/pkg/config"
)

// Tests by someone who did not write the pages.

// testerSource answers each statement with its own rows or error, and counts what ran.
type testerSource struct {
	mu      sync.Mutex
	columns map[string][]string
	rows    map[string][][]any
	errs    map[string]error
	slow    time.Duration
	ran     []string
}

func (s *testerSource) Admits(context.Context, auth.Principal) bool { return true }

func (s *testerSource) MayRead(context.Context, auth.Principal, string, []string) (bool, error) {
	return true, nil
}

func (s *testerSource) Query(_ context.Context, p auth.Principal, in dataquery.QueryInput, client string) (*dataquery.QueryResult, error) {
	s.mu.Lock()
	s.ran = append(s.ran, client+" "+p.ID()+" "+in.Statement)
	columns, rows, err := s.columns[in.Statement], s.rows[in.Statement], s.errs[in.Statement]
	s.mu.Unlock()
	time.Sleep(s.slow)
	if err != nil {
		return nil, err
	}
	cut := int64(len(rows)) > in.MaxRows
	if cut {
		rows = rows[:in.MaxRows]
	}
	out := &dataquery.QueryResult{QueryID: uuid.NewString(), Rows: rows, RowCount: int64(len(rows)), Truncated: cut}
	for _, c := range columns {
		out.Columns = append(out.Columns, dataquery.QueryColumn{Name: c})
	}
	return out, nil
}

// serve is the fixture's routes over data and cfg, in place of its own.
func (f *fixture) serve(data datapage.Queries, cfg *config.Config) {
	f.t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(f.t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(f.t, err)
	svc, err := datapage.New(datapage.Deps{DB: f.db, Encryptor: enc, Queries: data, Classifier: clean{}, Catalog: Catalog{Assets: catalog{}}, Reader: Reader{}, Person: PersonFrom(user.NewService(user.NewPostgresRepository(f.db)))})
	require.NoError(f.t, err)
	f.mux = http.NewServeMux()
	for _, rt := range NewHandler(svc, f.chats, user.NewService(user.NewPostgresRepository(f.db)), f.auth, cfg).Routes() {
		handler := rt.Handler
		for _, m := range slices.Backward(rt.Middleware) {
			handler = m(handler)
		}
		f.mux.HandleFunc(rt.Method+" "+rt.Path, handler)
	}
}

// answered makes the chat hold an answer in words over what data gives now, with the first rows on its card as chat keeps them.
func (f *fixture) answered(data *testerSource, question, words string, shown ...assistant.QueryCard) {
	f.t.Helper()
	at := time.Now().Add(-time.Hour)
	a := assistant.PageAnswer{QuestionID: 7, Question: question, Words: words, At: at, Holds: f.chats.answer.Holds}
	for _, c := range shown {
		var rows [][]string
		for _, row := range data.rows[c.Statement] {
			var cells []string
			for _, v := range row {
				cells = append(cells, fmt.Sprint(v))
			}
			rows = append(rows, cells)
		}
		c.Source = "depots"
		card := assistant.PageCard(c, data.columns[c.Statement], rows, false, at)
		card.Rows = card.Rows[:min(5, len(card.Rows))]
		a.Cards = append(a.Cards, card)
	}
	f.chats.answer = a
}

func (f *fixture) change(p Page, what string) Page {
	f.t.Helper()
	var out Page
	f.want(200, f.ana, "POST", "/"+p.ID+"/"+what, fmt.Sprintf(`{"version":%d}`, p.Version), &out)
	return out
}

const testerQuery = "SELECT depot, manager, town, late FROM d"

func testerTable(late ...any) ([]string, [][]any) {
	var rows [][]any
	for i, n := range late {
		rows = append(rows, []any{fmt.Sprintf("Depot %c", 'A'+i), "Ada", "Hull", n})
	}
	return []string{"depot", "manager", "town", "late"}, rows
}

func testerWith(statement string, columns []string, rows [][]any) *testerSource {
	return &testerSource{columns: map[string][]string{statement: columns}, rows: map[string][][]any{statement: rows}, errs: map[string]error{}}
}

// told reports whether the page says in any way that its words were not written for its figures.
func told(p Part) bool { return len(p.Stale) > 0 || p.WrittenFor != nil }

// The words give a figure from the seventh row, which the card did not show, and that row changed before the page was made. The page may be unable to tell why, but it has to say so and go on saying so.
func TestTesterWordsAboutARowTheCardDidNotShowStayMarked(t *testing.T) {
	f := newFixture(t, true)
	columns, rows := testerTable(900, 800, 700, 600, 500, 400, 317)
	data := testerWith(testerQuery, columns, rows)
	f.serve(data, &config.Config{})
	f.answered(data, "Who is best?", "Depot G has only **317** late parcels.", assistant.QueryCard{Statement: testerQuery})
	_, data.rows[testerQuery] = testerTable(900, 800, 700, 600, 500, 400, 9999)

	p := f.made()
	assert.True(t, told(p.Parts[0]), "317 is not in the results: %+v", p.Parts[0])
	assert.Equal(t, []string{"317"}, p.Parts[0].Stale, "a figure the results no longer hold is named")
	for range 2 {
		p = f.change(p, "refresh")
		assert.True(t, told(p.Parts[0]), "nothing says any more that 317 is not in the results: %+v", p.Parts[0])
	}
}

// The words' figures still stand somewhere in the results, but not where the words put them. A refresh that finds nothing new knows no more than before, so the note that the words are older stays.
func TestTesterARefreshThatFindsNothingNewDoesNotMakeOldWordsNew(t *testing.T) {
	f := newFixture(t, true)
	columns, rows := testerTable(917, 418)
	data := testerWith(testerQuery, columns, rows)
	f.serve(data, &config.Config{})
	f.answered(data, "Which depot is worst?", "Depot A is the worst, with **917** late parcels against 418 at Depot B.", assistant.QueryCard{Statement: testerQuery})
	p := f.made()
	require.False(t, told(p.Parts[0]))

	_, data.rows[testerQuery] = testerTable(418, 917)
	p = f.change(p, "refresh")
	require.True(t, told(p.Parts[0]), "the results changed under the words: %+v", p.Parts[0])
	p = f.change(p, "refresh")
	assert.True(t, told(p.Parts[0]), "the words are of the first results and nothing says so: %+v", p.Parts[0])
}

// A sum of a million or more comes from a source as a float, which is kept as 1.2345675e+06.
func TestTesterABigSumThatChangedIsNamed(t *testing.T) {
	f := newFixture(t, true)
	const total = "SELECT sum(cost) AS cost FROM d"
	data := testerWith(total, []string{"cost"}, [][]any{{1234567.5}})
	f.serve(data, &config.Config{})
	f.answered(data, "What did it cost?", "It cost **£1,234,567.50** in all.", assistant.QueryCard{Statement: total})
	p := f.made()
	require.False(t, told(p.Parts[0]))
	data.rows[total] = [][]any{{1900000.25}}
	p = f.change(p, "refresh")
	assert.Equal(t, []string{"£1,234,567.50"}, p.Parts[0].Stale)
}

// chatNote gives the model each series' total to cite, so an answer gives it.
func TestTesterATotalOfASeriesThatChangedIsNamed(t *testing.T) {
	f := newFixture(t, true)
	const daily = "SELECT day, service, cost FROM d"
	series := func(by int) (rows [][]any, first int) {
		for d := range 30 {
			for s, name := range []string{"EC2", "S3", "RDS"} {
				v := by*(3-s) + 7*d
				rows = append(rows, []any{fmt.Sprintf("2026-11-%02d", d+1), name, v})
				if s == 0 {
					first += v
				}
			}
		}
		return rows, first
	}
	rows, ec2 := series(3137)
	data := testerWith(daily, []string{"day", "service", "cost"}, rows)
	f.serve(data, &config.Config{})
	f.answered(data, "What did each service cost?", fmt.Sprintf("EC2 cost **%d** over November.", ec2), assistant.QueryCard{Statement: daily})
	p := f.made()
	require.False(t, told(p.Parts[0]))
	data.rows[daily], _ = series(4999)
	p = f.change(p, "refresh")
	assert.Equal(t, []string{fmt.Sprint(ec2)}, p.Parts[0].Stale)
}

// What a column never held was read when the answer was given. Making runs the query again, as a refresh does, which leaves it out.
func TestTesterAPageDoesNotRepeatWhatAColumnNeverHeld(t *testing.T) {
	f := newFixture(t, true)
	columns, rows := testerTable(12, 3)
	data := testerWith(testerQuery, columns, rows)
	f.serve(data, &config.Config{})
	f.answered(data, "How many?", "", assistant.QueryCard{Statement: testerQuery, Basis: "Covers only rows where status is not Late. The column status never holds Late."})
	_, data.rows[testerQuery] = testerTable(15, 9)
	p := f.made()
	basis := p.Parts[len(p.Parts)-1].Result.Basis
	assert.Equal(t, "Covers only rows where status is not Late.", basis)
}

// A target the person gave in the question was never the results' to hold. Once the figure that changed is put right, nothing in the words is wrong.
func TestTesterATargetFromTheQuestionIsNotStale(t *testing.T) {
	f := newFixture(t, true)
	const total = "SELECT count(*) AS n FROM orders"
	data := testerWith(total, []string{"n"}, [][]any{{12913}})
	f.serve(data, &config.Config{})
	f.answered(data, "Are we over our target of 12,000 orders?", "Yes: **12,913** orders, over your target of 12,000.", assistant.QueryCard{Statement: total})
	data.rows[total] = [][]any{{12987}}
	p := f.made()
	assert.Equal(t, []string{"12,913"}, p.Parts[0].Stale)
	var fixed Page
	f.want(200, f.ana, "PUT", "/"+p.ID, fmt.Sprintf(`{"version":%d,"title":"t","parts":[{"part":0,"text":"Yes: **12,987** orders, over your target of 12,000."},{"part":1}]}`, p.Version), &fixed)
	assert.Empty(t, fixed.Parts[0].Stale, "the words are right and still hidden")
}

// The model may ask for fewer rows than a page keeps.
func TestTesterAnAnswerThatAskedForFewRowsIsNotTakenForAnotherResult(t *testing.T) {
	f := newFixture(t, true)
	columns, rows := testerTable(917, 418, 377, 291, 213, 188, 154)
	data := testerWith(testerQuery, columns, rows)
	f.serve(data, &config.Config{})
	f.answered(data, "Which depots are worst?", "Depot A is worst with **917**.", assistant.QueryCard{Statement: testerQuery})
	card := f.chats.answer.Cards[0]
	card.Rows, card.RowCount, card.Truncated = card.Rows[:3], 3, true
	p := f.made()
	assert.False(t, told(p.Parts[0]), "nothing changed, and the words are marked as written for other figures: %+v", p.Parts[0])
}

// Prose over results that did not change is never marked, and only what changed is.
func TestTesterOnlyMakingAndRefreshingRunQueries(t *testing.T) {
	f := newFixture(t, true)
	const other = "SELECT count(*) AS n FROM orders"
	columns, rows := testerTable(12, 3)
	data := testerWith(testerQuery, columns, rows)
	data.columns[other], data.rows[other] = []string{"n"}, [][]any{{5}}
	f.serve(data, &config.Config{})
	f.answered(data, "How many?", "Here.", assistant.QueryCard{Statement: testerQuery}, assistant.QueryCard{Statement: other})
	p := f.made()
	want := []string{"page " + f.anaID + " " + testerQuery, "page " + f.anaID + " " + other}
	require.Equal(t, want, data.ran)

	for range 3 {
		f.want(200, f.ana, "GET", "", "", nil)
		f.want(200, f.ana, "GET", "/"+p.ID, "", nil)
		f.want(200, f.ana, "POST", "", theAnswer, nil)
	}
	var edited Page
	f.want(200, f.ana, "PUT", "/"+p.ID, fmt.Sprintf(`{"version":%d,"title":"t","parts":[{"part":0},{"part":2}]}`, p.Version), &edited)
	f.want(400, f.ana, "PUT", "/"+p.ID, fmt.Sprintf(`{"version":%d,"title":"t","parts":[{"part":1,"text":"SELECT 1"}]}`, edited.Version), nil)
	f.want(400, f.ana, "PUT", "/"+p.ID, fmt.Sprintf(`{"version":%d,"title":"t","parts":[{"part":1,"statement":"SELECT 1"}]}`, edited.Version), nil)
	require.Equal(t, want, data.ran)

	fresh := f.change(edited, "refresh")
	want = append(want, want[1])
	require.Equal(t, want, data.ran, "only what the page still shows runs")
	back := f.change(f.change(fresh, "undo"), "undo")
	require.Len(t, back.Parts, 3)
	assert.False(t, back.CanUndo)
	f.want(409, f.ana, "POST", "/"+p.ID+"/undo", fmt.Sprintf(`{"version":%d}`, back.Version), nil)
	f.want(204, f.ana, "DELETE", "/"+p.ID, "", nil)
	assert.Equal(t, want, data.ran)
}

// Two clicks at once give one page.
func TestTesterTwoClicksMakeOnePage(t *testing.T) {
	f := newFixture(t, true)
	columns, rows := testerTable(12, 3)
	data := testerWith(testerQuery, columns, rows)
	data.slow = 200 * time.Millisecond
	f.serve(data, &config.Config{})
	f.answered(data, "How many?", "Here.", assistant.QueryCard{Statement: testerQuery})
	var wg sync.WaitGroup
	got := make([]*httptest.ResponseRecorder, 4)
	for i := range got {
		wg.Go(func() { got[i] = f.call(f.ana, "POST", "", theAnswer) })
	}
	wg.Wait()
	for _, w := range got {
		assert.Equal(t, 200, w.Code)
		assert.Equal(t, got[0].Body.String(), w.Body.String())
	}
	var l List
	f.want(200, f.ana, "GET", "", "", &l)
	assert.Len(t, l.Pages, 1)
}

// Whatever a source or Marmot says of a query that did not run, the person is told why in plain words and there is no page.
func TestTesterNoRefusalRepeatsWhatTheSourceSaid(t *testing.T) {
	f := newFixture(t, true)
	const other = "SELECT count(*) AS n FROM secret_ledger"
	columns, rows := testerTable(12, 3)
	data := testerWith(testerQuery, columns, rows)
	data.columns[other] = []string{"n"}
	f.serve(data, &config.Config{})
	f.answered(data, "How many?", "Here.", assistant.QueryCard{Statement: testerQuery}, assistant.QueryCard{Statement: other})
	const said = `relation "secret_ledger" does not exist (SQLSTATE 42P01) at 10.0.0.7:5432 user=svc password=hunter2`
	for name, c := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"a statement that failed": {&dataquery.FailedError{Message: said}, 502, "source_failed"},
		"a source that is down":   {fmt.Errorf("dial tcp 10.0.0.7:5432: %w", errors.New(said)), 502, "source_failed"},
		"out of time":             {fmt.Errorf("%s: %w", said, context.DeadlineExceeded), 502, "source_failed"},
		"cancelled":               {dataquery.ErrCancelled, 502, "source_failed"},
		"plugins still loading":   {dataquery.ErrPluginsLoading, 502, "source_failed"},
		"refused":                 {&dataquery.DeniedError{Refusal: dataquery.Refusal{Reason: said}}, 403, "not_allowed"},
		"gone":                    {fmt.Errorf("%s: %w", said, dataquery.ErrSourceNotFound), 409, "source_gone"},
	} {
		data.errs[other] = c.err
		w := f.call(f.ana, "POST", "", theAnswer)
		assert.Equal(t, c.status, w.Code, name)
		assert.Contains(t, w.Body.String(), c.code, name)
		for _, secret := range []string{"secret_ledger", "SQLSTATE", "10.0.0.7", "hunter2", "SELECT"} {
			assert.NotContains(t, w.Body.String(), secret, name)
		}
	}
	var l List
	f.want(200, f.ana, "GET", "", "", &l)
	assert.Empty(t, l.Pages)
	var left int
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM pages) + (SELECT count(*) FROM page_takes) + (SELECT count(*) FROM page_versions)`).Scan(&left))
	assert.Zero(t, left)

	// A refresh where nothing can be read leaves the page as it was
	delete(data.errs, other)
	data.rows[other] = [][]any{{5}}
	p := f.made()
	data.errs[other], data.errs[testerQuery] = &dataquery.FailedError{Message: said}, &dataquery.FailedError{Message: said}
	_, data.rows[testerQuery] = testerTable(99, 98)
	w := f.call(f.ana, "POST", "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version))
	assert.Equal(t, 502, w.Code)
	var after Page
	f.want(200, f.ana, "GET", "/"+p.ID, "", &after)
	assert.Equal(t, p, after)

	// One that reads some of it says which part is old, in none of the source's words
	delete(data.errs, testerQuery)
	w = f.call(f.ana, "POST", "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version))
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "source_failed")
	for _, secret := range []string{"SQLSTATE", "10.0.0.7", "hunter2"} {
		assert.NotContains(t, w.Body.String(), secret)
	}
}

// Nobody but the owner, in their own web sign-in, reaches anything, and the refusal is the same for a page that is there and one that is not.
func TestTesterARefusalDoesNotTellWhetherAPageExists(t *testing.T) {
	f := newFixture(t, true)
	columns, rows := testerTable(12, 3)
	data := testerWith(testerQuery, columns, rows)
	cfg := &config.Config{}
	cfg.Auth.Anonymous.Enabled, cfg.Auth.Anonymous.Role = true, "admin"
	f.serve(data, cfg)
	f.answered(data, "How many?", "Here.", assistant.QueryCard{Statement: testerQuery})
	p := f.made()
	ran := len(data.ran)

	users := user.NewService(user.NewPostgresRepository(f.db))
	boss, err := users.Create(t.Context(), user.CreateUserInput{Username: "boss", Name: "Boss", Password: "a-long-password", RoleNames: []string{auth.AdminRoleName}})
	require.NoError(t, err)
	_, err = f.db.Exec(t.Context(), `UPDATE users SET must_change_password = false WHERE id = $1`, boss.ID)
	require.NoError(t, err)
	admin, err := f.auth.GenerateToken(t.Context(), boss, nil)
	require.NoError(t, err)
	k, err := users.CreateAPIKey(t.Context(), boss.ID, "automation", nil)
	require.NoError(t, err)

	const missing = "11111111-2222-4333-8444-555555555555"
	call := func(who, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/pages"+path, strings.NewReader(body))
		switch who {
		case "an admin":
			r.Header.Set("Authorization", "Bearer "+admin)
		case "another person":
			r.Header.Set("Authorization", "Bearer "+f.ben)
		case "an admin's API key":
			r.Header.Set("X-API-Key", k.Key)
		case "the owner's API key":
			r.Header.Set("X-API-Key", f.key)
		case "the owner's API key beside a sign-in":
			r.Header.Set("X-API-Key", f.key)
			r.Header.Set("Authorization", "Bearer "+f.ana)
		case "an app of the owner":
			r.Header.Set("Authorization", "Bearer "+f.app)
		case "the assistant, as the owner":
			r.Header.Set("Authorization", "Bearer "+f.ana)
			r = r.WithContext(origin.WithAssistant(r.Context()))
		case "a broken token":
			r.Header.Set("Authorization", "Bearer "+f.ana+"x")
		}
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		return w
	}
	version := fmt.Sprintf(`{"version":%d}`, p.Version)
	for who, want := range map[string]int{
		"an admin": 404, "another person": 404, "an admin's API key": 403, "the owner's API key": 403, "the owner's API key beside a sign-in": 403,
		"an app of the owner": 403, "the assistant, as the owner": 403, "nobody, on an open instance": 403, "a broken token": 401,
	} {
		for _, c := range []struct{ method, path, body string }{
			{"GET", "/%s", ""},
			{"PUT", "/%s", fmt.Sprintf(`{"version":%d,"title":"Mine","parts":[{"part":1}]}`, p.Version)},
			{"PUT", "/%s", `{"version":99,"title":"","parts":[]}`},
			{"POST", "/%s/refresh", version},
			{"POST", "/%s/refresh", `{"version":99}`},
			{"POST", "/%s/undo", version},
			{"DELETE", "/%s", ""},
		} {
			there, gone := call(who, c.method, fmt.Sprintf(c.path, p.ID), c.body), call(who, c.method, fmt.Sprintf(c.path, missing), c.body)
			name := who + ": " + c.method + " " + c.path + " " + c.body
			assert.Equal(t, want, there.Code, "%s: %s", name, there.Body)
			assert.Equal(t, gone.Code, there.Code, name)
			assert.Equal(t, gone.Body.String(), there.Body.String(), name)
		}
		if w := call(who, "GET", "", ""); want == 404 {
			assert.NotContains(t, w.Body.String(), p.ID, who)
		} else {
			assert.Equal(t, want, w.Code, who)
		}
		assert.Equal(t, want, call(who, "POST", "", theAnswer).Code, who)
	}
	assert.Len(t, data.ran, ran)
	var after Page
	f.want(200, f.ana, "GET", "/"+p.ID, "", &after)
	assert.Equal(t, p, after)
}

// What a person or a script may type in place of an id is no page.
func TestTesterAnIDThatIsNoneIsNotFound(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	for _, id := range []string{"x", "%27", "00000000-0000-0000-0000-000000000000", "urn:uuid:" + p.ID, "%7B" + p.ID + "%7D", strings.ReplaceAll(p.ID, "-", ""), strings.ToUpper(p.ID)} {
		for _, c := range [][3]string{{"GET", "", ""}, {"POST", "/undo", `{"version":7}`}, {"POST", "/refresh", `{"version":7}`}, {"DELETE", "", ""}} {
			// Another person's sign-in, so nothing is found however the id is read
			if w := f.call(f.ben, c[0], "/"+id+c[1], c[2]); w.Code != 404 {
				t.Errorf("%s %s%s: %d %s", c[0], id, c[1], w.Code, w.Body)
			}
		}
	}
}
