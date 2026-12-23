package assistant

import (
	"errors"
	"slices"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// What is recorded of a turn says where the person asked from, and says nothing when that was not said.
func TestTheRecordSaysWhereATurnCameFrom(t *testing.T) {
	for _, surface := range []string{"slack", SurfaceWeb, ""} {
		t.Run("from "+surface, func(t *testing.T) {
			h := newHarness(t, PlanLimits{},
				calls(call("c1", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]any{"user_description": "Orders."}, "reason": "Describe it."})),
				answer("Left as it was."),
			)
			c := h.alice
			c.Via = Via{Surface: surface}
			e := &events{}
			if err := h.svc.Send(t.Context(), c, "", "Describe the orders table", nil, e); err != nil {
				t.Fatal(err)
			}
			if err := h.svc.Decide(t.Context(), c, pendingAction(t, e).ID, false, e); err != nil {
				t.Fatal(err)
			}
			rows, err := h.svc.store.db.Query(t.Context(), `SELECT kind, COALESCE(detail->>'surface', '') FROM assistant_events WHERE user_id = $1`, c.UserID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var kinds []string
			for rows.Next() {
				var kind, got string
				if err := rows.Scan(&kind, &got); err != nil {
					t.Fatal(err)
				}
				if got != surface {
					t.Errorf("%s was recorded as from %q, not %q", kind, got, surface)
				}
				kinds = append(kinds, kind)
			}
			if !slices.Contains(kinds, "action_asked") || !slices.Contains(kinds, "action_rejected") {
				t.Errorf("recorded = %v", kinds)
			}
		})
	}
}

// Nobody has signed in to a chat platform, so a change through Marmot's API is approved and undone in Marmot. Turning it down is not refused.
func TestAChangeIsNotMadeOrUndoneFromChat(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("c1", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"user_description": "Every order."}})),
		answer("Done."),
		calls(call("c2", toolCallAPI, map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"user_description": "Some orders."}})),
		answer("Left as it was."),
	)
	h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","user_description":"Orders."}`}
	bySurface, byToken := h.alice, h.alice
	bySurface.Via.Surface = "slack"
	byToken.Credential.Type = auth.CredentialChat
	refused := func(what string, err error) {
		t.Helper()
		var r *Refusal
		if !errors.As(err, &r) || r.Code != "decide_in_marmot" {
			t.Errorf("%s = %v", what, err)
		}
	}
	e := &events{}
	if err := h.svc.Send(t.Context(), bySurface, "", "Describe orders", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	for _, c := range []Caller{bySurface, byToken} {
		refused("approving", h.svc.Decide(t.Context(), c, a.ID, true, &events{}))
	}
	if w := h.api.writes(); len(w) != 0 {
		t.Fatalf("it was made: %+v", w)
	}
	// It is still open, for them to approve in Marmot
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	h.api.get = map[string]string{"/api/v1/assets/a1": `{"id":"a1","name":"orders","user_description":"Every order."}`}
	for _, c := range []Caller{bySurface, byToken} {
		_, err := h.svc.Undo(t.Context(), c, a.ID)
		refused("undoing", err)
	}
	if w := h.api.writes(); len(w) != 1 {
		t.Fatalf("writes = %+v", w)
	}
	if _, err := h.svc.Undo(t.Context(), h.alice, a.ID); err != nil {
		t.Errorf("the refusals spent the undo: %v", err)
	}
	e = &events{}
	if err := h.svc.Send(t.Context(), bySurface, "", "Describe orders again", nil, e); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Decide(t.Context(), bySurface, pendingAction(t, e).ID, false, &events{}); err != nil {
		t.Errorf("turning it down = %v", err)
	}
}

// A conversation says where it began, wherever it is carried on from.
func TestAConversationSaysWhereItBegan(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("Hello."), answer("Hello again."), answer("Hi."), answer("Hey."))
	began := map[string]string{}
	for _, surface := range []string{"slack", SurfaceWeb, ""} {
		c := h.alice
		c.Via.Surface = surface
		e := &events{}
		if err := h.svc.Send(t.Context(), c, "", "Hello", nil, e); err != nil {
			t.Fatal(err)
		}
		began[conversationID(t, e)] = surface
		if got := e.last("conversation").(*Conversation).Surface; got != surface {
			t.Errorf("one from %q was sent as from %q", surface, got)
		}
		if surface == "slack" {
			if err := h.svc.Send(t.Context(), h.alice, conversationID(t, e), "Still there?", nil, &events{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	list, _, err := h.svc.store.listConversations(t.Context(), h.alice.UserID, 10, 0)
	if err != nil || len(list) != len(began) {
		t.Fatalf("listed %d, %v", len(list), err)
	}
	for _, c := range list {
		one, err := h.svc.store.conversation(t.Context(), h.alice.UserID, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if want := began[c.ID]; c.Surface != want || one.Surface != want {
			t.Errorf("listed as from %q and read as from %q, want %q", c.Surface, one.Surface, want)
		}
	}
}
