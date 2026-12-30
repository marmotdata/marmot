package modelconn

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
)

const (
	// askWindowFrom is how many tokens a context takes before the server is asked for its window. Ollama's smallest default is 4096, so less than half of that fits everywhere.
	askWindowFrom = 2048
	// windowTTL is how long an answer is kept, since a server can be started again with another window.
	windowTTL = 5 * time.Minute
	// noWindowTTL is how long a server that does not say is left alone. Only Ollama and llama.cpp's server say.
	noWindowTTL = 30 * time.Minute
)

// windows remembers the context windows servers said they run their models with.
type windows struct {
	mu    sync.Mutex
	known map[string]knownWindow
}

type knownWindow struct {
	tokens int
	until  time.Time
}

// window is how many tokens a request to c and its reply may take together: what was entered for the connection, or what its server really runs the model with when it says and that is less. need is about what the request takes. 0 means nobody knows.
func (s *Service) window(ctx context.Context, c Connection, need int) int {
	if c.BaseURL == "" || c.Protocol != ProtocolOpenAI || need < askWindowFrom {
		return c.ContextTokens
	}
	// By connection and its last change, since what a server says can depend on the key
	key := strings.Join([]string{c.ID, c.UpdatedAt.String(), c.BaseURL, c.Model}, "\n")
	s.windows.mu.Lock()
	known, ok := s.windows.known[key]
	s.windows.mu.Unlock()
	if !ok || time.Now().After(known.until) {
		secret := ""
		if c.HasAPIKey {
			// Without it the server may still say
			if on, err := s.resolveID(ctx, PurposeChat, c.ID); err == nil {
				secret = llm.KeyFor(on.Model, c.BaseURL)
			}
		}
		found, err := llm.DiscoverContextLength(ctx, c.BaseURL, secret, c.Model)
		if ctx.Err() != nil {
			return c.ContextTokens
		}
		switch {
		case err != nil:
			known = knownWindow{until: time.Now().Add(noWindowTTL)}
		case found.Tokens > 0:
			known = knownWindow{tokens: found.Tokens, until: time.Now().Add(windowTTL)}
		default:
			// Ollama says once it has loaded the model, which the next call makes it do
			return c.ContextTokens
		}
		s.windows.mu.Lock()
		if s.windows.known == nil {
			s.windows.known = map[string]knownWindow{}
		}
		s.windows.known[key] = known
		s.windows.mu.Unlock()
	}
	if known.tokens > 0 && (c.ContextTokens == 0 || known.tokens < c.ContextTokens) {
		return known.tokens
	}
	return c.ContextTokens
}
