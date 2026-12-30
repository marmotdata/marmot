package chatops

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	maxTaskIDs   = 50
	maxChannelID = 64
	maxPerTeam   = 50
	maxListed    = 1000
)

// MayManage reports whether by may choose teamID's channels: whoever manages chat or teams on the instance, and the team's own owners.
func (s *Service) MayManage(ctx context.Context, by auth.Principal, teamID string) (bool, error) {
	manages, _, err := s.standing(ctx, by, teamID)
	return manages, err
}

// MayRead reports whether by may see which channels teamID chose: whoever may choose them, and everyone in the team, who may have their agents report there.
func (s *Service) MayRead(ctx context.Context, by auth.Principal, teamID string) (bool, error) {
	manages, member, err := s.standing(ctx, by, teamID)
	return manages || member, err
}

// standing is whether by may choose teamID's channels, and whether they are in the team. The second is not looked up for someone whose permissions already say the first.
func (s *Service) standing(ctx context.Context, by auth.Principal, teamID string) (manages, member bool, err error) {
	if by == nil {
		return false, false, nil
	}
	if by.HasPermission("chat", "manage") || by.HasPermission("teams", "manage") {
		return true, false, nil
	}
	if by.Type() != auth.PrincipalTypeUser || s.teams == nil {
		return false, false, nil
	}
	if _, err := uuid.Parse(teamID); err != nil {
		return false, false, nil
	}
	m, err := s.teams.GetMember(ctx, teamID, by.ID())
	if errors.Is(err, team.ErrMemberNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("reading who is in the team: %w", err)
	}
	return m.Role == team.RoleOwner, true, nil
}

// asSeenBy leaves out of a team's channels what somebody who may read them but not choose them need not know: what is wrong with the bot, and which agents a channel hears of when they may not see agents.
func (s *Service) asSeenBy(ctx context.Context, by auth.Principal, teamID string, read func() ([]*Destination, error)) ([]*Destination, error) {
	manages, member, err := s.standing(ctx, by, teamID)
	if err != nil {
		return nil, err
	}
	if !manages && !member {
		return nil, ErrForbidden
	}
	list, err := read()
	if err != nil || manages {
		return list, err
	}
	for _, d := range list {
		d.LastError = nil
		if !seesAgents(by) {
			d.Events, d.TaskIDs, d.IncludeResults = []string{}, []string{}, false
		}
	}
	return list, nil
}

// mayEdit refuses whoever may not choose the team's channels, or asks for more than they may see themselves.
func (s *Service) mayEdit(ctx context.Context, by auth.Principal, teamID string, in *DestinationInput) error {
	may, err := s.MayManage(ctx, by, teamID)
	if err != nil {
		return err
	}
	if !may || (in != nil && len(in.Events) > 0 && !by.HasPermission("tasks", "view")) {
		return ErrForbidden
	}
	if in != nil && in.IncludeResults && !by.HasPermission("tasks", "read") {
		return ErrResultsForbidden
	}
	return nil
}

func checkDestination(in *DestinationInput) error {
	if in.ChannelID == "" || len(in.ChannelID) > maxChannelID {
		return invalid("channel_id", "choose a channel")
	}
	if len(in.Events) == 0 && !in.Answers {
		return invalid("events", "choose at least one kind of update, or have Marmot answer questions there")
	}
	events := []string{}
	for _, e := range in.Events {
		if !slices.Contains(Events, e) {
			return invalid("events", "unknown event "+e)
		}
		if !slices.Contains(events, e) {
			events = append(events, e)
		}
	}
	in.Events = events
	if len(in.TaskIDs) > maxTaskIDs {
		return invalid("task_ids", fmt.Sprintf("choose at most %d agents, or none for every agent", maxTaskIDs))
	}
	ids := []string{}
	for _, id := range in.TaskIDs {
		if _, err := uuid.Parse(id); err != nil {
			return invalid("task_ids", "unknown agent")
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	in.TaskIDs = ids
	return nil
}

// channel checks that the bot can see the channel and that it may be used, and returns it.
func (s *Service) channel(ctx context.Context, p chat.Platform, creds *chat.Credentials, channelID string, confirmed *bool) (chat.Channel, error) {
	channels, err := s.channels(ctx, p, creds)
	if err != nil {
		return chat.Channel{}, err
	}
	for _, c := range channels {
		if c.ID != channelID {
			continue
		}
		c.Name = chat.Truncate(c.Name, 255)
		if _, asks := p.(chat.ExternalChannels); asks {
			s.learnExternal(ctx, creds.ConnectionID, c.ID, c.External)
		}
		if c.External && (confirmed == nil || !*confirmed) {
			return chat.Channel{}, ErrExternal
		}
		return c, nil
	}
	return chat.Channel{}, invalid("channel_id", "the bot cannot post to that channel: add it to the channel first")
}

// CreateDestination sets up a channel for a team.
func (s *Service) CreateDestination(ctx context.Context, by auth.Principal, teamID string, in DestinationInput) (*Destination, error) {
	if err := s.mayEdit(ctx, by, teamID, &in); err != nil {
		return nil, err
	}
	if err := checkDestination(&in); err != nil {
		return nil, err
	}
	creds, p, err := s.Credentials(ctx, in.ConnectionID)
	if err != nil {
		return nil, err
	}
	n, err := s.store.countDestinations(ctx, teamID)
	if err != nil {
		return nil, err
	}
	if n >= maxPerTeam {
		return nil, invalid("", fmt.Sprintf("a team may use at most %d channels", maxPerTeam))
	}
	c, err := s.channel(ctx, p, creds, in.ChannelID, in.ExternalConfirmed)
	if err != nil {
		return nil, err
	}
	return s.store.createDestination(ctx, &Destination{
		TeamID: teamID, Provider: creds.Provider, ConnectionID: creds.ConnectionID, ChannelID: in.ChannelID, ChannelName: c.Name, External: c.External, ExternalConfirmed: c.External,
		Events: in.Events, TaskIDs: in.TaskIDs, IncludeResults: in.IncludeResults, Answers: in.Answers,
		Enabled: in.Enabled == nil || *in.Enabled, CreatedBy: by.DisplayName(), ownerID: ownerID(by),
	})
}

// ownerID is the user a destination's posts are checked against, empty for anything but a person.
func ownerID(by auth.Principal) string {
	if by.Type() != auth.PrincipalTypeUser {
		return ""
	}
	return by.ID()
}

// UpdateDestination changes a destination. Saving makes whoever saves it its owner, whose access its posts are checked against.
func (s *Service) UpdateDestination(ctx context.Context, by auth.Principal, teamID, id string, in DestinationInput) (*Destination, error) {
	if err := s.mayEdit(ctx, by, teamID, &in); err != nil {
		return nil, err
	}
	cur, err := s.store.getDestination(ctx, teamID, id)
	if err != nil {
		return nil, err
	}
	if in.ConnectionID != "" && in.ConnectionID != cur.ConnectionID {
		return nil, invalid("connection_id", "a channel keeps its bot: add it again with the other one instead")
	}
	if err := checkDestination(&in); err != nil {
		return nil, err
	}
	if in.ChannelID != cur.ChannelID {
		creds, p, err := s.Credentials(ctx, cur.ConnectionID)
		if err != nil {
			return nil, err
		}
		c, err := s.channel(ctx, p, creds, in.ChannelID, in.ExternalConfirmed)
		if err != nil {
			return nil, err
		}
		cur.ChannelName, cur.External, cur.ExternalConfirmed = c.Name, c.External, c.External
	} else if in.ExternalConfirmed != nil {
		if cur.ExternalConfirmed = *in.ExternalConfirmed; cur.ExternalConfirmed {
			creds, p, err := s.Credentials(ctx, cur.ConnectionID)
			if err != nil {
				return nil, err
			}
			if cur.External, err = s.external(ctx, p, creds, cur.ChannelID); err != nil {
				return nil, err
			}
			cur.ExternalConfirmed = cur.External
		}
	}
	if in.Enabled != nil {
		cur.Enabled = *in.Enabled
	}
	cur.ChannelID, cur.Events, cur.TaskIDs, cur.IncludeResults, cur.Answers, cur.ownerID = in.ChannelID, in.Events, in.TaskIDs, in.IncludeResults, in.Answers, ownerID(by)
	return s.store.updateDestination(ctx, cur)
}

// GetDestination returns one of a team's channels, to whoever may read them.
func (s *Service) GetDestination(ctx context.Context, by auth.Principal, teamID, id string) (*Destination, error) {
	list, err := s.asSeenBy(ctx, by, teamID, func() ([]*Destination, error) {
		d, err := s.store.getDestination(ctx, teamID, id)
		return []*Destination{d}, err
	})
	if err != nil {
		return nil, err
	}
	return list[0], nil
}

// ListDestinations returns a team's channels, to whoever may read them.
func (s *Service) ListDestinations(ctx context.Context, by auth.Principal, teamID string) ([]*Destination, error) {
	return s.asSeenBy(ctx, by, teamID, func() ([]*Destination, error) { return s.store.listDestinations(ctx, teamID) })
}

// AllDestinations returns every team's channels, for whoever manages chat.
func (s *Service) AllDestinations(ctx context.Context, by auth.Principal) ([]*Destination, error) {
	if by == nil || !by.HasPermission("chat", "manage") {
		return nil, ErrForbidden
	}
	return s.store.allDestinations(ctx)
}

// DeleteDestination removes one of a team's channels.
func (s *Service) DeleteDestination(ctx context.Context, by auth.Principal, teamID, id string) error {
	if err := s.mayEdit(ctx, by, teamID, nil); err != nil {
		return err
	}
	return s.store.deleteDestination(ctx, teamID, id)
}

// AnswersIn returns the setting that has Marmot answer in a channel, which names the team it answers for, or ErrNotFound when it does not answer there and ErrExternal when it may not yet, since another company reads the channel.
func (s *Service) AnswersIn(ctx context.Context, connectionID, channelID string) (*Destination, error) {
	d, err := s.store.answersIn(ctx, connectionID, channelID)
	if err != nil {
		return nil, err
	}
	creds, p, err := s.Credentials(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	if _, err := s.allowed(ctx, p, creds, channelID, []string{d.ID}); err != nil {
		return nil, err
	}
	return d, nil
}

// TestDestination posts a test message now and says whether it arrived.
func (s *Service) TestDestination(ctx context.Context, by auth.Principal, teamID, id string) error {
	if err := s.mayEdit(ctx, by, teamID, nil); err != nil {
		return err
	}
	d, err := s.store.getDestination(ctx, teamID, id)
	if err != nil {
		return err
	}
	return s.post(ctx, d, chat.Outgoing{Card: &chat.Card{Title: "Marmot is connected", Body: "Updates for this team appear in this channel.", Tone: chat.ToneInfo, URL: s.URL(ctx, d.ConnectionID, "/")}})
}

// post sends a message to a destination and records how that went.
func (s *Service) post(ctx context.Context, d *Destination, out chat.Outgoing) error {
	creds, p, err := s.Credentials(ctx, d.ConnectionID)
	if err == nil {
		_, err = s.allowed(ctx, p, creds, d.ChannelID, []string{d.ID})
	}
	if err == nil {
		if _, err = p.Send(ctx, creds, chat.Target{ChannelID: d.ChannelID}, out); err != nil {
			err = Clean(creds, err)
		}
	}
	if recErr := s.store.recordDelivery(ctx, d.ID, s.now(), err); recErr != nil {
		log.Warn().Err(recErr).Str("destination_id", d.ID).Msg("Recording a chat message failed")
	}
	return err
}

// TestConnection sends a test message to whoever asks, in a direct message to the account they linked there.
func (s *Service) TestConnection(ctx context.Context, userID, connectionID string) error {
	creds, p, err := s.Credentials(ctx, connectionID)
	if err != nil {
		return err
	}
	links, err := s.store.links(ctx, userID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(links, func(l *Link) bool { return l.Provider == creds.Provider && l.WorkspaceID == creds.WorkspaceID })
	if i < 0 {
		return ErrNotLinked
	}
	channelID, err := p.DirectChannel(ctx, creds, links[i].ExternalUserID)
	if err == nil {
		_, err = p.Send(ctx, creds, chat.Target{ChannelID: channelID}, chat.Outgoing{Text: "Marmot is connected. Ask it a question here."})
	}
	return Clean(creds, err)
}
