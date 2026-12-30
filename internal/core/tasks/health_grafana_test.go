package tasks

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/health"
)

func TestHealthOfAThingWhoseRuleHasNoDataIsNotKnown(t *testing.T) {
	h := newHealthHarness(t, nil)
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.workload(t, "web", "Deployment", "", "payments", "web", nil)
	noData, failed := labelled("DatasourceNoData", startedAt, "namespace", "payments", "deployment", "api"), labelled("DatasourceError", startedAt, "namespace", "payments", "deployment", "web")
	h.grafana.set(false, noData, failed)
	h.poll(t)
	for _, id := range []string{"api", "web"} {
		if r := h.report(t, viewsAssets, health.Ask{AssetID: id}); r.State != health.StateNotKnown || len(r.Statements) != 1 || r.Statements[0].State != health.StateNotKnown {
			t.Errorf("%s: its rule could not be worked out, so nobody knows: %+v", id, r)
		}
	}
	h.grafana.set(false, noData, labelled("Down", startedAt, "namespace", "payments", "deployment", "api"))
	h.poll(t)
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateWrong || r.Statements[0].State != health.StateWrong {
		t.Errorf("another rule says that it is wrong: %+v", r)
	}
}
