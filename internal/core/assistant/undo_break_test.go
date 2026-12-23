package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// themeAPI keeps one person's theme. before runs on the way into a write and after once it was made, and either may take the process down by panicking or answer an error by returning a status.
type themeAPI struct {
	mu            sync.Mutex
	theme         string
	writes        int
	before, after func() int
}

func (a *themeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users/me":
		a.mu.Lock()
		defer a.mu.Unlock()
		_, _ = w.Write([]byte(`{"id":"u1","preferences":{"theme":"` + a.theme + `"}}`))
	case r.Method == http.MethodPut:
		var body struct {
			Preferences struct {
				Theme string `json:"theme"`
			} `json:"preferences"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if a.before != nil {
			if status := a.before(); status != 0 {
				w.WriteHeader(status)
				return
			}
		}
		a.mu.Lock()
		a.theme = body.Preferences.Theme
		a.writes++
		a.mu.Unlock()
		if a.after != nil {
			if status := a.after(); status != 0 {
				w.WriteHeader(status)
				return
			}
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	default:
		http.NotFound(w, r)
	}
}

func (a *themeAPI) is(theme string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.theme = theme
}

func (a *themeAPI) made() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writes
}

// darkened is a change from the light theme to the dark one that ran, which can be undone.
func darkened(t *testing.T) (h *harness, api *themeAPI, convID, id string) {
	t.Helper()
	h = newHarness(t, PlanLimits{}, calls(call("c1", toolCallAPI, map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]any{"theme": "dark"}}, "reason": "Dark mode."})), answer("Done."), answer("Noted."), answer("Noted."))
	h.svc.WithReadBack(func(context.Context, string) (string, error) { return "read-token", nil })
	api = &themeAPI{theme: "light"}
	h.svc.SetAPI(api)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "dark mode please", nil, e); err != nil {
		t.Fatal(err)
	}
	convID, id = conversationID(t, e), pendingAction(t, e).ID
	if err := h.svc.Decide(t.Context(), h.alice, id, true, &events{}); err != nil {
		t.Fatal(err)
	}
	if a := asStored(t, h, id); a.Status != ActionDone || a.Undo == nil || api.theme != "dark" {
		t.Fatalf("the change is %+v and the theme %s", a, api.theme)
	}
	api.writes = 0
	h.clock = h.clock.Add(time.Minute)
	return h, api, convID, id
}

func asStored(t *testing.T, h *harness, id string) *Action {
	t.Helper()
	a, err := h.svc.store.action(t.Context(), h.alice.UserID, id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// killedUndoing undoes a change on a process that goes away meanwhile.
func killedUndoing(t *testing.T, h *harness, id string) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("the undo was not cut off")
		}
	}()
	_, _ = h.svc.Undo(t.Context(), h.alice, id)
}

// sweepLater runs the sweep once an undo that began now counts as cut off.
func sweepLater(t *testing.T, h *harness) {
	t.Helper()
	h.clock = h.clock.Add(killedAfter + time.Second)
	if err := h.svc.CloseKilled(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// heardNext is what the model reads with the person's next message.
func heardNext(t *testing.T, h *harness, convID string) string {
	t.Helper()
	h.clock = h.clock.Add(time.Second)
	n := len(h.model.Turns)
	if err := h.svc.Send(t.Context(), h.alice, convID, "is it dark now?", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	return h.model.Turns[n].Text
}

func TestUndosAtOnceRunOnce(t *testing.T) {
	h, api, _, id := darkened(t)
	const people = 8
	errs := make([]error, people)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range people {
		wg.Go(func() {
			<-start
			_, errs[i] = h.svc.Undo(t.Context(), h.alice, id)
		})
	}
	close(start)
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrUndoClosed) {
			t.Errorf("a losing undo = %v", err)
		}
	}
	if a := asStored(t, h, id); won != 1 || api.made() != 1 || a.UndoneAt == nil || a.UndoUnknown {
		t.Fatalf("%d won, %d written, %+v", won, api.made(), a)
	}
}

func TestTheSweepLeavesAnUndoThatIsBeingMadeAlone(t *testing.T) {
	h, api, _, id := darkened(t)
	api.before = func() int {
		for range 3 {
			if err := h.svc.CloseKilled(context.Background()); err != nil {
				t.Error(err)
			}
		}
		if a := asStored(t, h, id); a.UndoneAt != nil || a.UndoUnknown || a.Undo != nil {
			t.Errorf("while it is being undone: %+v", a)
		}
		return 0
	}
	if a, err := h.svc.Undo(t.Context(), h.alice, id); err != nil || a.UndoneAt == nil {
		t.Fatalf("undo = %+v, %v", a, err)
	}
	at := asStored(t, h, id).UndoneAt
	sweepLater(t, h)
	if a := asStored(t, h, id); a.UndoneAt == nil || !a.UndoneAt.Equal(*at) {
		t.Fatalf("the sweep changed %v to %v", at, a.UndoneAt)
	}
}

func TestSweepsAtOnceAgree(t *testing.T) {
	h, api, _, id := darkened(t)
	api.after = func() int { panic("killed") }
	killedUndoing(t, h, id)
	h.clock = h.clock.Add(killedAfter + time.Second)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := h.svc.CloseKilled(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if a := asStored(t, h, id); a.UndoneAt == nil || a.UndoUnknown {
		t.Fatalf("%+v", a)
	}
}

func TestAnUndoThatFailsCanBeTriedAgain(t *testing.T) {
	h, api, convID, id := darkened(t)
	api.before = func() int { return http.StatusInternalServerError }
	if _, err := h.svc.Undo(t.Context(), h.alice, id); !errors.Is(err, ErrUndoFailed) {
		t.Fatalf("undo = %v", err)
	}
	if a := asStored(t, h, id); a.UndoneAt != nil || a.UndoUnknown || a.Undo == nil {
		t.Fatalf("after a failed undo: %+v", a)
	}
	if told := heardNext(t, h, convID); strings.Contains(told, "undid") {
		t.Fatalf("the model heard %q", told)
	}
	api.before = nil
	if a, err := h.svc.Undo(t.Context(), h.alice, id); err != nil || a.UndoneAt == nil {
		t.Fatalf("again = %+v, %v", a, err)
	}
	if told := heardNext(t, h, convID); !strings.Contains(told, "no longer hold") {
		t.Fatalf("the model heard %q", told)
	}
}

func TestAnUndoOutlivesTheRequestThatAskedForIt(t *testing.T) {
	for name, fails := range map[string]bool{"it is made": false, "it fails": true} {
		t.Run(name, func(t *testing.T) {
			h, api, _, id := darkened(t)
			ctx, cancel := context.WithCancel(t.Context())
			api.before = func() int {
				cancel()
				if fails {
					return http.StatusBadGateway
				}
				return 0
			}
			_, err := h.svc.Undo(ctx, h.alice, id)
			if a := asStored(t, h, id); (err != nil) != fails || (a.UndoneAt == nil) != fails || a.UndoUnknown || fails && a.Undo == nil {
				t.Fatalf("%+v, %v", a, err)
			}
		})
	}
	t.Run("it was gone before", func(t *testing.T) {
		h, api, _, id := darkened(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := h.svc.Undo(ctx, h.alice, id); err == nil {
			t.Fatal("undone for nobody")
		}
		if a := asStored(t, h, id); a.UndoneAt != nil || a.Undo == nil || api.made() != 0 {
			t.Fatalf("%+v", a)
		}
	})
}

// A message between the kill and the sweep comes before anybody knows. What it hears then must not deny the undo, and the one after the sweep hears how it ended.
func TestAMessageBeforeTheSweepStillHearsOfTheUndoLater(t *testing.T) {
	h, api, convID, id := darkened(t)
	api.after = func() int { panic("killed") }
	killedUndoing(t, h, id)
	h.clock = h.clock.Add(time.Minute)
	t.Logf("before the sweep the model hears %q", heardNext(t, h, convID))
	sweepLater(t, h)
	if told := heardNext(t, h, convID); !strings.Contains(told, "no longer hold") {
		t.Fatalf("after the sweep the model heard %q", told)
	}
}

// killedTools goes away while it undoes.
type killedTools struct{ fakeTools }

func (k *killedTools) Undo(context.Context, Caller, string) (*Action, error) { panic("killed") }

func TestAnUndoOfAToolsChangeThatWasCutOffIsUnknown(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", "restart_container", map[string]any{"name": "web"})), answer("Done."), answer("Noted."))
	h.svc.WithReadBack(func(context.Context, string) (string, error) { return "read-token", nil })
	tools := &killedTools{}
	h.svc.WithTools(tools)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "restart web", nil, e); err != nil {
		t.Fatal(err)
	}
	id := pendingAction(t, e).ID
	if err := h.svc.Decide(t.Context(), h.alice, id, true, &events{}); err != nil {
		t.Fatal(err)
	}
	killedUndoing(t, h, id)
	if a := asStored(t, h, id); a.UndoneAt != nil || a.UndoUnknown || a.Undo != nil {
		t.Fatalf("at once: %+v", a)
	}
	for range 2 {
		sweepLater(t, h)
		if a := asStored(t, h, id); a.UndoneAt != nil || !a.UndoUnknown || a.Undo != nil {
			t.Fatalf("after the sweep: %+v", a)
		}
	}
	if _, err := h.svc.Undo(t.Context(), h.alice, id); !errors.Is(err, ErrUndoClosed) {
		t.Fatalf("again = %v", err)
	}
	if !slices.Equal(tools.decided, []string{"approved ref-1"}) {
		t.Errorf("decided = %v", tools.decided)
	}
}
