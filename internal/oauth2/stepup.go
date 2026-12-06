package oauth2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// KindStepUp holds the ticket that ties a confirm-it's-you sign-in at a provider to the Marmot user who asked for it.
const KindStepUp = "step_up"

// StepUpTTL is how long a person has to finish signing in at the provider, which may involve a second factor.
const StepUpTTL = 10 * time.Minute

// StepUp is what a step-up ticket points at.
type StepUp struct {
	UserID   string `json:"user_id"`
	Provider string `json:"provider"`
	// ReturnTo is the path the sign-in comes back to, or empty for the page that tells the opening window.
	ReturnTo string `json:"return_to,omitempty"`
}

// PutStepUp parks a step-up for the user, keyed by a digest of the ticket so the table never holds one that works.
func (s *Store) PutStepUp(ctx context.Context, ticket string, stepUp StepUp) error {
	data, err := json.Marshal(stepUp)
	if err != nil {
		return fmt.Errorf("encoding step-up: %w", err)
	}
	return s.repo.PutSession(ctx, KindStepUp, hashTicket(ticket), data, StepUpTTL)
}

// TakeStepUp redeems a step-up ticket once. It returns ErrNoRecord when the ticket is unknown, expired or already spent.
func (s *Store) TakeStepUp(ctx context.Context, ticket string) (StepUp, error) {
	data, err := s.repo.TakeSession(ctx, KindStepUp, hashTicket(ticket))
	if err != nil {
		return StepUp{}, err
	}
	var out StepUp
	if err := json.Unmarshal(data, &out); err != nil {
		return StepUp{}, fmt.Errorf("decoding step-up: %w", err)
	}
	if out.UserID == "" || out.Provider == "" {
		return StepUp{}, errors.New("step-up names no user or provider")
	}
	return out, nil
}
