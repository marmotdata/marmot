package assistant

import (
	"net/http"
	"testing"
)

// Each way a server error can leave things: put back, still there or changed by somebody else meanwhile.
func TestAServerErrorOfAnUndoIsToldByWhatIsThere(t *testing.T) {
	for name, c := range map[string]struct {
		theme                  string
		undone, unknown, again bool
	}{
		"it was made":           {theme: "light", undone: true},
		"it was not made":       {theme: "dark", again: true},
		"somebody else came by": {theme: "auto", unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, api, _, id := darkened(t)
			api.before = func() int { api.is(c.theme); return http.StatusInternalServerError }
			_, err := h.svc.Undo(t.Context(), h.alice, id)
			if (err == nil) != c.undone {
				t.Fatalf("undo = %v", err)
			}
			if a := asStored(t, h, id); (a.UndoneAt != nil) != c.undone || (a.Undo != nil && a.UndoneAt == nil) != c.again {
				t.Fatalf("at once %+v", a)
			}
			sweepLater(t, h)
			if a := asStored(t, h, id); (a.UndoneAt != nil) != c.undone || a.UndoUnknown != c.unknown || (a.Undo != nil && a.UndoneAt == nil) != c.again {
				t.Fatalf("after the sweep %+v", a)
			}
		})
	}
}
