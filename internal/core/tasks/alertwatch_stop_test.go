package tasks

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/health"
)

// No tool runs while everything is stopped, not even one that only reads.
func TestNoAlertsAreReadWhileEverythingIsStopped(t *testing.T) {
	h := newHealthHarness(t, nil)
	ctx := t.Context()
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	task, err := h.svc.Create(ctx, h.alice, alertSourceTask("explain alerts", ProviderGrafana, nil, EventAlertFiring, EventAlertResolved))
	if err != nil {
		t.Fatal(err)
	}
	h.grafana.set(false, firingAlert("old", "Down"))
	h.poll(t)
	if _, err := h.actions.Pause(ctx, h.admin.Principal, "something is wrong"); err != nil {
		t.Fatal(err)
	}
	h.grafana.set(false, firingAlert("old", "Down"), firingAlert("meanwhile", "AlsoDown"))
	for range 5 {
		h.poll(t)
	}
	if n := len(h.grafana.reads); n != 1 {
		t.Errorf("nothing is read while everything is stopped: %d reads", n)
	}
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateNotKnown {
		t.Errorf("so what was wrong is not known now: %+v", r)
	}
	h.switchAlerts(t, false)
	h.poll(t)
	if r := h.report(t, operator, health.Ask{Ended: true}); r.State != health.StateNotRead || r.Total != 0 {
		t.Errorf("a source switched off meanwhile is forgotten: %+v", r)
	}
	h.switchAlerts(t, true)

	h.exec(t, `UPDATE task_action_settings SET actions_paused = FALSE`)
	h.poll(t)
	if got := h.firedEvents(t, task.ID); len(got) != 0 {
		t.Errorf("what fired meanwhile is not run: %v", got)
	}
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateWrong || r.Total != 2 {
		t.Errorf("and is known again: %+v", r)
	}
	h.grafana.set(false, firingAlert("meanwhile", "AlsoDown"), firingAlert("new", "Later"))
	h.poll(t)
	if got := h.firedEvents(t, task.ID); got[EventAlertFiring] != 1 || got[EventAlertResolved] != 1 {
		t.Errorf("from then on a task hears what changes: %v", got)
	}
}
