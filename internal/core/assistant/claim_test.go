package assistant

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTheConversationOfAKilledTurnIsFreeWithinAMinute(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("Hello."))
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "hi", nil, e); err != nil {
		t.Fatal(err)
	}
	id, st := conversationID(t, e), h.svc.store
	until := h.clock.Add(6 * time.Minute)
	killed, err := st.claim(t.Context(), h.alice.UserID, id, h.clock, until)
	if err != nil {
		t.Fatal(err)
	}
	killed.letGo()
	if _, err := st.claim(t.Context(), h.alice.UserID, id, h.clock.Add(claimFor-time.Second), until); !errors.Is(err, errBusy) {
		t.Fatalf("a claim that may be alive was taken: %v", err)
	}
	// One that is alive is kept up, by its own token alone
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go st.keepClaim(ctx, id, killed.token, h.clock.Add(claimFor), until, time.Millisecond)
	busy := func(at time.Time) bool {
		var yes bool
		if err := st.db.QueryRow(t.Context(), `SELECT busy_until > $2 FROM assistant_conversations WHERE id::text = $1`, id, at).Scan(&yes); err != nil {
			t.Fatal(err)
		}
		return yes
	}
	for i := 0; !busy(h.clock.Add(claimFor + time.Second)); i++ {
		if i > 500 {
			t.Fatal("a live claim was not kept up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	next, err := st.claim(t.Context(), h.alice.UserID, id, h.clock.Add(3*claimFor), until)
	if err != nil {
		t.Fatalf("the conversation of a killed turn was refused: %v", err)
	}
	if next.token == killed.token {
		t.Fatal("the next turn has no claim of its own")
	}
	next.letGo()
}
