package assistant

import (
	"net/http"
	"strings"
	"testing"
)

// An undo is never shown as made when it was not, also when somebody else changed the same thing before the sweep looked.
func TestAnUndoThatNeverRanIsNotShownAsMadeAfterAnotherEdit(t *testing.T) {
	h, api, convID, id := darkened(t)
	api.before = func() int { panic("killed") }
	killedUndoing(t, h, id)
	if api.made() != 0 {
		t.Fatal("the undo was made")
	}
	api.is("auto")
	sweepLater(t, h)
	if a := asStored(t, h, id); a.UndoneAt != nil {
		t.Errorf("shown as undone at %v, though no undo was made: the theme was light, then dark and is auto now", a.UndoneAt)
	}
	if told := heardNext(t, h, convID); strings.Contains(told, "the person undid") && !strings.Contains(told, "may or may not") {
		t.Errorf("the model heard %q", told)
	}
}

// The same end by another way: the undo was refused because of the edit, and the process went away before the refusal was kept.
func TestARefusedUndoThatWasCutOffIsNotShownAsMade(t *testing.T) {
	h, api, _, id := darkened(t)
	api.is("auto")
	if ok, err := h.svc.store.beginUndo(t.Context(), id, h.clock); err != nil || !ok {
		t.Fatal(ok, err)
	}
	sweepLater(t, h)
	if a := asStored(t, h, id); a.UndoneAt != nil {
		t.Errorf("shown as undone at %v, though it was refused", a.UndoneAt)
	}
}

// Nobody knows how the undo ended, so the model is not told that the change no longer holds.
func TestTheModelIsNotToldAnUnknownUndoWasMade(t *testing.T) {
	h, api, convID, id := darkened(t)
	h.svc.WithReadBack(nil)
	api.before = func() int { panic("killed") }
	killedUndoing(t, h, id)
	sweepLater(t, h)
	if a := asStored(t, h, id); !a.UndoUnknown || a.UndoneAt != nil {
		t.Fatalf("%+v", a)
	}
	told := heardNext(t, h, convID)
	if !strings.Contains(told, "may or may not hold") {
		t.Errorf("the model heard nothing of it: %q", told)
	}
	if strings.Contains(told, "so they no longer hold") {
		t.Errorf("the model is told of a change nobody knows the end of that it no longer holds: %q", told)
	}
	if again := heardNext(t, h, convID); strings.Contains(again, "may or may not hold") {
		t.Errorf("it is told twice: %q", again)
	}
}

// An undo whose answer was lost after it was made is not offered as if the change still stood.
func TestAnUndoMadeWhoseAnswerWasLostIsNotShownAsStanding(t *testing.T) {
	h, api, _, id := darkened(t)
	api.after = func() int { return http.StatusGatewayTimeout }
	_, err := h.svc.Undo(t.Context(), h.alice, id)
	a := asStored(t, h, id)
	t.Logf("undo = %v, the theme is %s, undone %v, unknown %v, offered again %v", err, api.theme, a.UndoneAt != nil, a.UndoUnknown, a.Undo != nil)
	if a.UndoneAt == nil && !a.UndoUnknown && a.Undo != nil {
		t.Error("the change reads as standing though its undo was made")
	}
}
