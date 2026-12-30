package modelconn

import (
	"context"
	"errors"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Offered is what a service answered when asked which models it has.
type Offered struct {
	// Models is empty when the service does not say, which many do not.
	Models []OfferedModel `json:"models"`
	// Suggested is the id of the model to start with, one that can use tools. It is empty when nothing tells the models apart.
	Suggested string `json:"suggested,omitempty"`
	// BaseURL is where the models were found: the address given, with the /v1 it lacked.
	BaseURL string `json:"base_url"`
	// Problem says why there is no list when the address or the key is to blame.
	Problem string `json:"problem,omitempty" enums:"key_refused,no_answer"`
} // @name OfferedModels

// OfferedModel is one model a service has.
type OfferedModel struct {
	ID string `json:"id"`
	// ContextTokens is the model's context window, or 0 when the service does not say.
	ContextTokens int `json:"context_tokens,omitempty"`
} // @name OfferedModel

// Offered asks the service at in's address which models it has. Like a test it calls that address, so it is refused when nobody may save one, and it uses the stored key of the connection id names on the same terms. Nothing but the key is sent.
func (s *Service) Offered(ctx context.Context, in Input, id string) (*Offered, error) {
	if s.Managed() {
		return nil, ErrManaged
	}
	// Not known yet, and not what is asked
	in.Name, in.Model, in.ContextTokens = "-", "-", llm.MinContextTokens
	if err := normalise(&in); err != nil {
		return nil, err
	}
	key, err := s.keyFor(ctx, in, id)
	if err != nil {
		return nil, err
	}
	out := &Offered{Models: []OfferedModel{}, BaseURL: in.BaseURL}
	var found []llm.OfferedModel
	if in.Protocol == ProtocolAnthropic {
		found, err = llm.OfferedAnthropic(ctx, in.BaseURL, key)
	} else {
		var at string
		if found, at, err = llm.OfferedOpenAI(ctx, in.BaseURL, key); err == nil {
			out.BaseURL = at
		}
	}
	switch {
	case errors.Is(err, llm.ErrKeyRefused):
		out.Problem = "key_refused"
	case errors.Is(err, llm.ErrNoAnswer):
		out.Problem = "no_answer"
	}
	if err != nil {
		return out, nil //nolint:nilerr // a service that does not list its models can still be connected, and a test says what is wrong
	}
	for _, m := range found {
		out.Models = append(out.Models, OfferedModel{ID: m.ID, ContextTokens: m.ContextTokens})
		if m.Suggested {
			out.Suggested = m.ID
		}
	}
	return out, nil
}
