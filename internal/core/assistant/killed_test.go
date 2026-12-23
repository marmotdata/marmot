package assistant

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// approvedAndKilled leaves a change as a process that was killed while making it does: approved, never answered, and its conversation still held.
func approvedAndKilled(t *testing.T, h *harness) (convID, actionID string) {
	t.Helper()
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "dark mode please", nil, e); err != nil {
		t.Fatal(err)
	}
	convID, actionID = conversationID(t, e), pendingAction(t, e).ID
	if ok, err := h.svc.store.decide(t.Context(), actionID, ActionRunning, h.clock); err != nil || !ok {
		t.Fatalf("approving: %v %v", ok, err)
	}
	return convID, actionID
}

func TestAKilledChangeIsClosed(t *testing.T) {
	signIn := func(context.Context, string) (string, error) { return "read-token", nil }
	for name, c := range map[string]struct {
		theme    string
		readBack func(context.Context, string) (string, error)
		status   string
		hears    string
	}{
		"what it left is there":         {"dark", signIn, ActionDone, "it was made"},
		"what it left is not there":     {"light", signIn, ActionFailed, "may or may not have been made"},
		"nobody can look":               {"dark", nil, ActionFailed, "may or may not have been made"},
		"the person cannot sign in now": {"dark", func(context.Context, string) (string, error) { return "", errors.New("inactive") }, ActionFailed, "may or may not have been made"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, calls(call("c1", toolCallAPI, map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]any{"theme": "dark"}}, "reason": "Dark mode."})), answer("Noted."))
			h.svc.WithReadBack(c.readBack)
			convID, id := approvedAndKilled(t, h)
			h.svc.SetAPI(readsAPI{"/api/v1/users/me": `{"id":"u1","preferences":{"theme":"` + c.theme + `"}}`})
			look := func() *Action {
				a, err := h.svc.store.action(t.Context(), h.alice.UserID, id)
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			h.clock = h.clock.Add(killedAfter - time.Second)
			if err := h.svc.CloseKilled(t.Context()); err != nil {
				t.Fatal(err)
			}
			if a := look(); a.Status != ActionRunning {
				t.Fatalf("closed as %s while it might still run", a.Status)
			}
			h.clock = h.clock.Add(2 * time.Second)
			if err := h.svc.CloseKilled(t.Context()); err != nil {
				t.Fatal(err)
			}
			if a := look(); a.Status != c.status || a.OutcomeUnknown != (c.status == ActionFailed) {
				t.Fatalf("closed as %s, unknown = %v", a.Status, a.OutcomeUnknown)
			}
			if err := h.svc.Send(t.Context(), h.alice, convID, "did it work?", nil, &events{}); err != nil {
				t.Fatal(err)
			}
			// The first turn asked for the change and the second is what the model is told next
			if told := h.model.Turns[1].Results; len(told) != 1 || !strings.Contains(told[0].Content, c.hears) {
				t.Fatalf("the model heard %+v", told)
			}
		})
	}
}

// A slow answer says more than the sweep could.
func TestALateAnswerReplacesAnUnknownOutcome(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", toolCallAPI, map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]any{"theme": "dark"}}, "reason": "Dark mode."})))
	_, id := approvedAndKilled(t, h)
	h.clock = h.clock.Add(killedAfter + time.Second)
	if err := h.svc.CloseKilled(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.store.finishAction(t.Context(), id, ActionDone, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	if a, err := h.svc.store.action(t.Context(), h.alice.UserID, id); err != nil || a.Status != ActionDone || a.OutcomeUnknown {
		t.Fatalf("%+v %v", a, err)
	}
}
