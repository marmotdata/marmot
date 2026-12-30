package tasks

import (
	"fmt"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/health"
)

// Whoever writes labels can have hundreds of alerts that are new at each read, so that every read is cut short and ends nothing.
func TestHealthKeepsOnlySoMuchOfASourceThatIsNeverReadInFull(t *testing.T) {
	h := newHealthHarness(t, nil)
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	kept := func() (n int) {
		if err := h.svc.store.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM health_statements`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for read := range 8 {
		alerts := make([]watchedAlert, 200)
		for i := range alerts {
			alerts[i] = labelled(fmt.Sprintf("a%d-%d", read, i), startedAt, "namespace", "payments", "deployment", "api")
		}
		h.grafana.set(true, alerts...)
		h.grafana.more = 1
		h.poll(t)
	}
	if n := kept(); n > 1200 {
		t.Errorf("a source's statements are bounded whether or not they ended: %d", n)
	}
	r := h.report(t, viewsAssets, health.Ask{AssetID: "api"})
	if r.State != health.StateWrong || r.Statements[0].State != health.StateWrong {
		t.Errorf("what the last read had is all there: %+v", r.State)
	}

	// Nor are a source's words kept for good because it doesn't answer any more
	h.grafana.fail = true
	h.clock = h.clock.Add(9 * 24 * time.Hour)
	h.poll(t)
	if n := kept(); n != 0 {
		t.Errorf("what was last read more than 8 days ago is gone: %d", n)
	}
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateNotKnown {
		t.Errorf("and it is still not known, not right: %+v", r)
	}
}

// Grafana's plugin says its answer was cut also when it shortened a long annotation, with every alert in it.
func TestHealthTakesAReadWithEveryAlertAsWhole(t *testing.T) {
	h := newHealthHarness(t, nil)
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.workload(t, "web", "Deployment", "", "payments", "web", nil)
	wordy := labelled("Wordy", startedAt, "namespace", "other")
	h.grafana.set(true, wordy, labelled("Down", startedAt, "namespace", "payments", "deployment", "api"))
	h.poll(t)
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "web"}); r.State != health.StateNothingReported {
		t.Errorf("one long text doesn't make everything else unknown: %+v", r)
	}
	h.grafana.set(true, wordy)
	h.poll(t)
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "api"}); r.State != health.StateNothingReported {
		t.Errorf("nor keep an alert that is over: %+v", r)
	}
	h.grafana.more = 1
	h.poll(t)
	if r := h.report(t, viewsAssets, health.Ask{AssetID: "web"}); r.State != health.StateNotKnown {
		t.Errorf("a read that lacks an alert isn't whole: %+v", r)
	}
}

// The database takes no text with a zero byte, which a runner may send all the same.
func TestHealthHearsTheOthersBesideAnAlertWithAnOddLabel(t *testing.T) {
	h := newHealthHarness(t, nil)
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	h.grafana.set(false, labelled("Odd", startedAt, "namespace", "a\x00b", "deployment", "api"), labelled("Down", startedAt, "namespace", "payments", "deployment", "api"))
	h.poll(t)
	if r := h.report(t, operator, health.Ask{}); r.State != health.StateWrong || r.Total != 2 || r.Sources[0].State != health.StateRead {
		t.Errorf("one odd label costs no other alert: %+v", r)
	}
}
