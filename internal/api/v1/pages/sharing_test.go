package pages

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/datapage"
)

func (f *fixture) id(name string) string {
	f.t.Helper()
	var id string
	require.NoError(f.t, f.db.QueryRow(f.t.Context(), `SELECT id::text FROM users WHERE username = $1`, name).Scan(&id))
	return id
}

// asAdmin lets a person share with people who cannot query.
func (f *fixture) asAdmin(name string) {
	f.t.Helper()
	_, err := f.db.Exec(f.t.Context(), `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = 'admin'`, f.id(name))
	require.NoError(f.t, err)
}

func TestAPageIsSharedWithAColleague(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	path, ben := "/"+p.ID, f.id("ben")
	body := `{"kind":"user","id":"` + ben + `"}`
	var e ErrorResponse
	f.want(404, f.ben, "GET", path, "", &e)

	var s datapage.Sharing
	f.want(200, f.ana, "POST", path+"/sharing", body, &s)
	require.Len(t, s.Shares, 1)
	assert.Equal(t, "ben", s.Shares[0].Name)
	assert.False(t, s.Shares[0].Beyond, "ana may not show data to people who cannot query it")

	var seen Page
	f.want(200, f.ben, "GET", path, "", &seen)
	assert.False(t, seen.Mine)
	assert.Equal(t, "ana", seen.Owner)
	assert.Equal(t, byDepot, seen.Parts[1].Result.Statement)
	var l List
	f.want(200, f.ben, "GET", "", "", &l)
	assert.Empty(t, l.Pages)
	require.Len(t, l.Shared, 1)
	assert.Equal(t, "Where are parcels late?", l.Shared[0].Title)

	for _, c := range [][3]string{
		{"PUT", path, `{"version":1,"title":"x","parts":[{"part":0}]}`}, {"POST", path + "/refresh", `{"version":1}`}, {"POST", path + "/undo", `{"version":1}`}, {"DELETE", path, ""},
		{"GET", path + "/sharing", ""}, {"POST", path + "/sharing", body}, {"DELETE", path + "/sharing/user/" + ben, ""},
	} {
		f.want(404, f.ben, c[0], c[1], c[2], &e)
		assert.Equal(t, "not_found", e.Code, c)
	}

	f.want(200, f.ana, "DELETE", path+"/sharing/user/"+ben, "", &s)
	assert.Empty(t, s.Shares)
	f.want(404, f.ben, "GET", path, "", &e)
	assert.Len(t, f.data.ran, 1, "sharing and looking run nothing")
}

func TestOnlySomeoneWithThePermissionShowsDataToWhoCannotQuery(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	path, ben := "/"+p.ID, f.id("ben")
	body := `{"kind":"user","id":"` + ben + `"}`
	f.data.refused = map[string]bool{ben: true}
	var e ErrorResponse
	f.want(403, f.ana, "POST", path+"/sharing", body, &e)
	assert.Equal(t, "cannot_show_data", e.Code)

	f.asAdmin("ana")
	f.want(200, f.ana, "POST", path+"/sharing", body, nil)
	w := f.call(f.ben, "GET", path, "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Leeds")
	assert.NotContains(t, w.Body.String(), "SELECT", "no statement leaves with it")
}

func TestSharingTakesThePersonsOwnSignIn(t *testing.T) {
	f := newFixture(t, true)
	p := f.made()
	body := `{"kind":"user","id":"` + f.id("ben") + `"}`
	for _, as := range []string{f.key, f.app} {
		var e ErrorResponse
		f.want(403, as, "POST", "/"+p.ID+"/sharing", body, &e)
		assert.Equal(t, "own_sign_in_required", e.Code)
	}
	f.want(401, "", "POST", "/"+p.ID+"/sharing", body, nil)
	for _, bad := range []string{`{"kind":"user","id":"nobody"}`, `{"kind":"team","id":"nobody"}`, `{"kind":"user","id":"` + f.anaID + `"}`} {
		var e ErrorResponse
		f.want(404, f.ana, "POST", "/"+p.ID+"/sharing", bad, &e)
		assert.Equal(t, "no_such_person", e.Code, bad)
	}
	f.want(400, f.ana, "POST", "/"+p.ID+"/sharing", `{"kind":"everyone","id":""}`, nil)
}
