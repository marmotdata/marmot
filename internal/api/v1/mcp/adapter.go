package mcp

import (
	"context"

	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/mcp"
)

// teamServiceAdapter adapts team.Service to mcp.TeamService
type teamServiceAdapter struct {
	teamService *team.Service
}

func toMCPTeam(t *team.Team) *mcp.Team {
	return &mcp.Team{
		ID:          t.ID,
		Name:        t.Name,
		Description: t.Description,
		Tags:        t.Tags,
	}
}

func (a *teamServiceAdapter) GetTeam(ctx context.Context, id string) (*mcp.Team, error) {
	t, err := a.teamService.GetTeam(ctx, id)
	if err != nil {
		return nil, err
	}
	return toMCPTeam(t), nil
}

func (a *teamServiceAdapter) GetTeamByName(ctx context.Context, name string) (*mcp.Team, error) {
	t, err := a.teamService.GetTeamByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return toMCPTeam(t), nil
}

func (a *teamServiceAdapter) ListTeams(ctx context.Context, limit, offset int) ([]*mcp.Team, int, error) {
	teams, total, err := a.teamService.ListTeams(ctx, limit, offset)
	if err != nil {
		return nil, 0, err
	}

	mcpTeams := make([]*mcp.Team, len(teams))
	for i, t := range teams {
		mcpTeams[i] = toMCPTeam(t)
	}
	return mcpTeams, total, nil
}

func (a *teamServiceAdapter) ListMembers(ctx context.Context, teamID string) ([]*mcp.TeamMember, error) {
	members, err := a.teamService.ListMembers(ctx, teamID)
	if err != nil {
		return nil, err
	}

	mcpMembers := make([]*mcp.TeamMember, len(members))
	for i, m := range members {
		mcpMembers[i] = &mcp.TeamMember{
			UserID:   m.UserID,
			Username: m.Username,
			Name:     m.Name,
			Email:    m.Email,
			Role:     m.Role,
			Closed:   m.Closed,
		}
	}
	return mcpMembers, nil
}

func (a *teamServiceAdapter) ListUserTeams(ctx context.Context, userID string) ([]*mcp.Team, error) {
	teams, err := a.teamService.ListUserTeams(ctx, userID)
	if err != nil {
		return nil, err
	}

	mcpTeams := make([]*mcp.Team, len(teams))
	for i, t := range teams {
		mcpTeams[i] = toMCPTeam(t)
	}
	return mcpTeams, nil
}

func (a *teamServiceAdapter) TeamsNamed(ctx context.Context, name string) ([]*mcp.Team, error) {
	found, err := a.teamService.TeamsNamed(ctx, name)
	if err != nil {
		return nil, err
	}
	out := make([]*mcp.Team, len(found))
	for i, t := range found {
		out[i] = toMCPTeam(t)
	}
	return out, nil
}

func (a *teamServiceAdapter) ClosedAmong(ctx context.Context, names []string) ownership.Accounts {
	return a.teamService.ClosedAmong(ctx, names)
}

func (a *teamServiceAdapter) FindSimilarTeamNames(ctx context.Context, searchTerm string, limit int) ([]string, error) {
	return a.teamService.FindSimilarTeamNames(ctx, searchTerm, limit)
}

func (a *teamServiceAdapter) ListAssetOwners(ctx context.Context, assetID string) ([]mcp.Owner, error) {
	owners, err := a.teamService.ListAssetOwners(ctx, assetID)
	if err != nil {
		return nil, err
	}

	mcpOwners := make([]mcp.Owner, len(owners))
	for i, owner := range owners {
		mcpOwners[i] = mcp.Owner{
			Type:   owner.Type,
			ID:     owner.ID,
			Name:   owner.Name,
			Email:  owner.Email,
			Closed: owner.Closed,
		}
	}
	return mcpOwners, nil
}

func (a *teamServiceAdapter) OwnersNamed(ctx context.Context, names []string) (map[string]mcp.Owner, error) {
	owners, err := a.teamService.OwnersNamed(ctx, names)
	if err != nil {
		return nil, err
	}
	out := make(map[string]mcp.Owner, len(owners))
	for name, owner := range owners {
		out[name] = mcp.Owner{Type: owner.Type, ID: owner.ID, Name: owner.Name, Closed: owner.Closed}
	}
	return out, nil
}

func (a *teamServiceAdapter) AddAssetOwner(ctx context.Context, assetID, ownerType, ownerID string) error {
	return a.teamService.AddAssetOwner(ctx, assetID, ownerType, ownerID)
}

func (a *teamServiceAdapter) RemoveAssetOwner(ctx context.Context, assetID, ownerType, ownerID string) error {
	return a.teamService.RemoveAssetOwner(ctx, assetID, ownerType, ownerID)
}
