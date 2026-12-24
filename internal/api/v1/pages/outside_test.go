package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func (f *fixture) outside(token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/page-link", nil)
	r.Header.Set(LinkHeader, token)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func TestSomeoneOutsideSeesThePageAndNothingAroundIt(t *testing.T) {
	f := newFixture(t, true)
	f.chats.answer.Words = "**40** are late at [Leeds](/discover/postgresql/table/parcels), see mrn://asset/postgresql/table/parcels or [the board][1].\n\n[1]: https://intranet.example/board"
	p := f.made()
	var e ErrorResponse
	f.want(403, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, &e)
	assert.Equal(t, "links_off", e.Code)
	f.want(403, f.ana, "PUT", "/api/v1/page-sharing", `{"links_allowed":true}`, nil)
	f.asAdmin("ben")
	f.want(200, f.ben, "PUT", "/api/v1/page-sharing", `{"links_allowed":true}`, nil)
	f.want(400, f.ana, "POST", "/"+p.ID+"/link", `{"days":90}`, nil)
	var made MadeLink
	f.want(200, f.ana, "POST", "/"+p.ID+"/link", `{"days":7}`, &made)
	require.NotNil(t, made.Sharing.Link.Current)

	w := f.outside(made.Token)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Contains(t, w.Header().Get("X-Robots-Tag"), "noindex")
	body := w.Body.String()
	for _, inside := range []string{"SELECT", "depots", "mrn:", "://", "/discover", p.ID, f.anaID, "query_id", "version", "resources", made.Token} {
		assert.NotContains(t, body, inside)
	}
	var out OutsidePage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	assert.Equal(t, "Where are parcels late?", out.Title)
	assert.Equal(t, "ana", out.Owner)
	assert.Equal(t, "**40** are late at Leeds, see … or the board.", strings.TrimSpace(out.Parts[0].Text))
	assert.Equal(t, [][]string{{"Leeds", "40"}, {"Hull", "2"}}, out.Parts[1].Result.Rows)
	assert.Equal(t, "Covers every row of parcels.", out.Parts[1].Result.Basis)

	var open OpenPages
	f.want(200, f.ben, "GET", "/api/v1/page-sharing", "", &open)
	require.Len(t, open.Pages, 1)
	assert.Equal(t, int64(1), open.Pages[0].Link.Openings)
	f.want(403, f.ana, "GET", "/api/v1/page-sharing", "", nil)
	f.want(403, f.ana, "DELETE", "/api/v1/page-sharing/"+p.ID, "", nil)

	// Every refusal reads the same
	wrong := f.outside(strings.Repeat("A", 43))
	f.want(200, f.ana, "DELETE", "/"+p.ID+"/link", "", nil)
	ended := f.outside(made.Token)
	for _, no := range []*httptest.ResponseRecorder{wrong, ended, f.outside("")} {
		assert.Equal(t, http.StatusNotFound, no.Code)
		assert.Equal(t, wrong.Body.String(), no.Body.String())
		assert.Equal(t, wrong.Header(), no.Header())
	}
	assert.Len(t, f.data.ran, 1, "looking runs nothing")
}

func TestALinkIsMadeInPersonOnly(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	for _, as := range []string{f.key, f.app} {
		f.want(403, as, "POST", "/"+p.ID+"/link", `{"days":7}`, nil)
		f.want(403, as, "DELETE", "/"+p.ID+"/link", "", nil)
	}
	f.want(404, f.ben, "POST", "/"+p.ID+"/link", `{"days":7}`, nil)
	f.want(404, f.ben, "DELETE", "/"+p.ID+"/link", "", nil)
	f.asAdmin("ana")
	for _, as := range []string{f.key, f.app} {
		f.want(403, as, "GET", "/api/v1/page-sharing", "", nil)
		f.want(403, as, "PUT", "/api/v1/page-sharing", `{"links_allowed":true}`, nil)
	}
}

// Every field an outsider gets is named here, so adding one is a decision.
func TestWhatLeavesIsNamed(t *testing.T) {
	r := datapage.Result{
		Query:   datapage.Query{Source: "depots", Statement: "SELECT secret", Format: "count", Unit: "GBP", Basis: "Covers every row."},
		Columns: []datapage.Column{{Name: "depot"}, {Name: "parcels"}}, Rows: [][]string{{"Leeds", "40"}}, Resources: []string{"mrn://x"}, QueryID: "q", Units: []string{"", "GBP"},
		Was: &datapage.Was{Value: "39"},
	}
	page := &datapage.Page{ID: "id", Title: "t", Parts: []datapage.Part{{Kind: datapage.KindWords, Text: "gone", Hidden: true}, {Kind: datapage.KindResult}}, Results: []datapage.Result{r}}
	raw, err := json.Marshal(drawnOutside(&datapage.OutsideView{Page: page, Owner: "Ana"}))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	keys := func(m map[string]any) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	assert.Equal(t, []string{"owner", "parts", "taken_at", "title"}, keys(got))
	parts := got["parts"].([]any)
	require.Len(t, parts, 1, "hidden words stay with the owner")
	part := parts[0].(map[string]any)
	assert.Equal(t, []string{"kind", "result", "units", "was"}, keys(part))
	result := part["result"].(map[string]any)
	assert.Empty(t, result["source"])
	assert.Empty(t, result["statement"])
}

func TestTextsLoseTheirLinks(t *testing.T) {
	for in, want := range map[string]string{
		"40 of 1,200 [sic] at Leeds":                                            "40 of 1,200 [sic] at Leeds",
		"see [a [b] c](http://x/(y)) now":                                       "see a [b] c now",
		"[a [b [c]]](/discover/x)":                                              "a [b [c]]",
		"[a](/x(1(2)))":                                                         "a",
		`[a\]](/discover/x)`:                                                    `a\]`,
		"![chart](https://x/y.png)":                                             "chart",
		"[![x](/a)](/b)":                                                        "x",
		"<https://x.example/y>, www.x.example and http://a/b":                   "…, … and …",
		`<a href="/discover/x">here</a>`:                                        "here</a>",
		"postgres://app@db.internal/x":                                          "…",
		"3 < 4 and 5 > 2, n<b and c>d":                                          "3 < 4 and 5 > 2, n<b and c>d",
		"[ref]\n\n[ref]:\n  /discover/x":                                        "ref\n\n",
		"[here][ref]\n\n> [REF]: /discover/x \"title\"":                         "here\n\n",
		"[Q1]: 45 parcels were late":                                            "[Q1]: 45 parcels were late",
		"array[1] and km/h, and/or, 1/2, /week":                                 "array[1] and km/h, and/or, 1/2, /week",
		"/pages/077d9def-5177-4c3f and localhost:18902/pages/1":                 "… and …",
		"`mrn://asset/table/x`":                                                 "`…`",
		"http&#58;//x/y and [a]&#40;/x&#x29;":                                   "… and a",
		"Ask olive@example.test or [her](mailto:o@example.test)":                "Ask olive or her",
		"Late 10:30/11:30, Late:630/1890, from 09:00/17:00":                     "Late 10:30/11:30, Late:630/1890, from 09:00/17:00",
		"Hull:120/Leeds:80, date:2026/12 and 24/7":                              "Hull:120/Leeds:80, date:2026/12 and 24/7",
		"x <y and src = 4 and z> w":                                             "x <y and src = 4 and z> w",
		"R&D cost 5 @ 3, 40 (12) and up. Next":                                  "R&D cost 5 @ 3, 40 (12) and up. Next",
		`[a](/x '(')`:                                                           "[a] (/x '(')",
		"**/discover/table/x**, [/discover/x], “/a/b”":                          "**…**, […], “…”",
		"at=/discover/x — /discover/y":                                          "at=… — …",
		"marmot.example.com/discover/x, 10.0.0.5/pages/x":                       "… …",
		"marmot.internal:8080 and mrn:asset/table/x":                            "… and …",
		`see \\server\share\x`:                                                  "see …",
		"/disco&#118;er/x or ../pages/x":                                        "… or …",
		"olive&commat;example.test, olive&#64;example.test":                     "olive, olive",
		`olive@example\.test, olive@**example.test**`:                           "olive, olive**",
		"olive@corp, olive@localhost, git@example.test":                         "olive, olive, git",
		"warehouse.corp.internal and pg-1.eu-west-1.rds.amazonaws.com":          "… and …",
		"10.20.30.40, app:hunter2@10.0.0.5, olive@10.1.2.3, db.lan":             "…, …, …, …",
		"in depots.public.parcels, and 1.234.567 of Booking.com":                "in …, and 1.234.567 of Booking.com",
		"1.234.567.890 €, 2.500.000.000, 1.234.567.890,50 EUR, 192.168.100.200": "1.234.567.890 €, 2.500.000.000, 1.234.567.890,50 EUR, …",
		"Patient MRN:0012345, arn:aws:s3:::bucket/key, s3:bucket/key":           "Patient MRN:0012345, … …",
		"jdbc:oracle:thin:@db01:1521:orcl":                                      "…",
		"olive@&#x34F;example.test":                                             "olive",
		"Leeds:12000/day, Late:1890/month, 3 €/kg/day, db01:5432/shop":          "Leeds:12000/day, Late:1890/month, 3 €/kg/day, …",
	} {
		assert.Equal(t, want, unlinked(in), in)
	}
}

func TestLongTextsOfBracketsAreReadQuickly(t *testing.T) {
	for _, s := range []string{"[", "[a](", "[]", "!["} {
		start := time.Now()
		unlinked(strings.Repeat(s, 60_000/len(s)))
		assert.Less(t, time.Since(start), time.Second, s)
	}
	for _, s := range []string{"a.lan.", "1.1.1.1.", "1.1.1.1:", "aa.aa.aa%", "10.0.0.1-", "aa.aa.aa:"} {
		start := time.Now()
		unlinked(strings.Repeat(s, 60_000/len(s)))
		assert.Less(t, time.Since(start), time.Second, s)
	}
	nested := strings.Repeat("[", 10_000) + strings.Repeat("](x)", 10_000)
	start := time.Now()
	unlinked(nested)
	assert.Less(t, time.Since(start), time.Second)
}

// A column that was renamed or taken out of the catalogue is no longer listed, and one the statement does not name never was. Labels count for a table and for the columns the statement reads.
func TestWhatTheCatalogueSaysOfAStatement(t *testing.T) {
	parcels := "mrn://asset/table/parcels"
	c := Catalog{Assets: catalog{parcels: &sensitivity.Asset{
		MRN: parcels, Name: "parcels", Tags: []string{"logistics"}, Terms: []string{"Parcel"},
		Columns: []sensitivity.Column{{Name: "Depot"}, {Name: "late", Labels: []string{"internal"}}, {Name: "weight", Labels: []string{"heavy"}}},
		Marked:  []sensitivity.Column{{Name: "depot", Labels: []string{"Site"}}},
	}}}
	table := []datapage.Label{{On: "parcels", Name: "logistics"}, {On: "parcels", Name: "Parcel", Term: true}}
	late, weight, depot := datapage.Label{On: "parcels.late", Name: "internal", Term: true}, datapage.Label{On: "parcels.weight", Name: "heavy", Term: true}, datapage.Label{On: "parcels.depot", Name: "Site", Term: true}
	for statement, want := range map[string]struct {
		columns, listed []string
		labels          []datapage.Label
	}{
		`SELECT "Depot", count(*) AS n FROM parcels WHERE late`: {[]string{"depot", "n"}, []string{parcels + " depot", parcels + " late"}, []datapage.Label{late, depot}},
		`SELECT count(*) AS n FROM parcels`:                     {[]string{"n"}, nil, nil},
		`SELECT * FROM parcels`:                                 {[]string{"depot", "late", "weight"}, []string{parcels + " depot", parcels + " late", parcels + " weight"}, []datapage.Label{late, weight, depot}},
		`SELECT to_json(p) AS j FROM parcels p`:                 {[]string{"j"}, nil, []datapage.Label{late, weight, depot}},
	} {
		got, err := c.Said(t.Context(), statement, want.columns, []string{parcels, "mrn://asset/table/gone"})
		require.NoError(t, err)
		assert.Equal(t, want.listed, got.Listed, statement)
		assert.Equal(t, append(slices.Clone(table), want.labels...), got.Labels, statement)
	}
}
