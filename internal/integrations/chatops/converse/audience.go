package converse

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// audience is who reads an answer besides the person asking: the team a channel answers for and what that team may do now. The zero audience is a direct message.
type audience struct {
	teamID      string
	permissions []string
}

// everything stands in an audience's permissions for a team of admins, who may do more than their roles list.
const everything = "*"

// covers reports whether all that was read for an earlier audience may be read by this one, so that a conversation may go on.
func (a audience) covers(teamID string, permissions []string) bool {
	return a.teamID == teamID && !slices.ContainsFunc(permissions, func(p string) bool { return !slices.Contains(a.permissions, p) })
}

var (
	errNoAnswers = errors.New("nobody is answered in this channel")
	// errExternal is an errNoAnswers for a channel another company reads, which nobody confirmed yet.
	errExternal = fmt.Errorf("%w: another company reads it", errNoAnswers)
	// errNobody is an errNoAnswers for a channel whose team has nobody in it, so that nothing may be said there.
	errNobody = fmt.Errorf("%w: its team is empty", errNoAnswers)
)

// audience returns who a channel's answers are for, or errNoAnswers where Marmot answers nobody.
func (s *Service) audience(ctx context.Context, connectionID, channelID string) (audience, error) {
	d, err := s.deps.Bots.AnswersIn(ctx, connectionID, channelID)
	if errors.Is(err, chatops.ErrExternal) {
		return audience{}, errExternal
	}
	if errors.Is(err, chatops.ErrNotFound) || err == nil && (!d.Answers || !d.Enabled || d.TeamID == "") {
		return audience{}, errNoAnswers
	}
	if err != nil {
		return audience{}, err
	}
	p, err := s.deps.Audience.Audience(ctx, d.TeamID)
	if errors.Is(err, auth.ErrNoMembers) {
		return audience{teamID: d.TeamID}, errNobody
	}
	if err != nil {
		return audience{}, err
	}
	a := audience{teamID: d.TeamID, permissions: slices.Clone(p.Permissions())}
	if p.IsAdmin() {
		a.permissions = append(a.permissions, everything)
	}
	slices.Sort(a.permissions)
	return a, nil
}

// channelReader is someone held to what everyone in the team a channel answers for now may do, or errNoAnswers where Marmot answers nobody. Ask it before an edit of a channel's message, since the team may be another by then.
func (s *Service) channelReader(ctx context.Context, connectionID, channelID string, u *user.User) (auth.Principal, error) {
	who, err := s.audience(ctx, connectionID, channelID)
	if err != nil {
		return nil, err
	}
	team, err := s.deps.Audience.Audience(ctx, who.teamID)
	if err != nil {
		return nil, err
	}
	return auth.Narrow(auth.NewUserPrincipal(u), team), nil
}
