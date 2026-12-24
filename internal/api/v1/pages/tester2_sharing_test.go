package pages

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/pkg/config"
)

// Tests by someone who did not write the sharing.

const (
	tester2Late  = "SELECT count(*) AS late FROM parcels WHERE customer = 'Harbour Clinic'"
	tester2Total = "SELECT count(*) AS total FROM parcels"
)

// closedTo refuses its data to some people.
type closedTo struct {
	*testerSource
	refused map[string]bool
}

func (c closedTo) Admits(_ context.Context, p auth.Principal) bool { return !c.refused[p.ID()] }

func (c closedTo) MayRead(ctx context.Context, p auth.Principal, _ string, _ []string) (bool, error) {
	return c.Admits(ctx, p), nil
}

func tester2Page(t *testing.T) (*fixture, closedTo, Page) {
	t.Helper()
	f := newFixture(t, true)
	data := closedTo{&testerSource{
		columns: map[string][]string{tester2Late: {"late"}, tester2Total: {"total"}},
		rows:    map[string][][]any{tester2Late: {{int64(5)}}, tester2Total: {{int64(90)}}}, errs: map[string]error{},
	}, map[string]bool{}}
	cfg := &config.Config{}
	cfg.Auth.Anonymous.Enabled, cfg.Auth.Anonymous.Role = true, "admin"
	f.serve(data, cfg)
	f.answered(data.testerSource, "How many?", "Here.", assistant.QueryCard{Statement: tester2Late, Basis: "Covers only rows where customer is Harbour Clinic."}, assistant.QueryCard{Statement: tester2Total, Basis: "Covers every row of parcels."})
	return f, data, f.made()
}

// Each figure says what it was itself, also when a part above it was taken off or moved.
func TestTesterEachFigureSaysWhatItWasItself(t *testing.T) {
	for name, parts := range map[string]string{"as made": `[{"part":0},{"part":1},{"part":2}]`, "moved": `[{"part":2},{"part":1}]`, "the first taken off": `[{"part":2}]`} {
		t.Run(name, func(t *testing.T) {
			f, data, p := tester2Page(t)
			f.want(200, f.ana, "PUT", "/"+p.ID, fmt.Sprintf(`{"version":%d,"title":"Late","parts":%s}`, p.Version, parts), &p)
			data.rows[tester2Late], data.rows[tester2Total] = [][]any{{int64(6)}}, [][]any{{int64(91)}}
			f.want(200, f.ana, "POST", "/"+p.ID+"/refresh", fmt.Sprintf(`{"version":%d}`, p.Version), &p)
			for _, part := range p.Parts {
				if part.Result == nil {
					continue
				}
				want := map[string]string{"6": "5", "91": "90"}[part.Result.Rows[0][0]]
				require.NotNil(t, part.Was)
				assert.Equal(t, want, part.Was.Value)
			}
		})
	}
}

// The anonymous user of an open instance, even one with every permission, learns nothing of a shared page.
func TestTesterTheAnonymousUserLearnsNothingOfASharedPage(t *testing.T) {
	f, _, p := tester2Page(t)
	f.want(200, f.ana, "POST", "/"+p.ID+"/sharing", `{"kind":"user","id":"`+f.id("ben")+`"}`, nil)
	for _, c := range [][3]string{{"GET", "", ""}, {"GET", "/sharing", ""}, {"POST", "/sharing", `{"kind":"user","id":"` + f.id("ben") + `"}`}, {"DELETE", "/sharing/user/" + f.id("ben"), ""}, {"DELETE", "", ""}} {
		there := f.call("", c[0], "/"+p.ID+c[1], c[2])
		gone := f.call("", c[0], "/11111111-2222-4333-8444-555555555555"+c[1], c[2])
		assert.Equal(t, http.StatusForbidden, there.Code, "%v %s", c, there.Body)
		assert.Equal(t, gone.Body.String(), there.Body.String())
	}
	f.want(200, f.ben, "GET", "/"+p.ID, "", nil)
}

// An owner whose data was taken away takes a colleague off, and is told that it worked.
func TestTesterAnOwnerWithoutTheDataCanStillStopSharing(t *testing.T) {
	f, data, p := tester2Page(t)
	ben := f.id("ben")
	f.want(200, f.ana, "POST", "/"+p.ID+"/sharing", `{"kind":"user","id":"`+ben+`"}`, nil)
	data.refused[f.anaID] = true
	r := httptest.NewRequest("DELETE", "/api/v1/pages/"+p.ID+"/sharing/user/"+ben, strings.NewReader(""))
	r.Header.Set("Authorization", "Bearer "+f.ana)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	f.want(404, f.ben, "GET", "/"+p.ID, "", nil)
	assert.Less(t, w.Code, 300, "it was done, so the answer must not be a refusal: %s", w.Body)
}
