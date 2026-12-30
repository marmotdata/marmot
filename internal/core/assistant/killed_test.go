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

// killedWriting is an API that takes its server down on the way into a write, or once it has made it.
type killedWriting struct {
	theme string
	made  bool
}

func (a *killedWriting) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users/me":
		_, _ = w.Write([]byte(`{"id":"u1","preferences":{"theme":"` + a.theme + `"}}`))
	case r.Method == http.MethodPut:
		if a.made {
			a.theme = "light"
		}
		panic("killed")
	default:
		http.NotFound(w, r)
	}
}

func TestAnUndoCutOffWithItsProcessIsSettled(t *testing.T) {
	signIn := func(context.Context, string) (string, error) { return "read-token", nil }
	for name, c := range map[string]struct {
		made                   bool
		readBack               func(context.Context, string) (string, error)
		undone, unknown, again bool
		hears                  string
	}{
		"killed before it was made": {made: false, readBack: signIn, again: true},
		"killed after it was made":  {made: true, readBack: signIn, undone: true, hears: "no longer hold"},
		"nobody can look":           {made: true, unknown: true, hears: "may or may not hold"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, calls(call("c1", toolCallAPI, map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]any{"theme": "dark"}}, "reason": "Dark mode."})), answer("Done."), answer("Noted."))
			h.svc.WithReadBack(c.readBack)
			h.api.get = map[string]string{"/api/v1/users/me": `{"id":"u1","preferences":{"theme":"light"}}`}
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, "", "dark mode please", nil, e); err != nil {
				t.Fatal(err)
			}
			convID, id := conversationID(t, e), pendingAction(t, e).ID
			if err := h.svc.Decide(t.Context(), h.alice, id, true, &events{}); err != nil {
				t.Fatal(err)
			}
			h.svc.SetAPI(&killedWriting{theme: "dark", made: c.made})
			h.clock = h.clock.Add(time.Minute)
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the undo was not cut off")
					}
				}()
				_, _ = h.svc.Undo(t.Context(), h.alice, id)
			}()
			look := func() *Action {
				t.Helper()
				if err := h.svc.CloseKilled(t.Context()); err != nil {
					t.Fatal(err)
				}
				a, err := h.svc.store.action(t.Context(), h.alice.UserID, id)
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			h.clock = h.clock.Add(killedAfter - time.Second)
			if a := look(); a.Status != ActionDone || a.UndoneAt != nil || a.UndoUnknown || a.Undo != nil {
				t.Fatalf("while it might still run: %+v", a)
			}
			if _, err := h.svc.Undo(t.Context(), h.alice, id); !errors.Is(err, ErrUndoClosed) {
				t.Fatalf("undone a second time while it might still run: %v", err)
			}
			h.clock = h.clock.Add(2 * time.Second)
			for range 2 {
				if a := look(); a.Status != ActionDone || (a.UndoneAt != nil) != c.undone || a.UndoUnknown != c.unknown || (c.again && a.Undo == nil) {
					t.Fatalf("settled as undone %v, unknown %v, can be undone %v", a.UndoneAt, a.UndoUnknown, a.Undo != nil)
				}
			}
			heard := len(h.model.Turns)
			if err := h.svc.Send(t.Context(), h.alice, convID, "is it dark now?", nil, &events{}); err != nil {
				t.Fatal(err)
			}
			told := h.model.Turns[heard].Text
			if c.hears == "" && strings.Contains(told, "undid") || c.hears != "" && !strings.Contains(told, c.hears) {
				t.Fatalf("the model heard %q", told)
			}
			if c.again {
				h.svc.SetAPI(readsAPI{"/api/v1/users/me": `{"id":"u1","preferences":{"theme":"dark"}}`})
				if _, err := h.svc.Undo(t.Context(), h.alice, id); errors.Is(err, ErrUndoClosed) {
					t.Fatal("it cannot be undone again")
				}
			}
		})
	}
}
