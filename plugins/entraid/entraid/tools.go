package entraid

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
	"github.com/microsoftgraph/msgraph-sdk-go/groups"
	"github.com/microsoftgraph/msgraph-sdk-go/models"
	"github.com/microsoftgraph/msgraph-sdk-go/users"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the app registration itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	ReadGroups  []string `json:"read_groups,omitempty" label:"Groups tools may read" description:"Object IDs of the groups whose members tools may list. Empty allows none."`
	WriteGroups []string `json:"write_groups,omitempty" label:"Groups tools may change" description:"Object IDs of the security groups tools may add people to and remove people from. They can be read too. Empty allows no changes."`
}

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range append(slices.Clone(c.ReadGroups), c.WriteGroups...) {
		if !uuidPattern.MatchString(id) {
			return fieldError("tools", fmt.Sprintf("%q is not a group object ID", id))
		}
	}
	return nil
}

func (c *ToolsConfig) readable(groupID string) bool {
	return containsFold(c.ReadGroups, groupID) || containsFold(c.WriteGroups, groupID)
}

func (c *ToolsConfig) writable(groupID string) bool {
	return containsFold(c.WriteGroups, groupID)
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// kindGroup is the target kind of every tool, for policy to scope tools by what they touch.
const kindGroup pluginsdk.TargetKind = "entraid/group"

// Tool names.
const (
	toolListMembers  = "list_group_members"
	toolAddMember    = "add_group_member"
	toolRemoveMember = "remove_group_member"
)

const (
	uuidChars        = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	defaultListLimit = 50
	maxListLimit     = 500
)

var (
	groupIDParam = pluginsdk.ToolParam{
		Name: "group_id", Description: "Object ID of the Entra ID group, such as 02bd9fd6-8f93-4758-87c3-1fb73740a315", Type: pluginsdk.ParamString, Required: true, MaxLength: 36, Pattern: uuidChars,
	}
	userParam = pluginsdk.ToolParam{
		Name: "user", Description: "The user's object ID or user principal name, such as ada@contoso.com", Type: pluginsdk.ParamString, Required: true, MaxLength: 113, Pattern: `[A-Za-z0-9][A-Za-z0-9._%+@'#-]{0,112}`,
	}
)

// ToolSpecs is the plugin's tool manifest: one read that lists a group's members and a reversible pair that adds a person to a group and removes them, each only on groups the runner allows. No tool creates, renames or deletes a group or changes a user.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddMember,
			Version:     1,
			Title:       "Add a person to a group",
			Description: "Adds a user to an allowed Entra ID security group, which gives them every application and access assigned to the group. Only assigned security groups managed in the cloud can be changed, never dynamic, mail-enabled, Microsoft 365 or on-premises synced groups. Undone by removing them again.",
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
			Description:   "Removes a user from an allowed Entra ID security group, which takes away what the group gives them. The same group limits apply as for adding. Undone by adding them again.",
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
			Description: "Returns the people who are direct members of an allowed Entra ID group by object ID, display name and work email, sorted by email, at most limit of them. Display names are text people can edit.",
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
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, rawConfig, req)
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
	g      *graphClient
	config *Config
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, _, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The origin names the task run, so the change can be traced to it.
	g, err := newGraph(ctx, config, s, "marmot-plugin-entraid/tools (origin "+oneLine(req.Origin)+")")
	if err != nil {
		return nil, err
	}
	return &engine{g: g, config: config}, nil
}

// personOut is how a person appears in a tool's answer: no profile attribute beyond display name and work email.
type personOut struct {
	ID          string `json:"id"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
}

func personOf(u models.Userable) personOut {
	return personOut{ID: str(u.GetId()), Email: email(u), DisplayName: oneLine(str(u.GetDisplayName()))}
}

// membership is the state a write is planned against.
type membership struct {
	Group   string
	GroupID string
	Kind    groupKind
	User    personOut
	Member  bool
}

func (m *membership) precondition() string {
	h := sha256.New()
	k := m.Kind
	for _, part := range []string{strings.ToLower(m.GroupID), fmt.Sprint(k.unified, k.security, k.mail, k.dynamic, k.synced), strings.ToLower(m.User.ID), fmt.Sprint(m.Member)} {
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func (e *engine) getGroup(ctx context.Context, id string) (models.Groupable, error) {
	g, err := e.g.sdk.Groups().ByGroupId(id).Get(ctx, &groups.GroupItemRequestBuilderGetRequestConfiguration{QueryParameters: &groups.GroupItemRequestBuilderGetQueryParameters{Select: groupSelect}})
	if err != nil {
		return nil, wrap("reading Entra ID group "+id, err)
	}
	return g, nil
}

func (e *engine) getUser(ctx context.Context, user string) (models.Userable, error) {
	u, err := e.g.sdk.Users().ByUserId(user).Get(ctx, &users.UserItemRequestBuilderGetRequestConfiguration{QueryParameters: &users.UserItemRequestBuilderGetQueryParameters{Select: memberSelect}})
	if err != nil {
		return nil, wrap("reading Entra ID user "+user, err)
	}
	if !uuidPattern.MatchString(str(u.GetId())) {
		return nil, fmt.Errorf("reading Entra ID user %s: Graph sent no object ID", user)
	}
	return u, nil
}

// isMember asks for the user among the group's direct members, one request however large the group is.
func (e *engine) isMember(ctx context.Context, groupID, userID string) (bool, error) {
	filter := "id eq '" + userID + "'"
	resp, err := e.g.sdk.Groups().ByGroupId(groupID).Members().GraphUser().Get(ctx, &groups.ItemMembersGraphUserRequestBuilderGetRequestConfiguration{
		Headers:         eventual(),
		QueryParameters: &groups.ItemMembersGraphUserRequestBuilderGetQueryParameters{Filter: &filter, Select: []string{"id"}, Count: ptr(true)},
	})
	if err != nil {
		return false, wrap("checking the members of Entra ID group "+groupID, err)
	}
	return slices.ContainsFunc(resp.GetValue(), func(u models.Userable) bool { return strings.EqualFold(str(u.GetId()), userID) }), nil
}

// state reads the group, refuses one tools never change, then reads the user and whether one is in the other.
func (e *engine) state(ctx context.Context, groupID, user string) (*membership, error) {
	if !e.config.Tools.writable(groupID) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.write_groups", groupID, ErrOutOfScope)
	}
	g, err := e.getGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if err := changeable(groupID, kindOf(g)); err != nil {
		return nil, err
	}
	u, err := e.getUser(ctx, user)
	if err != nil {
		return nil, err
	}
	in, err := e.isMember(ctx, groupID, str(u.GetId()))
	if err != nil {
		return nil, err
	}
	return &membership{Group: oneLine(str(g.GetDisplayName())), GroupID: str(g.GetId()), Kind: kindOf(g), User: personOf(u), Member: in}, nil
}

// changeable refuses the groups whose members tools never change: Entra or the directory they come from owns the members of these.
func changeable(groupID string, k groupKind) error {
	switch {
	case k.dynamic:
		return fmt.Errorf("group %s has dynamic membership, so its rule decides who is in it: %w", groupID, ErrState)
	case k.synced:
		return fmt.Errorf("group %s is synced from on-premises Active Directory, which owns its members: %w", groupID, ErrState)
	case k.unified:
		return fmt.Errorf("group %s is a Microsoft 365 group; tools change only security groups: %w", groupID, ErrState)
	case !k.security:
		return fmt.Errorf("group %s is not a security group: %w", groupID, ErrState)
	case k.mail:
		return fmt.Errorf("group %s is a mail-enabled security group, whose members Exchange manages: %w", groupID, ErrState)
	}
	return nil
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
		if st.Member {
			return nil, fmt.Errorf("user %s is already a member of %s, so there is nothing to add: %w", st.User.ID, groupID, ErrState)
		}
		p.summary = fmt.Sprintf("Add %s to the Entra ID group %s", who, st.Group)
		return p, nil
	}
	if !st.Member {
		return nil, fmt.Errorf("user %s is not a member of %s, so there is nothing to remove: %w", st.User.ID, groupID, ErrState)
	}
	p.summary = fmt.Sprintf("Remove %s from the Entra ID group %s", who, st.Group)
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
	return "group/" + strings.ToLower(st.GroupID) + "/user/" + strings.ToLower(st.User.ID)
}

// Execute runs a read, or a write only if the group and user are still in the state its plan saw. Graph has no conditional membership writes, so the check is a fresh read just before the write.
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
	members := e.g.sdk.Groups().ByGroupId(p.st.GroupID).Members()
	undo := toolAddMember
	if p.add {
		ref := models.NewReferenceCreate()
		ref.SetOdataId(ptr(e.g.base(e.config) + "/directoryObjects/" + p.st.User.ID))
		err = members.Ref().Post(ctx, ref, nil)
		undo = toolRemoveMember
	} else {
		// The /$ref is what makes this remove a membership rather than delete the user.
		err = members.ByDirectoryObjectId(p.st.User.ID).Ref().Delete(ctx, nil)
	}
	if err != nil {
		return nil, wrap("changing the members of Entra ID group "+p.st.GroupID, err)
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
	members, err := listMemberUsers(ctx, e.g, e.config, groupID, int(limit)+1)
	if err != nil {
		return nil, err
	}
	out := membersOut{GroupID: str(g.GetId()), Group: oneLine(str(g.GetDisplayName())), GroupType: kindOf(g).label(), Members: []personOut{}}
	for _, m := range members {
		out.Members = append(out.Members, personOf(m))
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
		Target:     "group/" + strings.ToLower(out.GroupID),
		TargetKind: kindGroup,
		Summary:    fmt.Sprintf("%d members of the Entra ID group %s", len(out.Members), out.Group),
		Output:     raw,
		Untrusted:  true,
	}, nil
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
