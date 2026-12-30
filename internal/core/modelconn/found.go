package modelconn

import (
	"context"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// FoundModel is a model that already answers where people run models themselves, for a form to offer.
type FoundModel struct {
	// Service is the program that serves it: Ollama, LM Studio or llama.cpp.
	Service string `json:"service"`
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	// ContextTokens is the window the service runs the model with, or 0 when it does not say yet.
	ContextTokens int `json:"context_tokens,omitempty"`
	// Here is set when the service showed that the model runs on Marmot's own machine. Without it a person has to say where it runs.
	Here bool `json:"here"`
	// TooSmall is set when the window has to be raised before Marmot can use the model.
	TooSmall bool `json:"too_small,omitempty"`
} // @name FoundModel

// FoundModels is what a form for a new model starts from.
type FoundModels struct {
	Models []FoundModel `json:"models"`
	// OllamaAddress is the address to suggest for Ollama on Marmot's own machine.
	OllamaAddress string `json:"ollama_address"`
	// InContainer is set when Marmot runs in a container, where localhost is the container itself and Ollama has to be told to listen for it.
	InContainer bool `json:"in_container,omitempty"`
} // @name FoundModels

// SetFinding says whether Found may look for models. It is off until the server turns it on.
func (s *Service) SetFinding(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finding = on
}

// Found looks for models someone already runs on Marmot's own machine, at a few fixed addresses (llm.FindModels). It looks only while no model is connected, and never when nobody may add one or it is turned off. The address to suggest is there all the same. Nothing is saved: the caller offers what was found, and a person decides.
func (s *Service) Found(ctx context.Context) (*FoundModels, error) {
	out := &FoundModels{Models: []FoundModel{}}
	out.OllamaAddress, out.InContainer = llm.OllamaAddress()
	s.mu.RLock()
	off := !s.finding || s.managed || len(s.provided) > 0
	s.mu.RUnlock()
	if off {
		return out, nil
	}
	connected, err := s.List(ctx)
	if err != nil || len(connected) > 0 {
		return out, err
	}
	for _, m := range s.look(ctx) {
		out.Models = append(out.Models, FoundModel{Service: m.Service, BaseURL: m.BaseURL, Model: m.Model, ContextTokens: m.ContextTokens, Here: m.Here,
			TooSmall: m.ContextTokens > 0 && m.ContextTokens < llm.MinContextTokens})
	}
	return out, nil
}
