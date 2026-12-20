package keycloak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the credential itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	ReadGroups  []string `json:"read_groups,omitempty" label:"Groups tools may read" description:"IDs of the groups whose members tools may list, as the group's page in the admin console shows them. Empty allows none."`
	WriteGroups []string `json:"write_groups,omitempty" label:"Groups tools may change" description:"IDs of the groups tools may add people to and remove people from. They can be read too. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range append(slices.Clone(c.ReadGroups), c.WriteGroups...) {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("tools: %q is not a Keycloak group ID", id)
		}
	}
	return nil
}

func (c *ToolsConfig) readable(groupID string) bool {
	return slices.Contains(c.ReadGroups, groupID) || slices.Contains(c.WriteGroups, groupID)
}

func (c *ToolsConfig) writable(groupID string) bool {
	return slices.Contains(c.WriteGroups, groupID)
}

// kindGroup is the target kind of every tool, for policy to scope tools by what they touch.
const kindGroup pluginsdk.TargetKind = "keycloak/group"

// Tool names.
const (
	toolListMembers  = "list_group_members"
	toolAddMember    = "add_group_member"
	toolRemoveMember = "remove_group_member"
)

const (
	idChars          = `[A-Za-z0-9][A-Za-z0-9-]{0,63}`
	defaultListLimit = 50
	maxListLimit     = 500
	// maxUserGroups bounds the groups read to tell whether one user is in one group.
	maxUserGroups = 5000
)

var (
	groupIDParam = pluginsdk.ToolParam{
		Name: "group_id", Description: "Keycloak group ID, such as 3f0c2d4e-9b1a-4c3e-8f5d-2a7b6c1d0e9f", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idChars,
	}
	userParam = pluginsdk.ToolParam{
		Name: "user", Description: "The user's Keycloak ID or username", Type: pluginsdk.ParamString, Required: true, MaxLength: 255, Pattern: `[A-Za-z0-9][A-Za-z0-9._%+@'-]{0,254}`,
	}
	// uuidPattern tells a user ID from a username.
	uuidPattern = idPattern
)

// ToolSpecs is the plugin's tool manifest: one read that lists a group's members and a reversible pair that adds a person to a group and removes them, each only on groups the runner allows. No tool creates, renames or deletes a group, changes a user or assigns a role.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddMember,
			Version:     1,
			Title:       "Add a person to a group",
			Description: "Adds a user to an allowed Keycloak group, which gives them every role assigned to the group and its parent groups. Undone by removing them again.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Params:      []pluginsdk.ToolParam{groupIDParam, userParam},
			// Bounded: one person in one group the runner chose, and remove_group_member takes it back.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveMember,
		},
		{
			Name:          toolRemoveMember,
			Version:       1,
			Title:         "Remove a person from a group",
			Description:   "Removes a user from an allowed Keycloak group, which takes away the roles the group gives them. A group synced from a directory can add them back. Undone by adding them again.",
			Targets:       []pluginsdk.TargetKind{kindGroup},
			Params:        []pluginsdk.ToolParam{groupIDParam, userParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddMember,
		},
		{
			Name:        toolListMembers,
			Version:     1,
			Title:       "List a group's members",
			Description: "Returns the enabled direct members of an allowed Keycloak group by ID, username, email and display name, sorted by username, at most limit of them. Names are text people can edit.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Params: []pluginsdk.ToolParam{
				groupIDParam,
				{Name: "limit", Description: "Most members to return. Defaults to 50", Type: pluginsdk.ParamInt, Min: 1, Max: maxListLimit},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.newEngine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a group the runner's config does not let tools read or change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as adding someone who is already a member.
	ErrState = errors.New("not in a state that allows this")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusBadRequest, http.StatusConflict:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// engine plans and executes the plugin's tools.
type engine struct {
	a      *api
	config *Config
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces. Keycloak's admin events record the client that made a change, and the user agent travels in the server's access log, so the task run that made one can be traced.
	a, err := newAPI(ctx, config, s.transport, "marmot-plugin-keycloak/tools (origin "+req.Origin+")")
	if err != nil {
		return nil, err
	}
	return &engine{a: a, config: config}, nil
}

// personOut is how a person appears in a tool's answer: no attribute beyond username, email and display name.
type personOut struct {
	ID          string `json:"id"`
	Username    string `json:"username,omitempty"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Enabled     bool   `json:"enabled"`
}

func personOf(p *person) personOut {
	return personOut{ID: p.ID, Username: oneLine(p.Username), Email: p.email(), DisplayName: p.displayName(), Enabled: p.Enabled}
}

// membership is the state a write is planned against.
type membership struct {
	Realm   string
	GroupID string
	Path    string
	User    personOut
	Member  bool
}

func (m *membership) precondition() string {
	h := sha256.New()
	for _, part := range []string{m.Realm, m.GroupID, m.Path, m.User.ID, fmt.Sprint(m.User.Enabled), fmt.Sprint(m.Member)} {
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// findGroup reads a group from the first configured realm that has it; group IDs are unique across a server.
func (e *engine) findGroup(ctx context.Context, id string) (string, *groupRep, error) {
	for _, realm := range e.config.Realms {
		var g groupRep
		err := e.a.getJSON(ctx, "reading Keycloak group "+id, realm, nil, &g, "groups", id)
		if statusOf(err) == http.StatusNotFound {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if g.ID != id {
			return "", nil, fmt.Errorf("reading Keycloak group %s: Keycloak sent another group", id)
		}
		return realm, &g, nil
	}
	return "", nil, &apiError{op: "reading Keycloak group " + id + " in the configured realms", status: http.StatusNotFound}
}

// getUser reads a user by ID, or by exact username.
func (e *engine) getUser(ctx context.Context, realm, user string) (*person, error) {
	op := "reading Keycloak user " + user
	if uuidPattern.MatchString(user) && strings.Count(user, "-") == 4 {
		var p person
		err := e.a.getJSON(ctx, op, realm, url.Values{"userProfileMetadata": {"false"}}, &p, "users", user)
		if err == nil && p.ID != "" {
			return &p, nil
		}
		if statusOf(err) != http.StatusNotFound {
			if err == nil {
				err = fmt.Errorf("%s: Keycloak sent no ID", op)
			}
			return nil, err
		}
	}
	var found []person
	q := url.Values{"username": {user}, "exact": {"true"}, "briefRepresentation": {"true"}, "max": {"2"}}
	if err := e.a.getJSON(ctx, op, realm, q, &found, "users"); err != nil {
		return nil, err
	}
	for i := range found {
		if strings.EqualFold(found[i].Username, user) && found[i].ID != "" {
			return &found[i], nil
		}
	}
	return nil, &apiError{op: op, status: http.StatusNotFound}
}

// isMember reads the user's groups, a short list where the group's members could be many.
func (e *engine) isMember(ctx context.Context, realm, userID, groupID string) (bool, error) {
	op := "listing the groups of Keycloak user " + userID
	in := false
	read := 0
	err := pages(op, func(first, max int) (int, error) {
		var page []struct {
			ID string `json:"id"`
		}
		q := url.Values{"briefRepresentation": {"true"}, "first": {itoa(first)}, "max": {itoa(max)}}
		if err := e.a.getJSON(ctx, op, realm, q, &page, "users", userID, "groups"); err != nil {
			return 0, err
		}
		for _, g := range page {
			if g.ID == groupID {
				in = true
			}
		}
		read += len(page)
		if in || read >= maxUserGroups {
			return 0, nil
		}
		return len(page), nil
	})
	if err == nil && !in && read >= maxUserGroups {
		return false, fmt.Errorf("%s: the user is in more than %d groups", op, maxUserGroups)
	}
	return in, err
}

// state reads the group, the user and whether one is in the other.
func (e *engine) state(ctx context.Context, groupID, user string) (*membership, error) {
	if !e.config.Tools.writable(groupID) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.write_groups", groupID, ErrOutOfScope)
	}
	realm, g, err := e.findGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	u, err := e.getUser(ctx, realm, user)
	if err != nil {
		return nil, err
	}
	in, err := e.isMember(ctx, realm, u.ID, groupID)
	if err != nil {
		return nil, err
	}
	return &membership{Realm: realm, GroupID: g.ID, Path: oneLine(g.Path), User: personOf(u), Member: in}, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	st      *membership
	add     bool
	summary string
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	groupID, user := req.StringParam("group_id"), req.StringParam("user")
	st, err := e.state(ctx, groupID, user)
	if err != nil {
		return nil, err
	}
	p := &prepared{st: st, add: req.Tool == toolAddMember}
	who := st.User.DisplayName
	if st.User.Email != "" {
		who += " (" + st.User.Email + ")"
	}
	who = strings.TrimSpace(who)
	if p.add {
		if !st.User.Enabled {
			return nil, fmt.Errorf("user %s is disabled: %w", st.User.ID, ErrState)
		}
		if st.Member {
			return nil, fmt.Errorf("user %s is already a member of %s, so there is nothing to add: %w", st.User.ID, groupID, ErrState)
		}
		p.summary = fmt.Sprintf("Add %s to the Keycloak group %s", who, st.Path)
		return p, nil
	}
	if !st.Member {
		return nil, fmt.Errorf("user %s is not a direct member of %s, so there is nothing to remove: %w", st.User.ID, groupID, ErrState)
	}
	p.summary = fmt.Sprintf("Remove %s from the Keycloak group %s", who, st.Path)
	return p, nil
}

type memberState struct {
	Member bool `json:"member"`
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target:       target(p.st),
		TargetKind:   kindGroup,
		Summary:      p.summary,
		Before:       mustJSON(memberState{p.st.Member}),
		After:        mustJSON(memberState{!p.st.Member}),
		Diff:         fmt.Sprintf("member: %t -> %t", p.st.Member, !p.st.Member),
		Precondition: p.st.precondition(),
	}, nil
}

func target(st *membership) string {
	return "group/" + st.GroupID + "/user/" + st.User.ID
}

// Execute runs a read, or a write only if the group and user are still in the state its plan saw. Keycloak has no conditional writes, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return e.listMembers(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if now := p.st.precondition(); now != req.Precondition {
		return nil, fmt.Errorf("%s %w", target(p.st), ErrStale)
	}
	undo := toolAddMember
	if p.add {
		err = e.a.kc.AddUserToGroup(ctx, e.a.token, p.st.Realm, p.st.User.ID, p.st.GroupID)
		undo = toolRemoveMember
	} else {
		err = e.a.kc.DeleteUserFromGroup(ctx, e.a.token, p.st.Realm, p.st.User.ID, p.st.GroupID)
	}
	if err != nil {
		return nil, wrap("changing the members of Keycloak group "+p.st.GroupID, err)
	}
	return &pluginsdk.ToolResult{
		Target:     target(p.st),
		TargetKind: kindGroup,
		Summary:    p.summary,
		Before:     mustJSON(memberState{p.st.Member}),
		After:      mustJSON(memberState{!p.st.Member}),
		Undo:       &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"group_id": p.st.GroupID, "user": p.st.User.ID}},
	}, nil
}

type membersOut struct {
	GroupID   string      `json:"group_id"`
	Path      string      `json:"path"`
	Realm     string      `json:"realm"`
	Members   []personOut `json:"members"`
	Truncated bool        `json:"truncated,omitempty"`
}

func (e *engine) listMembers(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	groupID := req.StringParam("group_id")
	if !e.config.Tools.readable(groupID) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.read_groups", groupID, ErrOutOfScope)
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	realm, g, err := e.findGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	members, err := e.a.listMembers(ctx, realm, groupID, int(limit))
	if err != nil {
		return nil, err
	}
	out := membersOut{GroupID: g.ID, Path: oneLine(g.Path), Realm: realm, Members: []personOut{}}
	for i := range members {
		out.Members = append(out.Members, personOf(&members[i]))
	}
	slices.SortFunc(out.Members, func(a, b personOut) int { return strings.Compare(a.Username+a.ID, b.Username+b.ID) })
	if len(out.Members) > int(limit) {
		out.Members = out.Members[:limit]
		out.Truncated = true
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     "group/" + g.ID,
		TargetKind: kindGroup,
		Summary:    fmt.Sprintf("%d members of the Keycloak group %s", len(out.Members), out.Path),
		Output:     raw,
		Untrusted:  true,
	}, nil
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
