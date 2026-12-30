package assistant

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// A password is refused wherever it is in an entry, however it is quoted.
func TestAQuotedPasswordIsRefusedInEveryPartOfAnEntry(t *testing.T) {
	const secret = `Log in with "postgres://app:hunter2-Xk9pQ7vL@db/orders"`
	if llm.CheckNoSureSecrets(secret) == nil {
		t.Fatal("the text itself does not read as a password")
	}
	for name, more := range map[string]map[string]any{
		"text":    {"content": secret},
		"summary": {"summary": secret},
		"title":   {"title": secret},
		"field":   {"fields": map[string]any{"deciders": []any{secret}}},
	} {
		t.Run(name, func(t *testing.T) {
			body := map[string]any{"kind": "decision", "title": "Refunds", "content": "x"}
			for k, v := range more {
				body[k] = v
			}
			told := ""
			h := newHarness(t, PlanLimits{}, asksForEntry(body), func(turn llm.Turn) *llm.Reply {
				told = turn.Results[0].Content
				return answer("I could not.")
			})
			h.api.get = entryAPI()
			if a := askedToWrite(t, h).last("action"); a != nil {
				t.Errorf("the person was asked to approve it: %q", lines(a.(*Action).Display))
			} else if !strings.Contains(told, "password or key") {
				t.Errorf("the model heard %q", told)
			}
		})
	}
}

// An entry that comes into force later is not said to be in force.
func TestTheCardDoesNotSayAFutureEntryIsInForce(t *testing.T) {
	h := newHarness(t, PlanLimits{}, asksForEntry(map[string]any{
		"kind": "decision", "title": "Refunds", "content": "x", "status": "accepted", "fields": map[string]any{"decided_at": "2026-01-01"}, "effective_from": "2099-01-01",
	}))
	h.api.get = entryAPI()
	got := lines(pendingAction(t, askedToWrite(t, h)).Display)
	if strings.HasSuffix(got["Status"], ", in force") {
		t.Errorf("the card says %q and in force from %q", got["Status"], got["In force from"])
	}
}

// A date is read as it is saved, so a space before it does not bring an entry into force early.
func TestTheCardReadsADateAsItIsSaved(t *testing.T) {
	h := newHarness(t, PlanLimits{}, asksForEntry(map[string]any{
		"kind": "decision", "title": "Refunds", "content": "x", "status": "accepted", "fields": map[string]any{"decided_at": "2026-01-01"}, "effective_from": " 2099-01-01", "supersedes": "d1",
	}))
	h.api.get = entryAPI()
	got := lines(pendingAction(t, askedToWrite(t, h)).Display)
	if strings.HasSuffix(got["Status"], ", in force") || strings.HasSuffix(got["Replaces"], "which is marked superseded") {
		t.Errorf("the card says %q and %q, in force from %q", got["Status"], got["Replaces"], got["In force from"])
	}
}
