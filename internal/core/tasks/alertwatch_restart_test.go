package tasks

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/health"
)

// restarted is a source that told of two alerts and then lists none, as Grafana does until its rules have run again, with a task that hears both ways.
func restarted(t *testing.T, change func(g *fakeGrafana)) (*healthHarness, string) {
	t.Helper()
	h := newHealthHarness(t, nil)
	h.workload(t, "api", "Deployment", "", "payments", "api", nil)
	task, err := h.svc.Create(t.Context(), h.alice, alertSourceTask("explain alerts", ProviderGrafana, nil, EventAlertFiring, EventAlertResolved))
	if err != nil {
		t.Fatal(err)
	}
	change(h.grafana)
	h.poll(t)
	h.grafana.set(false, firingAlert("on", "StillOn"), firingAlert("off", "PutRight"))
	h.poll(t)
	if h.grafana.ruleReads != 0 {
		t.Errorf("the rules are only asked when something would end: %d", h.grafana.ruleReads)
	}
	h.grafana.set(false)
	return h, task.ID
}

func (h *healthHarness) states(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, st := range h.report(t, operator, health.Ask{Ended: true}).Statements {
		out[st.Name] = st.State
	}
	return out
}

func TestAnAlertWhoseRuleStillFiresHasNotEnded(t *testing.T) {
	h, task := restarted(t, func(*fakeGrafana) {})
	// The rules also know one that is new, which is for the next read to tell
	h.grafana.setRules(firingAlert("on", "StillOn"), firingAlert("other", "Other"))
	for range 5 {
		h.poll(t)
	}
	if got := h.states(t); len(got) != 2 || got["StillOn"] != health.StateWrong || got["PutRight"] != health.StateEnded {
		t.Errorf("only the one whose rule stopped is over: %v", got)
	}
	if got := h.firedEvents(t, task); got[EventAlertFiring] != 2 || got[EventAlertResolved] != 1 {
		t.Errorf("a task hears of that end alone: %v", got)
	}
	if h.grafana.ruleReads != 5 {
		t.Errorf("one more request for each read that lacks something: %d", h.grafana.ruleReads)
	}

	h.grafana.set(false, firingAlert("on", "StillOn"))
	h.poll(t)
	if got := h.firedEvents(t, task); got[EventAlertFiring] != 2 || h.grafana.ruleReads != 5 {
		t.Errorf("when it is listed again nothing starts and nothing is asked: %v, %d", got, h.grafana.ruleReads)
	}
	h.grafana.set(false)
	h.grafana.setRules()
	h.poll(t)
	if got := h.states(t); got["StillOn"] != health.StateEnded {
		t.Errorf("once its rule stops it is over: %v", got)
	}
}

func TestAnEndThatCannotBeAskedForIsNotKnown(t *testing.T) {
	for name, change := range map[string]func(g *fakeGrafana){
		"the rules can't be read":  func(g *fakeGrafana) { g.failRules = true },
		"the rules come cut short": func(g *fakeGrafana) { g.cutRules = true },
		"an older plugin":          func(g *fakeGrafana) { g.older() },
	} {
		t.Run(name, func(t *testing.T) {
			h, task := restarted(t, change)
			for range 5 {
				h.poll(t)
			}
			if got := h.states(t); got["StillOn"] != health.StateNotKnown || got["PutRight"] != health.StateNotKnown {
				t.Errorf("neither is over and neither is known: %v", got)
			}
			if got := h.firedEvents(t, task); got[EventAlertResolved] != 0 {
				t.Errorf("no task hears of an end: %v", got)
			}
			h.clock = h.clock.Add(alertWindow)
			h.grafana.set(false, firingAlert("on", "StillOn"))
			h.poll(t)
			if got := h.states(t); got["StillOn"] != health.StateWrong {
				t.Errorf("listed again it is known again: %v", got)
			}
			if got := h.firedEvents(t, task); got[EventAlertFiring] != 3 {
				t.Errorf("and a task misses no alert for it: %v", got)
			}
		})
	}
}

func TestAnAnswerWithoutAListIsAFailedRead(t *testing.T) {
	h, task := restarted(t, func(*fakeGrafana) {})
	for _, output := range []string{"null", `{"alerts": null}`} {
		h.grafana.output = output
		h.clock = h.clock.Add(alertWatchMaxBackoff)
		h.poll(t)
		if got := h.states(t); got["StillOn"] != health.StateNotKnown {
			t.Errorf("%s says nothing of what fires: %v", output, got)
		}
	}
	if got := h.firedEvents(t, task); got[EventAlertResolved] != 0 {
		t.Errorf("nor does a task hear of an end: %v", got)
	}
}

// Read with other settings, a source is still asked by its rules, and what those don't know is forgotten rather than over.
func TestAnAlertAcrossAChangeOfSettings(t *testing.T) {
	h, _ := restarted(t, func(*fakeGrafana) {})
	h.exec(t, `UPDATE ingestion_schedules SET config = '{"host": "elsewhere"}' WHERE plugin_id = 'grafana'`)
	h.grafana.setRules(firingAlert("on", "StillOn"))
	h.poll(t)
	if got := h.states(t); len(got) != 1 || got["StillOn"] != health.StateWrong {
		t.Errorf("the one whose rule still fires holds, and nobody says that the other is over: %v", got)
	}
	h.grafana.setRules()
	h.poll(t)
	if got := h.states(t); got["StillOn"] != health.StateEnded {
		t.Errorf("with the same settings it is over once its rule stops: %v", got)
	}
}
