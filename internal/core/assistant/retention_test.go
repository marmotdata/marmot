package assistant

import (
	"errors"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/settings"
)

func conversationIDs(t *testing.T, h *harness, c Caller) map[string]bool {
	t.Helper()
	list, _, err := h.svc.Conversations(t.Context(), c.UserID, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, c := range list {
		out[c.ID] = true
	}
	return out
}

func TestOldConversationsAreDeletedAndAContinuedOneIsKept(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("Still here."))
	h.svc.WithSettings(settings.NewPostgresStore(h.svc.store.db))
	ctx := t.Context()
	at := func(days int) time.Time { return h.clock.AddDate(0, 0, -days) }
	conv := func(days int) string {
		c, err := h.svc.store.createConversation(ctx, h.alice.UserID, "t", "nonce", "", at(days))
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	old, recent, continued, busy := conv(40), conv(10), conv(45), conv(50)
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE assistant_conversations SET busy_until = $2 WHERE id::text = $1`, busy, h.clock.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Writing in an old conversation makes it as fresh as a new one
	if err := h.svc.Send(ctx, h.alice, continued, "Are you still there?", nil, &events{}); err != nil {
		t.Fatal(err)
	}

	n, err := h.svc.Sweep(ctx, h.clock)
	if err != nil || n != 1 {
		t.Fatalf("swept %d, %v", n, err)
	}
	left := conversationIDs(t, h, h.alice)
	if left[old] || !left[recent] || !left[continued] || !left[busy] {
		t.Errorf("left after 30 days = %v", left)
	}

	if _, err := h.svc.SaveSettings(ctx, Settings{RetentionDays: 7}, ""); err != nil {
		t.Fatal(err)
	}
	if st, err := h.svc.Settings(ctx); err != nil || st.RetentionDays != 7 {
		t.Fatalf("settings = %+v, %v", st, err)
	}
	if _, err := h.svc.Sweep(ctx, h.clock); err != nil {
		t.Fatal(err)
	}
	if left := conversationIDs(t, h, h.alice); left[recent] || !left[continued] {
		t.Errorf("left after 7 days = %v", left)
	}
}

func TestRetentionIsKeptInRange(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	if st, err := h.svc.Settings(t.Context()); err != nil || st.RetentionDays != DefaultRetentionDays {
		t.Fatalf("defaults without a store = %+v, %v", st, err)
	}
	h.svc.WithSettings(settings.NewPostgresStore(h.svc.store.db))
	for _, days := range []int{0, -1, MaxRetentionDays + 1} {
		if _, err := h.svc.SaveSettings(t.Context(), Settings{RetentionDays: days}, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%d days: %v", days, err)
		}
	}
}

func TestClearingTakesOnlyThePersonsOwnConversations(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	ctx := t.Context()
	for _, c := range []Caller{h.alice, h.alice, h.bob} {
		if _, err := h.svc.store.createConversation(ctx, c.UserID, "t", "nonce", "", h.clock); err != nil {
			t.Fatal(err)
		}
	}
	n, err := h.svc.DeleteAll(ctx, h.alice.UserID)
	if err != nil || n != 2 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if left := conversationIDs(t, h, h.alice); len(left) != 0 {
		t.Errorf("alice still has %v", left)
	}
	if left := conversationIDs(t, h, h.bob); len(left) != 1 {
		t.Errorf("bob has %v", left)
	}
}
