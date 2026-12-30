package runs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

// What comes after the last # of a run's writer key names the schedule it is of, and the zone stands last in it.
func TestStartRun_AZoneCannotMakeARunPassForASchedule(t *testing.T) {
	const schedule = "schedule:7d9f7a0e-5c1e-4b57-9a35-0b6f3f0c1a11"
	e := newBatchEnv(t)
	as := func(how http.HandlerFunc, body map[string]any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(raw)))
		rec := httptest.NewRecorder()
		how(rec, r.WithContext(context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: "bob", Username: "bob"}))))
		return rec
	}
	start := func(source, zone string) *httptest.ResponseRecorder {
		return as(e.handler.startRun, map[string]any{"pipeline_name": "other", "source_name": source, "config": map[string]any{"zone": zone}})
	}
	for _, zone := range []string{"x#" + schedule, "#" + schedule, "#", "a#b"} {
		rec := start("postgresql", zone)
		assert.Equal(t, http.StatusBadRequest, rec.Code, zone)
		assert.Contains(t, rec.Body.String(), "zone", zone)
	}
	for _, fine := range [][2]string{{"postgresql", ""}, {"postgresql", "prod-eu"}, {"postgresql", "a/b"}, {"my#source", "prod-eu"}} {
		assert.Equal(t, http.StatusOK, start(fine[0], fine[1]).Code, "%v", fine)
	}
}
