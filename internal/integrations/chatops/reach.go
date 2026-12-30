package chatops

import (
	"context"
	"errors"
	"fmt"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Reachable is a chat account a user can be sent a direct message at, and the connection to send it with.
type Reachable struct {
	ConnectionID   string
	Provider       string
	ExternalUserID string
}

// Reach returns where a user can be sent a direct message now: each account they linked that a working bot reaches, once for each bot, since an account linked in several places of one bot has one conversation with it. It is empty for a user who linked none or may no longer use chat.
func (s *Service) Reach(ctx context.Context, userID string) ([]Reachable, error) {
	if !s.Enabled() {
		return nil, nil
	}
	links, err := s.store.links(ctx, userID)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	u, err := s.users.Get(ctx, userID)
	if errors.Is(err, user.ErrUserNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading user: %w", err)
	}
	if _, err := s.usable(ctx, u); errors.Is(err, ErrNotLinked) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	workspaces := map[string][]chat.Workspace{}
	seen := map[string]bool{}
	var out []Reachable
	for _, l := range links {
		if _, known := s.platforms[l.Provider]; !known {
			continue
		}
		if _, asked := workspaces[l.Provider]; !asked {
			if workspaces[l.Provider], err = s.conns.ChatWorkspaces(ctx, l.Provider); err != nil {
				return nil, fmt.Errorf("listing %s connections: %w", l.Provider, err)
			}
		}
		for _, w := range workspaces[l.Provider] {
			if w.WorkspaceID == "" || w.WorkspaceID != l.WorkspaceID {
				continue
			}
			creds, _, err := s.Credentials(ctx, w.ConnectionID)
			if errors.Is(err, ErrConnection) {
				continue
			}
			if err != nil {
				return nil, err
			}
			key := tokens{bot: creds.BotToken}.key(l.Provider) + " " + l.ExternalUserID
			if !seen[key] {
				seen[key] = true
				out = append(out, Reachable{ConnectionID: w.ConnectionID, Provider: l.Provider, ExternalUserID: l.ExternalUserID})
			}
		}
	}
	return out, nil
}
