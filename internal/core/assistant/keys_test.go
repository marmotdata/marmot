package assistant

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestAQueryLooksUpNoIDThatNobodyGave(t *testing.T) {
	for _, c := range []struct{ read, statement, want string }{
		{"look up the parcel number it sends", "SELECT * FROM parcels WHERE parcel_id = 12345", "parcel_id"},
		{"look up the parcel", `SELECT * FROM parcels WHERE "parcel_ref" = 'P-20931'`, "parcel_ref"},
		{"parcels 501 and 502", "SELECT * FROM parcels WHERE id IN (501, 502, 503)", "id"},
		{"who sent parcel 12345?", "SELECT * FROM parcels WHERE parcel_id = 12345", ""},
		{"who sent parcel 12,345?", "SELECT * FROM parcels WHERE parcel_id = 12345", ""},
		{"who sent p-20931?", "SELECT * FROM parcels WHERE parcel_ref = 'P-20931'", ""},
		{"parcel 123456", "SELECT * FROM parcels WHERE parcel_id = 12345", "parcel_id"},
		{"how many pages were not found?", "SELECT count(*) FROM hits WHERE status_code = 404", ""},
		{"how many in 2026?", "SELECT count(*) FROM parcels WHERE year = 2026 AND weight = 1000", ""},
		{"the first depot", "SELECT * FROM depots WHERE depot_id = 1", ""},
		{"parcels with their depots", "SELECT * FROM parcels p JOIN depots d ON p.depot_id = d.id", ""},
	} {
		e := &evidence{}
		e.said(c.read)
		if got := e.madeUpKey(call("c", "query_data", map[string]any{"source": "s", "statement": c.statement})); got != c.want {
			t.Errorf("%q with %q: %q, want %q", c.statement, c.read, got, c.want)
		}
	}
}

func TestAMadeUpIDIsNotLookedUp(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", "query_data", map[string]any{"source": "warehouse", "statement": "SELECT * FROM parcels WHERE parcel_id = 12345"})),
		func(turn llm.Turn) *llm.Reply {
			if r := turn.Results[0]; !r.IsError || !strings.Contains(r.Content, "that nobody gave") || strings.Contains(r.Content, "12345") {
				t.Errorf("result = %+v", r)
			}
			return answer("There is no parcel to look up yet.")
		})
	if err := h.svc.Send(t.Context(), h.alice, "", "look up the parcel our depot sends", nil, &events{}); err != nil {
		t.Fatal(err)
	}
}
