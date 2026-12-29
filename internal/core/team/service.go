package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/plugin-sdk/mrn"
	"regexp"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/taglist"
	"github.com/marmotdata/marmot/pkg/config"
)

type Team struct {
	// MRN is mrn://team/<slug>, derived from the name.
	MRN           string                 `json:"mrn,omitempty"`
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Description   string                 `json:"description"`
	Metadata      map[string]interface{} `json:"metadata,omitempty"`
	Tags          []string               `json:"tags,omitempty"`
	CreatedViaSSO bool                   `json:"created_via_sso"`
	SSOProvider   *string                `json:"sso_provider,omitempty"`
	CreatedBy     *string                `json:"created_by,omitempty"`
	CreatedAt     time.Time              `json:"created_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
} // @name Team

type TeamMember struct {
	ID          string    `json:"id"`
	TeamID      string    `json:"team_id"`
	UserID      string    `json:"user_id"`
	Role        string    `json:"role"`
	Source      string    `json:"source"`
	SSOProvider *string   `json:"sso_provider,omitempty"`
	JoinedAt    time.Time `json:"joined_at"`
}

type TeamMemberWithUser struct {
	TeamMember
	Username       string  `json:"username"`
	Name           string  `json:"name"`
	Email          *string `json:"email,omitempty"`
	ProfilePicture *string `json:"profile_picture,omitempty"`
	// Closed is whether their account is closed.
	Closed bool `json:"-"`
} // @name TeamMemberWithUser

type SSOTeamMapping struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	SSOGroupName string `json:"sso_group_name"`
	// TeamID is empty when the mapping only gives a role.
	TeamID   string  `json:"team_id"`
	TeamName *string `json:"team_name,omitempty"`
	// RoleID is the Marmot role members of the group get, replacing the default role at every sign-in.
	RoleID     *string   `json:"role_id,omitempty"`
	RoleName   *string   `json:"role_name,omitempty"`
	MemberRole string    `json:"member_role"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
} // @name SSOTeamMapping

// GroupMappingInput is what a single sign-on group gives its members: a team, a role or both.
type GroupMappingInput struct {
	Provider     string
	SSOGroupName string
	TeamID       string
	RoleID       string
	MemberRole   string
}

// SSOGroupRef names an identity provider group that feeds a team.
type SSOGroupRef struct {
	Provider     string `json:"provider"`
	SSOGroupName string `json:"sso_group_name"`
	// RoleName is the Marmot role the same mapping gives, if any.
	RoleName *string `json:"role_name,omitempty"`
} // @name SSOGroupRef

// TeamSummary is a team with the counts the team list and team page show.
type TeamSummary struct {
	Team
	MemberCount  int           `json:"member_count"`
	AssetCount   int           `json:"asset_count"`
	WebhookCount int           `json:"webhook_count"`
	SSOGroups    []SSOGroupRef `json:"sso_groups"`
} // @name TeamSummary

// MarshalJSON writes the team's fields and the counts beside each other. Without it the team's own MarshalJSON stands in for the whole summary and leaves the counts out.
func (v TeamSummary) MarshalJSON() ([]byte, error) {
	type plain Team
	p := plain(v.Team)
	p.MRN = mrn.Team(v.Name).String()
	return json.Marshal(struct {
		plain
		MemberCount  int           `json:"member_count"`
		AssetCount   int           `json:"asset_count"`
		WebhookCount int           `json:"webhook_count"`
		SSOGroups    []SSOGroupRef `json:"sso_groups"`
	}{p, v.MemberCount, v.AssetCount, v.WebhookCount, v.SSOGroups})
}

type AssetOwner struct {
	AssetID   string    `json:"asset_id"`
	UserID    *string   `json:"user_id,omitempty"`
	TeamID    *string   `json:"team_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type Owner struct {
	Type           string  `json:"type"`
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Username       *string `json:"username,omitempty"`
	Email          *string `json:"email,omitempty"`
	ProfilePicture *string `json:"profile_picture,omitempty"`
	// Closed is whether the account of a person who owns something is closed.
	Closed bool `json:"-"`
} // @name TeamOwner

const (
	RoleOwner  = "owner"
	RoleMember = "member"

	SourceManual = "manual"
	SourceSSO    = "sso"

	OwnerTypeUser = "user"
	OwnerTypeTeam = "team"
)

// MembershipNotifier is notified when team membership changes.
type MembershipNotifier interface {
	OnMemberAdded(ctx context.Context, teamID, teamName, userID, role string)
}

// SearchObserver is notified when teams change.
type SearchObserver interface {
	OnEntityChanged(ctx context.Context, entityType, entityID string)
	OnEntityDeleted(ctx context.Context, entityType, entityID string)
}

type Service struct {
	repo               Repository
	membershipNotifier MembershipNotifier
	searchObserver     SearchObserver
	ownersChanged      func(ctx context.Context, assetID string)
}

func NewService(repo Repository) *Service {
	return &Service{repo: repo}
}

// SetMembershipNotifier sets the notifier for membership changes.
func (s *Service) SetMembershipNotifier(notifier MembershipNotifier) {
	s.membershipNotifier = notifier
}

// SetSearchObserver registers an observer for search index sync.
func (s *Service) SetSearchObserver(observer SearchObserver) {
	s.searchObserver = observer
}

// OnAssetOwnersChanged registers what is told of an asset that gained or lost an owner, once that is saved. Call it before anything can change one.
func (s *Service) OnAssetOwnersChanged(tell func(ctx context.Context, assetID string)) {
	s.ownersChanged = tell
}

func (s *Service) CreateTeam(ctx context.Context, name, description string, createdBy *string) (*Team, error) {
	team := &Team{
		Name:          name,
		Description:   description,
		CreatedViaSSO: false,
		CreatedBy:     createdBy,
	}

	if err := s.repo.CreateTeam(ctx, team); err != nil {
		return nil, err
	}

	if s.searchObserver != nil {
		s.searchObserver.OnEntityChanged(ctx, "team", team.ID)
	}

	return team, nil
}

func (s *Service) GetTeam(ctx context.Context, id string) (*Team, error) {
	return s.repo.GetTeam(ctx, id)
}

func (s *Service) GetTeamByName(ctx context.Context, name string) (*Team, error) {
	return s.repo.GetTeamByName(ctx, name)
}

func (s *Service) TeamsNamed(ctx context.Context, name string) ([]*Team, error) {
	return s.repo.TeamsNamed(ctx, name)
}

func (s *Service) ClosedAmong(ctx context.Context, names []string) ownership.Accounts {
	return s.repo.ClosedAmong(ctx, names)
}

func (s *Service) FindSimilarTeamNames(ctx context.Context, searchTerm string, limit int) ([]string, error) {
	return s.repo.FindSimilarTeamNames(ctx, searchTerm, limit)
}

func (s *Service) UpdateTeam(ctx context.Context, id, name, description string) error {
	if err := s.repo.UpdateTeam(ctx, id, name, description); err != nil {
		return err
	}
	if s.searchObserver != nil {
		s.searchObserver.OnEntityChanged(ctx, "team", id)
	}
	return nil
}

func (s *Service) UpdateTeamFields(ctx context.Context, id string, name, description *string, metadata map[string]interface{}, tags []string) error {
	if err := s.repo.UpdateTeamFields(ctx, id, name, description, metadata, taglist.Clean(tags)); err != nil {
		return err
	}
	if s.searchObserver != nil {
		s.searchObserver.OnEntityChanged(ctx, "team", id)
	}
	return nil
}

func (s *Service) DeleteTeam(ctx context.Context, id string) error {
	if err := s.repo.DeleteTeam(ctx, id); err != nil {
		return err
	}
	if s.searchObserver != nil {
		s.searchObserver.OnEntityDeleted(ctx, "team", id)
	}
	return nil
}

func (s *Service) ListTeams(ctx context.Context, limit, offset int) ([]*Team, int, error) {
	return s.repo.ListTeams(ctx, limit, offset)
}

func (s *Service) AddMember(ctx context.Context, teamID, userID, role string) error {
	team, err := s.repo.GetTeam(ctx, teamID)
	if err != nil {
		return err
	}

	if team.CreatedViaSSO {
		return ErrCannotEditSSOTeam
	}

	if err := s.repo.AddMember(ctx, &TeamMember{
		TeamID: teamID,
		UserID: userID,
		Role:   role,
		Source: SourceManual,
	}); err != nil {
		return err
	}

	if s.membershipNotifier != nil {
		s.membershipNotifier.OnMemberAdded(ctx, teamID, team.Name, userID, role)
	}

	return nil
}

func (s *Service) RemoveMember(ctx context.Context, teamID, userID string) error {
	member, err := s.repo.GetMember(ctx, teamID, userID)
	if err != nil {
		return err
	}

	if member.Source == SourceSSO {
		return errors.New("cannot remove SSO-managed member")
	}

	return s.repo.RemoveMember(ctx, teamID, userID)
}

func (s *Service) UpdateMemberRole(ctx context.Context, teamID, userID, role string) error {
	member, err := s.repo.GetMember(ctx, teamID, userID)
	if err != nil {
		return err
	}

	if member.Source == SourceSSO {
		return errors.New("cannot update SSO-managed member role")
	}

	return s.repo.UpdateMemberRole(ctx, teamID, userID, role)
}

func (s *Service) ListMembers(ctx context.Context, teamID string) ([]*TeamMemberWithUser, error) {
	return s.repo.ListMembers(ctx, teamID)
}

func (s *Service) GetMember(ctx context.Context, teamID, userID string) (*TeamMember, error) {
	return s.repo.GetMember(ctx, teamID, userID)
}

func (s *Service) ListUserTeams(ctx context.Context, userID string) ([]*Team, error) {
	return s.repo.ListUserTeams(ctx, userID)
}

func (s *Service) ConvertMemberToManual(ctx context.Context, teamID, userID string) error {
	return s.repo.ConvertMemberToManual(ctx, teamID, userID)
}

func (s *Service) CreateSSOMapping(ctx context.Context, provider, ssoGroupName, teamID, memberRole string) (*SSOTeamMapping, error) {
	mapping := &SSOTeamMapping{
		Provider:     provider,
		SSOGroupName: ssoGroupName,
		TeamID:       teamID,
		MemberRole:   memberRole,
	}

	if err := s.repo.CreateSSOMapping(ctx, mapping); err != nil {
		return nil, err
	}

	return mapping, nil
}

func (s *Service) GetSSOMapping(ctx context.Context, id string) (*SSOTeamMapping, error) {
	return s.repo.GetSSOMapping(ctx, id)
}

func (s *Service) UpdateSSOMapping(ctx context.Context, id, teamID, memberRole string) error {
	return s.repo.UpdateSSOMapping(ctx, id, teamID, memberRole)
}

func (s *Service) DeleteSSOMapping(ctx context.Context, id string) error {
	return s.repo.DeleteSSOMapping(ctx, id)
}

func (s *Service) ListSSOMappings(ctx context.Context, provider string) ([]*SSOTeamMapping, error) {
	return s.repo.ListSSOMappings(ctx, provider)
}

// ErrEmptyGroupMapping is returned for a mapping that would give neither a team nor a role.
var ErrEmptyGroupMapping = errors.New("a group mapping needs a team, a role or both")

func normaliseGroupMapping(in *GroupMappingInput) error {
	if in.TeamID == "" && in.RoleID == "" {
		return ErrEmptyGroupMapping
	}
	if in.MemberRole == "" {
		in.MemberRole = RoleMember
	}
	if in.MemberRole != RoleOwner && in.MemberRole != RoleMember {
		return fmt.Errorf("invalid member role %q", in.MemberRole)
	}
	return nil
}

// CreateGroupMapping maps a single sign-on group to a team, a role or both.
func (s *Service) CreateGroupMapping(ctx context.Context, in GroupMappingInput) (*SSOTeamMapping, error) {
	if err := normaliseGroupMapping(&in); err != nil {
		return nil, err
	}
	mapping := &SSOTeamMapping{
		Provider:     in.Provider,
		SSOGroupName: in.SSOGroupName,
		TeamID:       in.TeamID,
		MemberRole:   in.MemberRole,
	}
	if in.RoleID != "" {
		mapping.RoleID = &in.RoleID
	}
	if err := s.repo.CreateSSOMapping(ctx, mapping); err != nil {
		return nil, err
	}
	return s.repo.GetSSOMapping(ctx, mapping.ID)
}

// UpdateGroupMapping changes what a mapped group gives; the provider and group stay as they were.
func (s *Service) UpdateGroupMapping(ctx context.Context, id string, in GroupMappingInput) (*SSOTeamMapping, error) {
	if err := normaliseGroupMapping(&in); err != nil {
		return nil, err
	}
	if err := s.repo.UpdateGroupMapping(ctx, id, in.TeamID, in.RoleID, in.MemberRole); err != nil {
		return nil, err
	}
	return s.repo.GetSSOMapping(ctx, id)
}

// RoleNamesForGroups returns the roles a member's groups map to, so sign-in can give them in place of the default role.
func (s *Service) RoleNamesForGroups(ctx context.Context, provider string, groups []string) ([]string, error) {
	if len(groups) == 0 {
		return nil, nil
	}
	mappings, err := s.repo.GetMappingsForGroups(ctx, provider, groups)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var names []string
	for _, m := range mappings {
		if m.RoleName != nil && !seen[*m.RoleName] {
			seen[*m.RoleName] = true
			names = append(names, *m.RoleName)
		}
	}
	return names, nil
}

// ListTeamSummaries lists a page of teams with their counts and the groups that feed them.
func (s *Service) ListTeamSummaries(ctx context.Context, limit, offset int) ([]*TeamSummary, int, error) {
	teams, total, err := s.repo.ListTeams(ctx, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	sums, err := s.repo.SummariseTeams(ctx, teams)
	if err != nil {
		return nil, 0, err
	}
	return sums, total, nil
}

// GetTeamSummary returns one team with its counts and the groups that feed it.
func (s *Service) GetTeamSummary(ctx context.Context, id string) (*TeamSummary, error) {
	t, err := s.repo.GetTeam(ctx, id)
	if err != nil {
		return nil, err
	}
	sums, err := s.repo.SummariseTeams(ctx, []*Team{t})
	if err != nil {
		return nil, err
	}
	return sums[0], nil
}

// AddDefaultMember adds a new member to the team new members start in. The membership is manual rather than single sign-on, so a later sign-in that does not list a matching group leaves it alone.
func (s *Service) AddDefaultMember(ctx context.Context, teamID, userID string) error {
	err := s.repo.AddMember(ctx, &TeamMember{TeamID: teamID, UserID: userID, Role: RoleMember, Source: SourceManual})
	if errors.Is(err, ErrMemberAlreadyExists) {
		return nil
	}
	return err
}

// matchesGroupFilter checks if a group name matches the configured filter
func matchesGroupFilter(groupName string, filter config.TeamGroupFilter) bool {
	switch filter.Mode {
	case "none", "":
		return true
	case "prefix":
		return strings.HasPrefix(groupName, filter.Pattern)
	case "regex":
		if filter.Pattern == "" {
			return true
		}
		matched, err := regexp.MatchString(filter.Pattern, groupName)
		if err != nil {
			return false
		}
		return matched
	case "allowlist":
		if filter.Pattern == "" {
			return true
		}
		allowedGroups := strings.Split(filter.Pattern, ",")
		for _, allowed := range allowedGroups {
			if strings.TrimSpace(allowed) == groupName {
				return true
			}
		}
		return false
	case "denylist":
		if filter.Pattern == "" {
			return true
		}
		deniedGroups := strings.Split(filter.Pattern, ",")
		for _, denied := range deniedGroups {
			if strings.TrimSpace(denied) == groupName {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func getTeamNameForGroup(groupName string, stripPrefix string) string {
	if stripPrefix != "" && strings.HasPrefix(groupName, stripPrefix) {
		return strings.TrimPrefix(groupName, stripPrefix)
	}
	return groupName
}

func (s *Service) SyncUserTeamsFromSSO(ctx context.Context, userID, provider string, ssoGroups []string, syncConfig config.TeamSyncConfig) error {
	if len(ssoGroups) == 0 {
		return nil
	}

	all, err := s.repo.GetMappingsForGroups(ctx, provider, ssoGroups)
	if err != nil {
		return fmt.Errorf("failed to get mappings: %w", err)
	}

	// A group mapped to a role only is still mapped, so team sync does not invent a team for it, but it gives no membership.
	mappedGroups := make(map[string]*SSOTeamMapping)
	mappings := make([]*SSOTeamMapping, 0, len(all))
	for _, mapping := range all {
		mappedGroups[mapping.SSOGroupName] = mapping
		if mapping.TeamID != "" {
			mappings = append(mappings, mapping)
		}
	}

	if syncConfig.Enabled {
		for _, groupName := range ssoGroups {
			if _, exists := mappedGroups[groupName]; exists {
				continue
			}

			if !matchesGroupFilter(groupName, syncConfig.Group.Filter) {
				continue
			}

			teamName := getTeamNameForGroup(groupName, syncConfig.StripPrefix)

			existingTeam, err := s.repo.GetTeamByName(ctx, teamName)
			if err != nil && !errors.Is(err, ErrTeamNotFound) {
				return fmt.Errorf("failed to check for existing team: %w", err)
			}

			var teamID string
			if existingTeam != nil {
				teamID = existingTeam.ID
			} else {
				team, err := s.CreateTeamViaSSO(ctx, provider, teamName)
				if err != nil {
					return fmt.Errorf("failed to create team via SSO: %w", err)
				}
				teamID = team.ID
			}

			mapping, err := s.CreateSSOMapping(ctx, provider, groupName, teamID, RoleMember)
			if err != nil {
				return fmt.Errorf("failed to create SSO mapping: %w", err)
			}

			mappings = append(mappings, mapping)
			mappedGroups[groupName] = mapping
		}
	}

	userTeams, err := s.repo.ListUserTeams(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to list user teams: %w", err)
	}

	currentTeamMap := make(map[string]*Team)
	for _, team := range userTeams {
		currentTeamMap[team.ID] = team
	}

	for _, mapping := range mappings {
		member, err := s.repo.GetMember(ctx, mapping.TeamID, userID)

		if err != nil && !errors.Is(err, ErrMemberNotFound) {
			return fmt.Errorf("failed to get member: %w", err)
		}

		if member == nil {
			if err := s.repo.AddMember(ctx, &TeamMember{
				TeamID:      mapping.TeamID,
				UserID:      userID,
				Role:        mapping.MemberRole,
				Source:      SourceSSO,
				SSOProvider: &provider,
			}); err != nil && !errors.Is(err, ErrMemberAlreadyExists) {
				return fmt.Errorf("failed to add member: %w", err)
			}
		} else if member.Source == SourceSSO && member.Role != mapping.MemberRole {
			if err := s.repo.UpdateMemberRole(ctx, mapping.TeamID, userID, mapping.MemberRole); err != nil {
				return fmt.Errorf("failed to update member role: %w", err)
			}
		}
	}

	mappedTeamIDs := make(map[string]bool)
	for _, mapping := range mappings {
		mappedTeamIDs[mapping.TeamID] = true
	}

	for teamID := range currentTeamMap {
		if !mappedTeamIDs[teamID] {
			member, err := s.repo.GetMember(ctx, teamID, userID)
			if err != nil {
				continue
			}

			if member.Source == SourceSSO && member.SSOProvider != nil && *member.SSOProvider == provider {
				if err := s.repo.RemoveMember(ctx, teamID, userID); err != nil {
					return fmt.Errorf("failed to remove member: %w", err)
				}
			}
		}
	}

	return nil
}

func (s *Service) CreateTeamViaSSO(ctx context.Context, provider, groupName string) (*Team, error) {
	team := &Team{
		Name:          groupName,
		Description:   fmt.Sprintf("Auto-created from SSO provider: %s", provider),
		CreatedViaSSO: true,
		SSOProvider:   &provider,
	}

	if err := s.repo.CreateTeam(ctx, team); err != nil {
		return nil, err
	}

	return team, nil
}

func (s *Service) AddAssetOwner(ctx context.Context, assetID, ownerType, ownerID string) error {
	if ownerType != OwnerTypeUser && ownerType != OwnerTypeTeam {
		return errors.New("invalid owner type")
	}

	if ownerType == OwnerTypeTeam {
		if exists, err := s.repo.TeamExists(ctx, ownerID); err != nil {
			return err
		} else if !exists {
			return ErrTeamNotFound
		}
	}

	added, err := s.repo.AddAssetOwner(ctx, assetID, ownerType, ownerID)
	if err == nil && added && s.ownersChanged != nil {
		s.ownersChanged(ctx, assetID)
	}
	return err
}

func (s *Service) RemoveAssetOwner(ctx context.Context, assetID, ownerType, ownerID string) error {
	err := s.repo.RemoveAssetOwner(ctx, assetID, ownerType, ownerID)
	if err == nil && s.ownersChanged != nil {
		s.ownersChanged(ctx, assetID)
	}
	return err
}

func (s *Service) ListAssetOwners(ctx context.Context, assetID string) ([]*Owner, error) {
	return s.repo.ListAssetOwners(ctx, assetID)
}

func (s *Service) ListAssetsByOwner(ctx context.Context, ownerType, ownerID string) ([]string, error) {
	return s.repo.ListAssetsByOwner(ctx, ownerType, ownerID)
}

func (s *Service) CanUserAccessAsset(ctx context.Context, userID, assetID string) (bool, error) {
	owners, err := s.repo.ListAssetOwners(ctx, assetID)
	if err != nil {
		return false, err
	}

	for _, owner := range owners {
		if owner.Type == OwnerTypeUser && owner.ID == userID {
			return true, nil
		}

		if owner.Type == OwnerTypeTeam {
			isMember, err := s.repo.IsUserInTeam(ctx, userID, owner.ID)
			if err != nil {
				return false, err
			}
			if isMember {
				return true, nil
			}
		}
	}

	return false, nil
}

func (s *Service) SearchOwners(ctx context.Context, query string, limit int) ([]*Owner, error) {
	return s.repo.SearchOwners(ctx, query, limit)
}

// MarshalJSON adds the team's MRN, which follows its name, to every response that carries one.
func (v Team) MarshalJSON() ([]byte, error) {
	type plain Team
	p := plain(v)
	p.MRN = mrn.Team(v.Name).String()
	return json.Marshal(p)
}
