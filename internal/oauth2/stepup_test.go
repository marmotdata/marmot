package oauth2

import (
	"context"
	"errors"
	"testing"
)

func TestStepUpTicketIsSingleUseAndHashed(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()
	store := NewStore(repo)

	if err := store.PutStepUp(ctx, "ticket-1", StepUp{UserID: "u1", Provider: "oidc"}); err != nil {
		t.Fatalf("PutStepUp: %v", err)
	}
	// Keyed by a digest: the ticket itself opens nothing in the table.
	if _, err := repo.TakeSession(ctx, KindStepUp, "ticket-1"); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("raw ticket found a row: %v", err)
	}
	got, err := store.TakeStepUp(ctx, "ticket-1")
	if err != nil || got.UserID != "u1" || got.Provider != "oidc" {
		t.Fatalf("TakeStepUp = %+v, %v", got, err)
	}
	if _, err := store.TakeStepUp(ctx, "ticket-1"); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("second TakeStepUp: %v, want ErrNoRecord", err)
	}
}
