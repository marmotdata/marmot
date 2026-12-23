package assistant

import (
	"slices"
	"testing"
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
