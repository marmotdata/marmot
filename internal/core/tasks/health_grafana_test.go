package tasks

import (
	"fmt"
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

func TestHealthIsNotKnownWhileASourceSwitchedOnIsNotRead(t *testing.T) {
	h := newHealthHarness(t, nil)
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.grafana.set(false)
	// Nobody switched these on, and by name they come first
	for i := range maxWatchedSources {
		h.exec(t, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ($1, 'grafana', '')`, fmt.Sprintf("a-%02d", i))
	}
	h.poll(t)
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateNothingReported {
		t.Errorf("the one that is switched on is read before those that aren't: %+v", r)
	}
	// More are on than there are places
	h.exec(t, `INSERT INTO pipeline_tools (schedule_id, tools) SELECT id, '{list_alerts}' FROM ingestion_schedules WHERE name LIKE 'a-%'`)
	h.exec(t, `UPDATE ingestion_schedules SET name = 'z-last' WHERE name = 'a-01'`)
	h.poll(t)
	r := h.report(t, operator, health.Ask{AssetID: "api"})
	if r.State != health.StateNotKnown || r.ReadAt != nil {
		t.Errorf("nobody knows what the last would say: %+v", r)
	}
	if last := r.Sources[len(r.Sources)-1]; last.Source != "z-last" || last.State != health.StateNotKnown {
		t.Errorf("the one without a place is told as not known: %+v", last)
	}
}
