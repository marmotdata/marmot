package tasks

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/auth"
)

const maxDraftChannels = 50

// draftChannel is a chat channel of a team, which an agent can send its results to without a tool.
type draftChannel struct {
	Name     string `json:"name"`
	Team     string `json:"team"`
	id       string
	provider string
}

// draftChannels lists the channels the person may send an agent's results to, the same ones that saving it allows.
func (s *Service) draftChannels(ctx context.Context, p auth.Principal, cat *draftCatalogue) error {
	if p == nil {
		return nil
	}
	userID := ""
	if p.Type() == auth.PrincipalTypeUser {
		userID = p.ID()
	}
	rows, err := s.store.db.Query(ctx, `SELECT d.id::text, d.channel_name, d.provider, t.name FROM chat_destinations d JOIN teams t ON t.id = d.team_id
		WHERE d.enabled AND ($1 OR EXISTS (SELECT 1 FROM team_members m WHERE m.team_id = d.team_id AND m.user_id::text = $2))
		ORDER BY lower(d.channel_name), d.id LIMIT $3`, p.IsAdmin(), userID, maxDraftChannels)
	if err != nil {
		return fmt.Errorf("listing the channels to report to: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c draftChannel
		if err := rows.Scan(&c.id, &c.Name, &c.provider, &c.Team); err != nil {
			return err
		}
		if c.Name = strings.TrimPrefix(c.Name, "#"); c.Name == "" {
			continue
		}
		c.Name = "#" + c.Name
		cat.Channels = append(cat.Channels, c)
	}
	return rows.Err()
}

// channelsCalled are the channels with a name, written with or without its #.
func (c *draftCatalogue) channelsCalled(name string) []draftChannel {
	var out []draftChannel
	for _, ch := range c.Channels {
		if strings.EqualFold(strings.TrimPrefix(ch.Name, "#"), strings.TrimPrefix(name, "#")) {
			out = append(out, ch)
		}
	}
	return out
}

// reportsToChannel reports whether the draft's results go to a channel for which is holds.
func (c *draftCatalogue) reportsToChannel(d *Draft, is func(draftChannel) bool) bool {
	return d.ReportsTo != nil && d.ReportsTo.Type == ReportsToChannel &&
		slices.ContainsFunc(c.Channels, func(ch draftChannel) bool { return ch.id == d.ReportsTo.ID && is(ch) })
}
