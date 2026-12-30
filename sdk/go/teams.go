package marmot

import (
	"context"

	apiclient "github.com/marmotdata/marmot/sdk/go/internal/gen/client"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/teams"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// Team is a single team.
type Team = models.Team

// TeamSummary is a team with its asset, member and webhook counts and SSO group mappings, as returned by TeamsService.Get.
type TeamSummary = models.TeamSummary

// TeamList is a paginated set of teams.
type TeamList = models.ListTeamsResponse

// TeamMembers is the response from TeamsService.Members.
type TeamMembers = models.ListMembersResponse

// TeamsListOptions paginates TeamsService.List.
type TeamsListOptions struct {
	Limit  int64
	Offset int64
}

// CreateTeamInput is the input for TeamsService.Create.
type CreateTeamInput struct {
	Name        string
	Description string
}

// UpdateTeamInput is the input for TeamsService.Update. Empty text and metadata are left as they are, while empty tags that are not nil clear them; TeamsService.Patch can clear either.
type UpdateTeamInput struct {
	Name        string
	Description string
	Metadata    map[string]any
	Tags        []string
}

// TeamPatch is the input for TeamsService.Patch. A nil field is left as it is; anything else is written, empty values included: new("") clears a text and an empty slice or map clears a list.
type TeamPatch = models.UpdateTeamRequest

// TeamsService lists teams and their members.
type TeamsService struct {
	gen *apiclient.Marmot
}

// List returns paginated teams.
func (s *TeamsService) List(ctx context.Context, opts TeamsListOptions) (*TeamList, error) {
	p := teams.NewGetTeamsParams().WithContext(ctx)
	if opts.Limit > 0 {
		p = p.WithLimit(&opts.Limit)
	}
	if opts.Offset > 0 {
		p = p.WithOffset(&opts.Offset)
	}
	resp, err := s.gen.Teams.GetTeams(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Get fetches a team by ID.
func (s *TeamsService) Get(ctx context.Context, id string) (*TeamSummary, error) {
	p := teams.NewGetTeamsIDParams().WithContext(ctx).WithID(id)
	resp, err := s.gen.Teams.GetTeamsID(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Members returns the members of a team.
func (s *TeamsService) Members(ctx context.Context, id string) (*TeamMembers, error) {
	p := teams.NewGetTeamsIDMembersParams().WithContext(ctx).WithID(id)
	resp, err := s.gen.Teams.GetTeamsIDMembers(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Create creates a new team.
func (s *TeamsService) Create(ctx context.Context, in CreateTeamInput) (*Team, error) {
	body := &models.CreateTeamRequest{
		Name:        in.Name,
		Description: in.Description,
	}
	p := teams.NewPostTeamsParams().WithContext(ctx).WithTeam(body)
	resp, err := s.gen.Teams.PostTeams(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Update modifies an existing team. Empty text and metadata on in are skipped; use Patch to clear them.
func (s *TeamsService) Update(ctx context.Context, id string, in UpdateTeamInput) (*TeamSummary, error) {
	patch := TeamPatch{
		Name:        unlessEmpty(in.Name),
		Description: unlessEmpty(in.Description),
		Tags:        in.Tags,
	}
	if len(in.Metadata) > 0 {
		patch.Metadata = in.Metadata
	}
	return s.Patch(ctx, id, patch)
}

// Patch changes the fields of a team that in sets, and can clear them. The endpoint returns only a status message, so Patch fetches the team again to return its current state.
func (s *TeamsService) Patch(ctx context.Context, id string, in TeamPatch) (*TeamSummary, error) {
	p := teams.NewPutTeamsIDParams().WithContext(ctx).WithID(id).WithTeam(&in)
	if _, err := s.gen.Teams.PutTeamsID(p, nil); err != nil {
		return nil, mapErr(err)
	}
	return s.Get(ctx, id)
}

// Delete removes a team.
func (s *TeamsService) Delete(ctx context.Context, id string) error {
	p := teams.NewDeleteTeamsIDParams().WithContext(ctx).WithID(id)
	_, err := s.gen.Teams.DeleteTeamsID(p, nil)
	return mapErr(err)
}
