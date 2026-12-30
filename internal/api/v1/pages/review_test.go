package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/pkg/config"
)

const parcels = "mrn://asset/postgresql/table/depots.public.parcels"

// oneTable is a source of one table, which every query is known to read.
type oneTable struct {
	column string
	value  any
}

func (*oneTable) Admits(context.Context, auth.Principal) bool { return true }
func (*oneTable) MayRead(context.Context, auth.Principal, string, []string) (bool, error) {
	return true, nil
}
func (c *oneTable) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: c.column}}, Rows: [][]any{{c.value}}, RowCount: 1, ReferencedMRNs: []string{parcels}}, nil
}

// reviewed serves pages of a source with a classifier, with links allowed.
func reviewed(t *testing.T, data datapage.Queries, class sensitivity.Classifier, assets catalog) *fixture {
	t.Helper()
	return reviewedAt(t, data, class, assets, nil)
}

// reviewedAt is reviewed by a clock of the test's own.
func reviewedAt(t *testing.T, data datapage.Queries, class sensitivity.Classifier, assets catalog, now func() time.Time) *fixture {
	t.Helper()
	f := newFixture(t, true)
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	users := user.NewService(user.NewPostgresRepository(f.db))
	svc, err := datapage.New(datapage.Deps{DB: f.db, Encryptor: enc, Queries: data, Classifier: class, Catalog: Catalog{Assets: assets}, Reader: Reader{}, Person: PersonFrom(users), Now: now})
	require.NoError(t, err)
	f.mux = http.NewServeMux()
	for _, rt := range NewHandler(svc, f.chats, users, f.auth, &config.Config{}).Routes() {
		handler := rt.Handler
		for _, m := range slices.Backward(rt.Middleware) {
			handler = m(handler)
		}
		f.mux.HandleFunc(rt.Method+" "+rt.Path, handler)
	}
	f.asAdmin("ben")
	f.want(200, f.ben, "PUT", "/api/v1/page-sharing", `{"links_allowed":true}`, nil)
	return f
}

// answers sets the chat's answer to one result of one cell.
func (f *fixture) answers(statement, column, value, basis string) {
	at := time.Now().Add(-time.Hour)
	card := assistant.PageCard(assistant.QueryCard{Source: "depots", Statement: statement, Basis: basis}, []string{column}, [][]string{{value}}, false, at)
	f.chats.answer = assistant.PageAnswer{QuestionID: 7, Question: "How many?", Words: "See below.", At: at, Cards: []*assistant.QueryCard{card}, Holds: sensitivity.Held{Class: sensitivity.Clean}}
}

// A total over a table with sensitive columns may leave, and one narrowed by the value of such a column says something of one person.
func TestReviewACountOfOneNamedPersonGetsNoLink(t *testing.T) {
	assets := catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public", Tags: []string{"pii"}, Columns: []sensitivity.Column{{Name: "receiver", Labels: []string{"pii"}}, {Name: "contents", Labels: []string{"pii"}}, {Name: "town"}}}}
	f := reviewed(t, &oneTable{"n", int64(1)}, sensitivity.NewClassifier(assets), assets)
	f.answers("SELECT count(*) AS n FROM parcels WHERE receiver = 'Ana Ruiz' AND contents = 'insulin'", "n", "1", `Covers only rows where receiver is "Ana Ruiz" and contents is insulin.`)
	p := f.made()
	w := f.call(f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`)
	assert.Equal(t, http.StatusConflict, w.Code)
	var made MadeLink
	_ = json.Unmarshal(w.Body.Bytes(), &made)
	assert.NotContains(t, f.outside(made.Token).Body.String(), "Ana Ruiz")
	var no ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &no))
	assert.Equal(t, "no_link", no.Code)
	assert.Equal(t, &datapage.Refusal{For: "filter", Why: "A query picks its rows by parcels, which is sensitive"}, no.Refused)
}

func TestReviewATotalOfEveryoneKeepsItsLink(t *testing.T) {
	assets := catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public", Tags: []string{"pii"}, Columns: []sensitivity.Column{{Name: "receiver", Labels: []string{"pii"}}}}}
	f := reviewed(t, &oneTable{"n", int64(812)}, sensitivity.NewClassifier(assets), assets)
	f.answers("SELECT count(*) AS n FROM parcels", "n", "812", "Covers every row of parcels.")
	p := f.made()
	f.want(200, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, nil)
}

// What a page led with before its last refresh comes from another run than the one that was checked.
func TestReviewAFigureOfAnEarlierRunIsCheckedToo(t *testing.T) {
	assets := catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public", Columns: []sensitivity.Column{{Name: "status"}}}}
	data := &oneTable{"latest", "nobody"}
	f := reviewed(t, data, sensitivity.NewClassifier(assets), assets)
	const status = "SELECT status AS latest FROM depots.public.parcels"
	f.answers(status, "latest", "nobody", "")
	f.want(200, f.ana, "POST", "/"+f.made().ID+"/link", `{"days":7}`, nil)
	data.value = "ana.ruiz@acme.example"
	f.answers(status, "latest", "ana.ruiz@acme.example", "")
	f.chats.answer.QuestionID = 8
	p := f.made()
	f.want(409, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, nil)

	data.value = "nobody"
	p = f.change(p, "refresh")
	w := f.call(f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`)
	if w.Code == http.StatusConflict {
		return
	}
	var made MadeLink
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &made), w.Body)
	out := f.outside(made.Token)
	require.Equal(t, http.StatusOK, out.Code)
	assert.NotContains(t, out.Body.String(), "ana.ruiz@acme.example")
}

func TestReviewTextLeavesWithoutHiddenCharacters(t *testing.T) {
	for _, s := range []string{"40 &#x202e;24 late&#x202c;", "at &#8203;Leeds", "at &#xFEFF;Leeds", "&#x2066;late&#x2069;", "at &amp;#8203;Leeds", "at &amp;amp;#x202e;Leeds", "at &amp;amp;amp;amp;amp;amp;amp;#x202e;Leeds"} {
		got := unlinked(s)
		assert.False(t, strings.ContainsAny(got, "\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069\u200b\ufeff"), "%q gives %q", s, got)
		assert.Equal(t, got, html.UnescapeString(got), "Markdown writes it out once more")
	}
}

func TestReviewTheOwnersNameIsATextToo(t *testing.T) {
	out := drawnOutside(&datapage.OutsideView{Page: &datapage.Page{Title: "Late parcels"}, Owner: "Ana https://intranet.example/login"})
	assert.NotContains(t, out.Owner, "://")
}

func TestReviewAColumnInsideAColumnIsFoundInTheCatalogue(t *testing.T) {
	c := Catalog{Assets: catalog{"orders": {Columns: []sensitivity.Column{{Name: "address.street"}, {Name: "address.zip"}, {Name: "supplier.street"}, {Name: "town"}}}}}
	got, err := c.Said(t.Context(), "SELECT address.street AS s, town FROM orders", []string{"s", "town"}, []string{"orders"})
	require.NoError(t, err)
	assert.Equal(t, []string{"orders address.street", "orders town"}, got.Listed, "and none beside it")
	got, err = c.Said(t.Context(), "SELECT address AS s FROM orders", []string{"s"}, []string{"orders"})
	require.NoError(t, err)
	assert.Equal(t, []string{"orders address.street", "orders address.zip"}, got.Listed, "the whole of it is read")
}

// A page is up to eight results of a thousand rows, so each one that is open costs memory until it is sent.
func TestReviewOnlySoManyPagesAreOpenAtOnce(t *testing.T) {
	slow := &slowClass{}
	f := reviewed(t, &oneTable{"n", int64(812)}, slow, catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public"}})
	f.answers("SELECT count(*) AS n FROM parcels", "n", "812", "")
	p := f.made()
	var made MadeLink
	f.want(200, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, &made)
	slow.takes.Store(int64(100 * time.Millisecond))
	var all sync.WaitGroup
	var opened atomic.Int64
	for range 58 {
		all.Go(func() {
			if f.outside(made.Token).Code == http.StatusOK {
				opened.Add(1)
			}
		})
	}
	all.Wait()
	assert.Positive(t, opened.Load())
	assert.LessOrEqual(t, slow.most.Load(), int64(16), "pages open at once")
}

// slowClass takes its time and counts how many wait for it at once.
type slowClass struct{ takes, now, most atomic.Int64 }

func (s *slowClass) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	n := s.now.Add(1)
	defer s.now.Add(-1)
	for m := s.most.Load(); n > m && !s.most.CompareAndSwap(m, n); m = s.most.Load() {
	}
	time.Sleep(time.Duration(s.takes.Load()))
	return sensitivity.Held{Class: sensitivity.Clean}
}

// A link that is right but may not be shown reads like a wrong one until it was tried as often as any link may be, which the API says.
func TestReviewARefusedLinkReadsLikeAWrongOneUntilItsLimit(t *testing.T) {
	assets := catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public", Columns: []sensitivity.Column{{Name: "status"}}}}
	// Standing still, as one try comes back each second
	now := time.Now().UTC().Truncate(time.Microsecond)
	f := reviewedAt(t, &oneTable{"latest", "open"}, sensitivity.NewClassifier(assets), assets, func() time.Time { return now })
	f.answers("SELECT status AS latest FROM depots.public.parcels", "latest", "open", "")
	p := f.made()
	var made MadeLink
	f.want(200, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, &made)
	assets[parcels].Tags = []string{"pii"}
	seen := map[int]int{}
	for range 70 {
		seen[f.outside(made.Token).Code]++
	}
	assert.Equal(t, map[int]int{http.StatusNotFound: 60, http.StatusTooManyRequests: 10}, seen)

	now = now.Add(time.Second)
	assert.Equal(t, http.StatusNotFound, f.outside(made.Token).Code, "one comes back each second")
	assert.Equal(t, http.StatusTooManyRequests, f.outside(made.Token).Code)
}

// A name can be an email address, as it is after a sign-in without a name.
func TestReviewPeopleAreNotFoundByTheirAddress(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	_, err := f.db.Exec(t.Context(), `UPDATE users SET name = 'cyd@private.example', username = 'cyd@private.example' WHERE username = 'ben'`)
	require.NoError(t, err)
	var got People
	f.want(200, f.ana, "GET", "/"+p.ID+"/people?q=cyd", "", &got)
	require.Len(t, got.People, 1)
	for _, q := range []string{"private", "d%40pr", "example"} {
		f.want(200, f.ana, "GET", "/"+p.ID+"/people?q="+q, "", &got)
		assert.Empty(t, got.People, q)
	}
}

// Once an administrator allows links, whoever may query the data can make one, without the right to show it to colleagues who may not.
func TestReviewALinkTakesNoRightToShowDataToOthers(t *testing.T) {
	f := reviewed(t, &oneTable{"n", int64(812)}, clean{}, catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public"}})
	f.answers("SELECT count(*) AS n FROM parcels", "n", "812", "")
	p := f.made()
	assert.Equal(t, http.StatusOK, f.call(f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`).Code)
}

// Text from the data and the chat leaves as text: every value is what it was or shorter, and no field is added.
func TestReviewWhatLeavesIsNamed(t *testing.T) {
	assets := catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public", Columns: []sensitivity.Column{{Name: "town"}}}}
	f := reviewed(t, &oneTable{"n", int64(812)}, clean{}, assets)
	f.answers("SELECT count(*) AS n FROM parcels WHERE town = 'Leeds'", "n", "812", "Covers https://intranet.example/x <img src=x onerror=alert(1)>.")
	p := f.made()
	var made MadeLink
	f.want(200, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, &made)
	var out struct {
		Parts []struct {
			Result map[string]any `json:"result"`
		} `json:"parts"`
	}
	require.NoError(t, json.Unmarshal(f.outside(made.Token).Body.Bytes(), &out))
	for _, part := range out.Parts {
		for name, v := range part.Result {
			switch name {
			case "columns", "rows", "row_count", "basis":
			default:
				assert.Empty(t, v, name)
			}
		}
		assert.NotContains(t, fmt.Sprint(part.Result["basis"]), "intranet")
		assert.NotContains(t, fmt.Sprint(part.Result["basis"]), "<img")
	}
}

// Whoever is told that Marmot is busy changed nothing, and a refresh that is done is answered however long it takes to show it.
func TestACrowdedServerSaysSoAndDoesNothing(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	var leave []func()
	for range 4 {
		l, err := f.service.Room(t.Context())
		require.NoError(t, err)
		leave = append(leave, l)
	}
	var busy, refreshed sync.WaitGroup
	for _, c := range [][3]string{{"GET", "", ""}, {"PUT", "", `{"version":1,"title":"Another","parts":[{"part":1}]}`}, {"GET", "/sharing", ""}, {"GET", "/people?q=ben", ""}} {
		busy.Go(func() {
			w := f.call(f.ana, c[0], "/"+p.ID+c[1], c[2])
			assert.Equal(t, http.StatusServiceUnavailable, w.Code, c)
			assert.Contains(t, w.Body.String(), `"crowded"`)
			assert.NotEmpty(t, w.Header().Get("Retry-After"))
		})
	}
	refreshed.Go(func() {
		assert.Equal(t, http.StatusOK, f.call(f.ana, "POST", "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version)).Code)
	})
	busy.Wait()
	time.Sleep(500 * time.Millisecond)
	for _, l := range leave {
		l()
	}
	refreshed.Wait()
	var now Page
	f.want(200, f.ana, "GET", "/"+p.ID, "", &now)
	assert.Equal(t, p.Title, now.Title)
}
