package tasks

import (
	"context"
	"fmt"
	"testing"
	"time"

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

func TestHealthIsPutOnWhatTheRuleWatches(t *testing.T) {
	h := newHealthHarness(t, nil)
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.workload(t, "web", "Deployment", "", "payments", "web", nil)
	h.workload(t, "db", "StatefulSet", "", "shop", "db", nil)
	h.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES
		('payments', 'payments', 'mrn://asset/namespace/kubernetes/payments', 'Namespace', '{Kubernetes}', '{"namespace": "payments"}', 'test'),
		('shop', 'shop', 'mrn://asset/namespace/kubernetes/shop', 'Namespace', '{Kubernetes}', '{"namespace": "shop"}', 'test'),
		('board', 'Payments', 'mrn://asset/dashboard/grafana/payments', 'Dashboard', '{Grafana}', '{"uid": "abc"}', 'test')`)
	h.exec(t, `INSERT INTO asset_schedules (asset_id, schedule_id) SELECT 'board', id FROM ingestion_schedules WHERE name = $1`, grafanaSource)
	watched := map[string][]string{}
	// rule is an alert rule that this source read, or another one's
	rule := func(uid string, own bool, watches ...string) {
		id := "rule-" + uid
		h.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1::text, $1::text, 'mrn://asset/alertrule/grafana/' || $1::text, 'AlertRule', '{Grafana}', jsonb_build_object('uid', $2::text), 'test')`, id, uid)
		if own {
			h.exec(t, `INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = $2`, id, grafanaSource)
		}
		watched[id] = watches
	}
	rule("workload", true, "payments", "api")
	rule("namespace", true, "payments")
	rule("two-namespaces", true, "payments", "shop")
	rule("two-workloads", true, "payments", "api", "web")
	rule("workload-and-another-namespace", true, "payments", "api", "shop")
	rule("nothing", true)
	rule("foreign", false, "payments", "api")
	h.store = health.NewStore(h.svc.store.db, health.Access{Sight: closedAssets(nil), Roles: visitorRole{}, Watched: func(_ context.Context, ids []string) (map[string][]string, error) {
		out := map[string][]string{}
		for _, id := range ids {
			out[id] = watched[id]
		}
		return out, nil
	}}, true).WithClock(func() time.Time { return h.clock })
	h.svc.health = h.store

	want := map[string]string{}
	var alerts []watchedAlert
	says := func(name, uid, on string, labels ...string) {
		a := labelled(name, startedAt, append(labels, "__alert_rule_uid__", uid)...)
		if name == "watched before its dashboard" || name == "the dashboard of a rule that watches nothing" {
			a.Annotations = map[string]string{"__dashboardUid__": "abc"}
		}
		alerts, want[name] = append(alerts, a), on
	}
	says("the workload", "workload", "api")
	says("the namespace", "namespace", "payments")
	says("watched before its dashboard", "namespace", "payments")
	says("the dashboard of a rule that watches nothing", "nothing", "board")
	says("its labels before its rule", "namespace", "web", "namespace", "payments", "deployment", "web")
	says("the one of two that its labels name", "two-namespaces", "shop", "namespace", "shop")
	says("the one workload of two", "two-workloads", "web", "deployment", "web")
	says("either of two namespaces", "two-namespaces", "")
	says("either of two workloads", "two-workloads", "")
	says("a workload or another namespace", "workload-and-another-namespace", "")
	says("labels of another namespace", "workload", "", "namespace", "monitoring")
	says("nothing", "nothing", "")
	says("the rule of another source", "foreign", "")
	says("a rule nobody read", "gone", "")
	h.grafana.set(false, alerts...)
	h.poll(t)
	r := h.report(t, operator, health.Ask{})
	if r.Total != len(want) {
		t.Errorf("each alert is told once: %d of %d", r.Total, len(want))
	}
	for _, st := range r.Statements {
		if on, known := want[st.Name]; !known || on != st.AssetID {
			t.Errorf("%s is about %q, not %q", st.Name, on, st.AssetID)
		}
	}

	// The rule names something else, or its link is gone: the next read says so
	watched["rule-workload"], watched["rule-namespace"] = nil, []string{"shop"}
	h.poll(t)
	if r := h.report(t, operator, health.Ask{AssetID: "api"}); r.State != health.StateNothingReported {
		t.Errorf("no rule watches it any more: %+v", r)
	}
	if r := h.report(t, operator, health.Ask{AssetID: "shop"}); r.State != health.StateWrong || len(r.Statements) != 3 {
		t.Errorf("two more alerts are about it now: %+v", r)
	}
}
