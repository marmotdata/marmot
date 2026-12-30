package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestStepLabels(t *testing.T) {
	ops, _, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	tr := &transport{api: readsAPI{"/api/v1/assets/a1": `{"id":"a1","name":"orders"}`}, token: "t"}
	cases := []struct {
		op, body   string
		status     int
		label, ref string
		hidden     bool
	}{
		{op: "getAssetsMyAssets", body: `{}`, status: 200, label: "Looked at your assets"},
		{op: "getRuns", body: `{}`, status: 200, label: "Checked pipeline runs"},
		{op: "getIngestionRuns", body: `{}`, status: 200, label: "Checked pipeline runs"},
		{op: "getTask", body: `{"id":"t1","name":"Daily freshness check"}`, status: 200, label: "Found Daily freshness check", ref: "t1"},
		{op: "getUsersMe", body: `{"id":"u1"}`, status: 200, hidden: true},
		{op: "getMRNResolve", body: `{"kind":"asset","id":"a1","mrn":"mrn://asset/x"}`, status: 200, label: "Found orders", ref: "a1"},
		{op: "getMRNResolve", body: `{"kind":"asset","id":"a9"}`, status: 200, label: "Found it", ref: "a9"},
		{op: "getMRNResolve", body: `{"error":"Nothing has this MRN"}`, status: 404, label: "Looked for it"},
		{op: "getDocsPage", body: `{"id":"d1","title":"Runbook"}`, status: 200, label: "Found Runbook", ref: "d1"},
	}
	for _, tc := range cases {
		label, ref, hidden := apiStep(t.Context(), tr, ops[tc.op], &apiResult{Status: tc.status, Body: []byte(tc.body)})
		if label != tc.label || ref != tc.ref || hidden != tc.hidden {
			t.Errorf("%s = %q %q %v, want %q %q %v", tc.op, label, ref, hidden, tc.label, tc.ref, tc.hidden)
		}
	}
	if label, _, _ := apiStep(t.Context(), tr, &Operation{Name: "x"}, &apiResult{Status: 200}); label != defaultStep {
		t.Errorf("default = %q", label)
	}
}

func TestEveryReadSaysWhatItDid(t *testing.T) {
	_, list, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range list {
		if op.Effect != EffectRead || op.HideStep {
			continue
		}
		// A read with no words of its own shows the default; each listed one should say what it looked at
		if op.Step == "" {
			t.Errorf("%s has no step label", op.Name)
		}
		if strings.Contains(op.Step, "—") || op.Step != strings.TrimSpace(op.Step) {
			t.Errorf("%s: %q", op.Name, op.Step)
		}
	}
}

func TestStepsHideHousekeepingAndNameWhatTheyFound(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(
			call("c1", toolCallAPI, map[string]any{"operation": "getUsersMe"}),
			call("c2", toolCallAPI, map[string]any{"operation": "getAssetsMyAssets"}),
			call("c3", toolFind, map[string]any{"query": "tag an asset"}),
			call("c4", toolCallAPI, map[string]any{"operation": "getAssetsID", "path_params": map[string]string{"id": "a1"}}),
		),
		answer("You own orders."),
	)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "What do I own?", nil, e); err != nil {
		t.Fatal(err)
	}
	var steps []map[string]string
	for i, name := range e.list {
		if m, ok := e.data[i].(*Message); ok && name == "message" && m.Role == "step" {
			var b map[string]string
			if err := json.Unmarshal(m.Body, &b); err != nil {
				t.Fatal(err)
			}
			steps = append(steps, b)
		}
	}
	if len(steps) != 2 || steps[0]["label"] != "Looked at your assets" || steps[1]["label"] != "Found orders" || steps[1]["ref"] != "a1" {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestUndoPutsAChangeBackOnce(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "putUsersPreferences",
			"body": map[string]any{"preferences": map[string]any{"theme": "dark"}}})),
		answer("Dark mode is on."),
		answer("Any time."),
		answer("Any time."),
	)
	h.api.get = map[string]string{"/api/v1/users/me": `{"id":"u1","preferences":{"theme":"light"}}`}
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "Dark mode please", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	if a.Display == nil || a.Display.Title != "Switch to dark mode" || a.Undo == nil {
		t.Fatalf("action = %+v", a)
	}
	// Nothing to undo before it has run
	if _, err := h.svc.Undo(t.Context(), h.alice, a.ID); !errors.Is(err, ErrUndoClosed) {
		t.Fatalf("undo before approval = %v", err)
	}
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	h.api.get = map[string]string{"/api/v1/users/me": `{"id":"u1","preferences":{"theme":"dark"}}`}
	if _, err := h.svc.Undo(t.Context(), h.bob, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob's undo = %v", err)
	}
	undone, err := h.svc.Undo(t.Context(), h.alice, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if undone.UndoneAt == nil {
		t.Errorf("undone = %+v", undone)
	}
	w := h.api.writes()
	if len(w) != 2 || w[1].method != http.MethodPut || w[1].path != "/api/v1/users/preferences" || w[1].body != `{"preferences":{"theme":"light"}}` || w[1].auth != "Bearer alice-token" {
		t.Fatalf("writes = %+v", w)
	}
	if _, err := h.svc.Undo(t.Context(), h.alice, a.ID); !errors.Is(err, ErrUndoClosed) {
		t.Fatalf("second undo = %v", err)
	}
	d, err := h.svc.Conversation(t.Context(), h.alice.UserID, a.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Actions[0]; got.UndoneAt == nil || got.Display == nil || got.Display.Changes[0].Before != "Light" {
		t.Errorf("stored = %+v", got)
	}
	// The model hears of it with the next message, once
	for i, want := range []bool{true, false} {
		h.clock = h.clock.Add(time.Second)
		if err := h.svc.Send(t.Context(), h.alice, a.ConversationID, "thanks", nil, &events{}); err != nil {
			t.Fatal(err)
		}
		if said := h.model.Turns[2+i].Text; strings.Contains(said, "the person undid these changes") != want || strings.Contains(said, "Switched to dark mode") != want {
			t.Errorf("message %d told the model:\n%s", i+1, said)
		}
	}
}

// A tool that ran is named with its pipeline. One that failed may name what does not exist, so the model's words stay off the step.
func TestAPipelinesToolIsNamedOnItsStep(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		failed      bool
		want        string
	}{
		{"run_action", `{"pipeline":"grafana-home","tool":"list_datasources","params":{}}`, false, "Used list datasources on grafana-home"},
		{"run_action", `{"pipeline":"grafana-home","tool":"list_datasources"}`, true, "Used run action"},
		{"run_action", `{"action_id":"a1"}`, false, "Used run action"},
		{"run_action", `[]`, false, "Used run action"},
		{"find_actions", `{"pipeline":"grafana-home","tool":"x"}`, false, "Used find actions"},
	} {
		if got := extraStep(llm.ToolCall{Name: tc.name, Input: []byte(tc.input)}, tc.failed); got != tc.want {
			t.Errorf("%s %s = %q, want %q", tc.name, tc.input, got, tc.want)
		}
	}
}
