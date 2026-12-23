package chatops

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// externalFor is how long what a platform said of who reads a channel holds, and so how long a channel may go on being used after it is shared.
const externalFor = 5 * time.Minute

// externals remembers which channels are shared with another company.
type externals struct {
	mu    sync.Mutex
	known map[string]externalSaid
}

type externalSaid struct {
	external bool
	until    time.Time
}

func (e *externals) get(key string, now time.Time) (external, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	said, ok := e.known[key]
	return said.external, ok && now.Before(said.until)
}

func (e *externals) set(key string, external bool, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, said := range e.known {
		if !now.Before(said.until) {
			delete(e.known, k)
		}
	}
	e.known[key] = externalSaid{external: external, until: now.Add(externalFor)}
}

// external reports whether people of another company read a channel, and is an error when the platform should know and does not say.
func (s *Service) external(ctx context.Context, p chat.Platform, creds *chat.Credentials, channelID string) (bool, error) {
	asks, ok := p.(chat.ExternalChannels)
	if !ok {
		return false, nil
	}
	if external, ok := s.externals.get(creds.ConnectionID+" "+channelID, s.now()); ok {
		return external, nil
	}
	external, err := asks.External(ctx, creds, channelID)
	if err != nil {
		return false, fmt.Errorf("asking who reads a channel: %w", Clean(creds, err))
	}
	s.learnExternal(ctx, creds.ConnectionID, channelID, external)
	return external, nil
}

func (s *Service) learnExternal(ctx context.Context, connectionID, channelID string, external bool) {
	s.externals.set(connectionID+" "+channelID, external, s.now())
	if err := s.store.noteExternal(ctx, connectionID, channelID, external); err != nil {
		log.Warn().Err(err).Str("connection_id", connectionID).Msg("Recording that a channel is shared with another company failed")
	}
}

// allowed refuses a channel shared with another company with ErrExternal, unless one of its settings confirms that. ids limits them to some, and it returns those to go by. When the platform does not say, only a confirmed channel is used.
func (s *Service) allowed(ctx context.Context, p chat.Platform, creds *chat.Credentials, channelID string, ids []string) ([]string, error) {
	external, askErr := s.external(ctx, p, creds, channelID)
	if askErr == nil && !external {
		return ids, nil
	}
	confirmed, err := s.store.confirmed(ctx, creds.ConnectionID, channelID, ids)
	switch {
	case err != nil:
		return nil, err
	case len(confirmed) > 0:
		return slices.Clone(confirmed), nil
	case askErr != nil:
		return nil, askErr
	}
	return nil, ErrExternal
}
