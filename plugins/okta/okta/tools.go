package okta

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	oktasdk "github.com/okta/okta-sdk-golang/v6/okta"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the credential itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	ReadGroups  []string `json:"read_groups,omitempty" label:"Groups tools may read" description:"IDs of the groups whose members tools may list, such as 00g1emaKYZTWRYYRRTSK. Empty allows none."`
	WriteGroups []string `json:"write_groups,omitempty" label:"Groups tools may change" description:"IDs of the groups tools may add people to and remove people from. They can be read too. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range append(slices.Clone(c.ReadGroups), c.WriteGroups...) {
		if !groupIDPattern.MatchString(id) {
			return fmt.Errorf("tools: %q is not an Okta group ID", id)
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
const kindGroup pluginsdk.TargetKind = "okta/group"

// Tool names.
const (
	toolListMembers  = "list_group_members"
	toolAddMember    = "add_group_member"
	toolRemoveMember = "remove_group_member"
)

const (
	groupIDChars     = `00g[A-Za-z0-9]{10,30}`
	defaultListLimit = 50
	maxListLimit     = 500
)

var (
	groupIDParam = pluginsdk.ToolParam{
		Name: "group_id", Description: "Okta group ID, such as 00g1emaKYZTWRYYRRTSK", Type: pluginsdk.ParamString, Required: true, MaxLength: 33, Pattern: groupIDChars,
	}
	userParam = pluginsdk.ToolParam{
		Name: "user", Description: "The user's Okta ID, such as 00u1f96ECLNVOKVMUSEA, or sign-in name", Type: pluginsdk.ParamString, Required: true, MaxLength: 100, Pattern: `[A-Za-z0-9][A-Za-z0-9._%+@'-]{0,99}`,
	}
)

// ToolSpecs is the plugin's tool manifest: one read that lists a group's members and a reversible pair that adds a person to a group and removes them, each only on groups the runner allows. No tool creates, renames or deletes a group or changes a user.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddMember,
			Version:     1,
			Title:       "Add a person to a group",
			Description: "Adds a user to an allowed Okta group, which gives them every application and policy assigned to the group. Only groups managed in Okta (OKTA_GROUP) can be changed. Undone by removing them again.",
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
			Description:   "Removes a user from an allowed Okta group, which takes away what the group gives them. A group rule that assigns the group can add them back. Undone by adding them again.",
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
			Description: "Returns the members of an allowed Okta group by ID, work email, display name and status, sorted by email, at most limit of them. Display names are text people can edit.",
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
	e, err := s.newEngine(rawConfig, req)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(rawConfig, req)
	if err != nil {
		return nil, err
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

func (s *Source) newEngine(rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	scopes := []string{scopeGroupsRead}
	if req.Tool != toolListMembers {
		scopes = append(scopes, scopeGroupsManage, scopeUsersRead)
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces. Okta records the user agent of every change in its System Log, so the task run that made one can be traced.
	a, err := newAPI(config, s.transport, "marmot-plugin-okta/tools (origin "+req.Origin+")", scopes)
	if err != nil {
		return nil, err
	}
	return &engine{a: a, config: config}, nil
}

// personOut is how a person appears in a tool's answer: no profile attribute beyond work email and display name.
type personOut struct {
	ID          string `json:"id"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Status      string `json:"status,omitempty"`
}

func personOf(m *member) personOut {
	return personOut{ID: m.ID, Email: m.email(), DisplayName: m.displayName(), Status: m.Status}
}

// membership is the state a write is planned against.
type membership struct {
	Group     string `json:"group"`
	GroupID   string `json:"group_id"`
	GroupType string `json:"group_type"`
	User      personOut
	Member    bool `json:"member"`
}

func (m *membership) precondition() string {
	h := sha256.New()
	for _, part := range []string{m.GroupID, m.GroupType, m.User.ID, m.User.Status, fmt.Sprint(m.Member)} {
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func (e *engine) getGroup(ctx context.Context, id string) (*group, error) {
	var g group
	_, resp, err := e.a.sdk.GroupAPI.GetGroup(ctx, id).Execute()
	if err := decodeBody("reading Okta group "+id, resp, err, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

func (e *engine) getUser(ctx context.Context, user string) (*member, error) {
	var m member
	_, resp, err := e.a.sdk.UserAPI.GetUser(ctx, user).Execute()
	if err := decodeBody("reading Okta user "+user, resp, err, &m); err != nil {
		return nil, err
	}
	if m.ID == "" {
		return nil, fmt.Errorf("reading Okta user %s: Okta sent no ID", user)
	}
	return &m, nil
}

// isMember reads the user's groups, which is one request where listing the group's members could be many.
func (e *engine) isMember(ctx context.Context, userID, groupID string) (bool, error) {
	op := "listing the groups of Okta user " + userID
	_, resp, err := e.a.sdk.UserResourcesAPI.ListUserGroups(ctx, userID).Execute()
	raw, header, err := body(op, resp, err)
	if err != nil {
		return false, err
	}
	if _, more, _ := nextCursor(header); more {
		return false, fmt.Errorf("%s: Okta sent more than one page", op)
	}
	var groups []group
	if err := decodeJSON(raw, &groups); err != nil {
		return false, fmt.Errorf("%s: %w", op, err)
	}
	return slices.ContainsFunc(groups, func(g group) bool { return g.ID == groupID }), nil
}

// state reads the group, the user and whether one is in the other.
func (e *engine) state(ctx context.Context, groupID, user string) (*membership, error) {
	if !e.config.Tools.writable(groupID) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.write_groups", groupID, ErrOutOfScope)
	}
	g, err := e.getGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	u, err := e.getUser(ctx, user)
	if err != nil {
		return nil, err
	}
	in, err := e.isMember(ctx, u.ID, groupID)
	if err != nil {
		return nil, err
	}
	return &membership{Group: oneLine(g.Profile.Name), GroupID: g.ID, GroupType: g.Type, User: personOf(u), Member: in}, nil
}

// rulesAssigning names the active group rules that put people into a group, for a warning that a removal may not last.
func (e *engine) rulesAssigning(ctx context.Context, groupID string) ([]string, error) {
	rules, err := listGroupRules(ctx, e.a)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range rules {
		if r.Status == "ACTIVE" && slices.Contains(r.Actions.AssignUserToGroups.GroupIDs, groupID) {
			names = append(names, oneLine(r.Name))
		}
	}
	slices.Sort(names)
	return names, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	st       *membership
	add      bool
	summary  string
	warnings []string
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
	if st.GroupType != groupOkta {
		return nil, fmt.Errorf("group %s is a %s, whose members Okta takes from its source: %w", groupID, st.GroupType, ErrState)
	}
	if p.add {
		if st.User.Status == "DEPROVISIONED" {
			return nil, fmt.Errorf("user %s is deactivated: %w", st.User.ID, ErrState)
		}
		if st.Member {
			return nil, fmt.Errorf("user %s is already a member of %s, so there is nothing to add: %w", st.User.ID, groupID, ErrState)
		}
		p.summary = fmt.Sprintf("Add %s to the Okta group %s", strings.TrimSpace(who), st.Group)
		return p, nil
	}
	if !st.Member {
		return nil, fmt.Errorf("user %s is not a member of %s, so there is nothing to remove: %w", st.User.ID, groupID, ErrState)
	}
	p.summary = fmt.Sprintf("Remove %s from the Okta group %s", strings.TrimSpace(who), st.Group)
	rules, err := e.rulesAssigning(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if len(rules) > 0 {
		p.warnings = append(p.warnings, "group rules that assign this group may add the user back: "+strings.Join(rules, ", "))
	}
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
	before, after := mustJSON(memberState{p.st.Member}), mustJSON(memberState{!p.st.Member})
	return &pluginsdk.ToolPlan{
		Target:       target(p.st),
		TargetKind:   kindGroup,
		Summary:      p.summary,
		Before:       before,
		After:        after,
		Diff:         fmt.Sprintf("member: %t -> %t", p.st.Member, !p.st.Member),
		Precondition: p.st.precondition(),
		Warnings:     p.warnings,
	}, nil
}

func target(st *membership) string {
	return "group/" + st.GroupID + "/user/" + st.User.ID
}

// Execute runs a read, or a write only if the group and user are still in the state its plan saw. Okta has no conditional writes, so the check is a fresh read just before the write.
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
	var resp *oktasdk.APIResponse
	var undo string
	if p.add {
		resp, err = e.a.sdk.GroupAPI.AssignUserToGroup(ctx, p.st.GroupID, p.st.User.ID).Execute()
		undo = toolRemoveMember
	} else {
		resp, err = e.a.sdk.GroupAPI.UnassignUserFromGroup(ctx, p.st.GroupID, p.st.User.ID).Execute()
		undo = toolAddMember
	}
	if _, _, err := body("changing the members of Okta group "+p.st.GroupID, resp, err); err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     target(p.st),
		TargetKind: kindGroup,
		Summary:    p.summary,
		Before:     mustJSON(memberState{p.st.Member}),
		After:      mustJSON(memberState{!p.st.Member}),
		Undo:       &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"group_id": p.st.GroupID, "user": p.st.User.ID}},
		Warnings:   p.warnings,
	}, nil
}

type membersOut struct {
	GroupID   string      `json:"group_id"`
	Group     string      `json:"group"`
	GroupType string      `json:"group_type"`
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
	g, err := e.getGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	members, err := listGroupMembers(ctx, e.a, groupID, int(limit)+1)
	if err != nil {
		return nil, err
	}
	out := membersOut{GroupID: g.ID, Group: oneLine(g.Profile.Name), GroupType: g.Type, Members: []personOut{}}
	for i := range members {
		if members[i].listed() {
			out.Members = append(out.Members, personOf(&members[i]))
		}
	}
	slices.SortFunc(out.Members, func(a, b personOut) int { return strings.Compare(a.Email+a.ID, b.Email+b.ID) })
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
		Summary:    fmt.Sprintf("%d members of the Okta group %s", len(out.Members), out.Group),
		Output:     raw,
		Untrusted:  true,
	}, nil
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
