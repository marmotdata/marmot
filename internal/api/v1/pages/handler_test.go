package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

const byDepot = "SELECT depot, count(*) AS parcels FROM parcels GROUP BY depot"

// depots is a source with one table, asked by whoever runs a query.
type depots struct {
	rows [][]any
	err  error
	ran  []string
	// refused are the ids of people who may query nothing
	refused map[string]bool
}

func (d *depots) Admits(_ context.Context, p auth.Principal) bool { return !d.refused[p.ID()] }

func (d *depots) MayRead(ctx context.Context, p auth.Principal, _ string, _ []string) (bool, error) {
	return d.Admits(ctx, p), nil
}

func (d *depots) Query(_ context.Context, p auth.Principal, in dataquery.QueryInput, client string) (*dataquery.QueryResult, error) {
	d.ran = append(d.ran, client+" "+p.ID())
	if d.err != nil {
		return nil, d.err
	}
	return &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "depot"}, {Name: "parcels"}}, Rows: d.rows, RowCount: int64(len(d.rows))}, nil
}

type clean struct{}

func (clean) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	return sensitivity.Held{Class: sensitivity.Clean}
}

// chats holds one answer, of the person with the id owner.
type chats struct {
	owner  string
	answer assistant.PageAnswer
}

func (c *chats) PageAnswer(_ context.Context, userID, conversationID string, _ int64) (*assistant.PageAnswer, error) {
	if userID != c.owner || conversationID != "c1" {
		return nil, assistant.ErrNotFound
	}
	a := c.answer
	return &a, nil
}

type fixture struct {
	t     *testing.T
	db    *pgxpool.Pool
	mux   *http.ServeMux
	data  *depots
	chats *chats
	auth  auth.Service
	// service is what the routes are of, unless a test serves another
	service *datapage.Service
	// ana and ben are people with their own sign-in, key is ana's API key and app a token an app holds for her.
	ana, ben, key, app string
	anaID              string
}

func newFixture(t *testing.T, withKey bool) *fixture {
	t.Helper()
	ctx := t.Context()
	f := &fixture{t: t, db: pgtest.TempDB(t), mux: http.NewServeMux(), data: &depots{rows: [][]any{{"Leeds", int64(40)}, {"Hull", int64(2)}}}}
	var enc *crypto.Encryptor
	if withKey {
		key, err := crypto.GenerateKey()
		require.NoError(t, err)
		enc, err = crypto.NewEncryptor(key)
		require.NoError(t, err)
	}
	users := user.NewService(user.NewPostgresRepository(f.db))
	f.auth = auth.NewService(auth.NewPostgresRepository(f.db), users)
	common.SetAudienceResolver(auth.NewFlatAudience(f.db))
	person := func(name string) *user.User {
		u, err := users.Create(ctx, user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{"user"}})
		require.NoError(t, err)
		_, err = f.db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		require.NoError(t, err)
		return u
	}
	token := func(u *user.User) string {
		s, err := f.auth.GenerateToken(ctx, u, nil)
		require.NoError(t, err)
		return s
	}
	ana, ben := person("ana"), person("ben")
	app, err := f.auth.GenerateTokenForClient(ctx, ana, "some-app", "", nil)
	require.NoError(t, err)
	f.anaID, f.ana, f.ben, f.app = ana.ID, token(ana), token(ben), app
	k, err := users.CreateAPIKey(ctx, ana.ID, "automation", nil)
	require.NoError(t, err)
	f.key = k.Key

	at := time.Now().Add(-time.Hour)
	card := assistant.PageCard(assistant.QueryCard{Source: "depots", Statement: byDepot, Basis: "Covers every row of parcels."}, []string{"depot", "parcels"}, [][]string{{"Leeds", "40"}, {"Hull", "2"}}, false, at)
	f.chats = &chats{owner: ana.ID, answer: assistant.PageAnswer{QuestionID: 7, Question: "Where are parcels late?", Words: "**40** are late at Leeds.", At: at, Cards: []*assistant.QueryCard{card}, Holds: sensitivity.Held{Class: sensitivity.Clean}}}

	svc, err := datapage.New(datapage.Deps{DB: f.db, Encryptor: enc, Queries: f.data, Classifier: clean{}, Catalog: Catalog{Assets: catalog{}}, Reader: Reader{}, Person: PersonFrom(users)})
	require.NoError(t, err)
	f.service = svc
	for _, rt := range NewHandler(svc, f.chats, users, f.auth, &config.Config{}).Routes() {
		handler := rt.Handler
		for _, m := range slices.Backward(rt.Middleware) {
			handler = m(handler)
		}
		f.mux.HandleFunc(rt.Method+" "+rt.Path, handler)
	}
	return f
}

func (f *fixture) call(as, method, path, body string) *httptest.ResponseRecorder {
	if !strings.HasPrefix(path, "/api/") {
		path = "/api/v1/pages" + path
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if as == f.key {
		r.Header.Set("X-API-Key", as)
	} else if as != "" {
		r.Header.Set("Authorization", "Bearer "+as)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

// want calls and reads an answer with a status into out.
func (f *fixture) want(status int, as, method, path, body string, out any) {
	f.t.Helper()
	w := f.call(as, method, path, body)
	require.Equal(f.t, status, w.Code, "%s %s: %s", method, path, w.Body)
	if out != nil {
		require.NoError(f.t, json.Unmarshal(w.Body.Bytes(), out))
	}
}

const theAnswer = `{"conversation_id":"c1","message_id":9}`

func (f *fixture) made() Page {
	f.t.Helper()
	var m Made
	f.want(200, f.ana, "POST", "", theAnswer, &m)
	var p Page
	f.want(200, f.ana, "GET", "/"+m.ID, "", &p)
	return p
}

func TestAnAnswerBecomesAPageItsOwnerSees(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()

	assert.Equal(t, "Where are parcels late?", p.Title)
	assert.False(t, p.CanUndo)
	require.Len(t, p.Parts, 2)
	assert.Equal(t, "**40** are late at Leeds.", p.Parts[0].Text)
	assert.Nil(t, p.Parts[0].WrittenFor, "the figures are the ones the words were written for")
	r := p.Parts[1].Result
	require.NotNil(t, r)
	assert.Equal(t, [][]string{{"Leeds", "40"}, {"Hull", "2"}}, r.Rows)
	assert.Equal(t, "Covers every row of parcels.", r.Basis)
	assert.Equal(t, byDepot, r.Statement)
	assert.Equal(t, []string{"page " + f.anaID}, f.data.ran, "the query runs once, as the owner")

	var again Made
	f.want(200, f.ana, "POST", "", theAnswer, &again)
	var l List
	f.want(200, f.ana, "GET", "", "", &l)
	assert.Equal(t, p.ID, again.ID)
	assert.True(t, l.Available)
	require.Len(t, l.Pages, 1)
	require.NotNil(t, l.Pages[0].MadeFrom)
	assert.EqualValues(t, 7, *l.Pages[0].MadeFrom)
	assert.Len(t, f.data.ran, 1, "looking runs nothing")
}

func TestAPageIsEditedRefreshedUndoneAndDeleted(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	path := "/" + p.ID

	var edited Page
	f.want(200, f.ana, "PUT", path, fmt.Sprintf(`{"version":%d,"title":"Late parcels","parts":[{"part":1},{"part":0}]}`, p.Version), &edited)
	assert.Equal(t, "Late parcels", edited.Title)
	assert.Equal(t, "result", edited.Parts[0].Kind)
	assert.True(t, edited.CanUndo)

	f.data.rows = [][]any{{"Leeds", int64(35)}, {"Hull", int64(9)}}
	var fresh Page
	f.want(200, f.ana, "POST", path+"/refresh", fmt.Sprintf(`{"version":%d}`, edited.Version), &fresh)
	assert.Equal(t, "35", fresh.Parts[0].Result.Rows[0][1])
	assert.Equal(t, []string{"40"}, fresh.Parts[1].Stale)
	assert.NotNil(t, fresh.Parts[1].WrittenFor)

	var e ErrorResponse
	f.want(409, f.ana, "POST", path+"/undo", fmt.Sprintf(`{"version":%d}`, edited.Version), &e)
	assert.Equal(t, "changed", e.Code)
	var back Page
	f.want(200, f.ana, "POST", path+"/undo", fmt.Sprintf(`{"version":%d}`, fresh.Version), &back)
	assert.Equal(t, "40", back.Parts[0].Result.Rows[0][1])
	assert.Empty(t, back.Parts[1].Stale)

	f.want(204, f.ana, "DELETE", path, "", nil)
	f.want(404, f.ana, "GET", path, "", &e)
	assert.Equal(t, "not_found", e.Code)
}

func TestNobodyElseReachesAPage(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	ran := len(f.data.ran)
	version := fmt.Sprintf(`{"version":%d}`, p.Version)
	edit := fmt.Sprintf(`{"version":%d,"title":"Mine","parts":[{"part":1}]}`, p.Version)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "", ""},
		{"POST", "", theAnswer},
		{"GET", "/" + p.ID, ""},
		{"PUT", "/" + p.ID, edit},
		{"POST", "/" + p.ID + "/refresh", version},
		{"POST", "/" + p.ID + "/undo", version},
		{"DELETE", "/" + p.ID, ""},
	} {
		name := c.method + " " + c.path
		assert.Equal(t, 401, f.call("", c.method, c.path, c.body).Code, name)
		for who, as := range map[string]string{"an API key": f.key, "an app": f.app} {
			w := f.call(as, c.method, c.path, c.body)
			assert.Equal(t, 403, w.Code, "%s as %s", name, who)
			assert.Contains(t, w.Body.String(), "own_sign_in_required", "%s as %s", name, who)
		}
		if c.method == "GET" && c.path == "" {
			var l List
			f.want(200, f.ben, c.method, c.path, c.body, &l)
			assert.Empty(t, l.Pages)
			continue
		}
		w := f.call(f.ben, c.method, c.path, c.body)
		assert.Equal(t, 404, w.Code, "%s as another person: %s", name, w.Body)
	}
	assert.Len(t, f.data.ran, ran)

	_, err := f.db.Exec(t.Context(), `DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE resource_type = 'pages' AND action = 'manage')`)
	require.NoError(t, err)
	assert.Equal(t, 403, f.call(f.ana, "DELETE", "/"+p.ID, "").Code)
	assert.Equal(t, 200, f.call(f.ana, "GET", "/"+p.ID, "").Code)
}

func TestWhyAPageIsNotMadeIsSaidPlainly(t *testing.T) {
	f := newFixture(t, true)
	for code, c := range map[string]struct {
		err    error
		status int
	}{
		"not_allowed":   {&dataquery.DeniedError{}, 403},
		"source_gone":   {dataquery.ErrSourceNotFound, 409},
		"source_failed": {errors.Join(dataquery.ErrQueryFailed, errors.New(`relation "secret_ledger" does not exist at 10.0.0.7`)), 502},
	} {
		f.data.err = c.err
		var e ErrorResponse
		f.want(c.status, f.ana, "POST", "", theAnswer, &e)
		assert.Equal(t, code, e.Code)
		assert.Equal(t, "depots", e.Source)
		assert.Contains(t, e.Error, "depots")
		assert.NotContains(t, e.Error, "secret_ledger")
	}
	var l List
	f.want(200, f.ana, "GET", "", "", &l)
	assert.Empty(t, l.Pages)
}

func TestWithoutAnEncryptionKeyThereAreNoPages(t *testing.T) {
	f := newFixture(t, false)
	var l List
	f.want(200, f.ana, "GET", "", "", &l)
	assert.False(t, l.Available)
	assert.NotNil(t, l.Pages)
	var e ErrorResponse
	f.want(409, f.ana, "POST", "", theAnswer, &e)
	assert.Equal(t, "no_key", e.Code)
	assert.Empty(t, f.data.ran)
}

func TestAChartSaysWhatItsTotalWas(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	require.Nil(t, p.Parts[1].Was)

	f.data.rows = [][]any{{"Leeds", int64(35)}, {"Hull", int64(9)}, {"Derby", int64(1)}}
	f.want(200, f.ana, "POST", "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version), &p)
	require.NotNil(t, p.Parts[1].Was)
	assert.Equal(t, "42", p.Parts[1].Was.Value)

	f.data.rows = [][]any{{"Leeds", int64(30)}, {"Hull", int64(15)}}
	var again Page
	f.want(200, f.ana, "POST", "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version), &again)
	assert.Nil(t, again.Parts[1].Was, "45 both times")
}

func TestOnlyFiguresOfOneKindAreCompared(t *testing.T) {
	result := func(columns []string, rows ...[]string) datapage.Result {
		r := datapage.Result{Query: datapage.Query{Source: "s", Statement: "SELECT 1"}, Rows: rows}
		for _, c := range columns {
			r.Columns = append(r.Columns, datapage.Column{Name: c})
		}
		return r
	}
	two := []string{"depot", "cost"}
	chart := result(two, []string{"Leeds", "3.10"}, []string{"Hull", "1"})
	cut := chart
	cut.Truncated = true
	averages := []string{"depot", "avg_cost"}
	for name, c := range map[string]struct {
		before, now datapage.Result
		was         string
	}{
		"a single value":              {result([]string{"n"}, []string{"295"}), result([]string{"n"}, []string{"320"}), "295"},
		"the same":                    {result([]string{"n"}, []string{"320"}), result([]string{"n"}, []string{"320"}), ""},
		"the same once rounded":       {result([]string{"n"}, []string{"0.30000000000000004"}), result([]string{"n"}, []string{"0.3"}), ""},
		"nothing before":              {result([]string{"n"}, []string{""}), result([]string{"n"}, []string{"3"}), ""},
		"a total":                     {chart, result(two, []string{"Leeds", "5"}, []string{"Hull", "1"}), "4.1"},
		"a total of part of the rows": {cut, result(two, []string{"Leeds", "5"}, []string{"Hull", "1"}), ""},
		"averages do not add up":      {result(averages, []string{"Leeds", "3"}, []string{"Hull", "1"}), result(averages, []string{"Leeds", "5"}, []string{"Hull", "1"}), ""},
		"a list that became one row":  {chart, result(two, []string{"Leeds", "5"}), ""},
	} {
		was, changed := Reader{}.Changed(c.before, c.now)
		assert.Equal(t, c.was != "", changed, name)
		if changed {
			assert.Equal(t, c.was, was, name)
		}
	}
}

type catalog map[string]*sensitivity.Asset

func (c catalog) Asset(_ context.Context, mrn string) (*sensitivity.Asset, error) { return c[mrn], nil }

func TestUnitsComeFromTheCatalogue(t *testing.T) {
	u := Catalog{Assets: catalog{
		"orders": {Columns: []sensitivity.Column{{Name: "total", Description: "Order total"}}, Marked: []sensitivity.Column{{Name: "TOTAL", Description: "In EUR"}}},
		"other":  {Columns: []sensitivity.Column{{Name: "id"}}},
	}}
	sum := "SELECT sum(total) AS revenue FROM orders"
	assert.Equal(t, []string{"EUR"}, u.Units(t.Context(), sum, []string{"revenue"}, []string{"orders"}), "what a person wrote of a column counts")
	assert.Equal(t, []string{"EUR"}, u.Units(t.Context(), sum, []string{"revenue"}, []string{"orders", "other"}))
	assert.Nil(t, u.Units(t.Context(), sum, []string{"revenue"}, []string{"orders", "unknown"}), "the column may be of a table the catalogue does not know")
	assert.Nil(t, u.Units(t.Context(), sum, []string{"revenue"}, []string{"unknown"}))

	p := drawn(&datapage.View{Mine: true, MayQuery: true, Page: &datapage.Page{Parts: []datapage.Part{{Kind: datapage.KindResult}}, Results: []datapage.Result{{
		Query: datapage.Query{Statement: sum}, Columns: []datapage.Column{{Name: "revenue"}}, Rows: [][]string{{"13611.61"}}, Units: []string{"EUR"},
	}}}})
	assert.Equal(t, "EUR", p.Parts[0].Result.Unit)
	p = drawn(&datapage.View{Mine: true, MayQuery: true, Page: &datapage.Page{Parts: []datapage.Part{{Kind: datapage.KindResult}}, Results: []datapage.Result{{
		Query: datapage.Query{Statement: sum, Format: "percent"}, Columns: []datapage.Column{{Name: "revenue"}}, Rows: [][]string{{"0.12"}}, Units: []string{"EUR"},
	}}}})
	assert.Empty(t, p.Parts[0].Result.Unit)
}

func TestAPageIsNotNamedByACredential(t *testing.T) {
	d := draftOf(&assistant.PageAnswer{Question: "How many orders are in postgres://app:Kestrel77blue@db.internal/shop?"})
	if d.Title != "How many orders are in postgres://app:[redacted]@db.internal/shop?" {
		t.Errorf("the title is %q", d.Title)
	}
}
