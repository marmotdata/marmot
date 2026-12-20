package googleworkspace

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
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the admin may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	ReadGroups  []string `json:"read_groups,omitempty" label:"Groups tools may read" description:"Email addresses of the groups whose members tools may list, such as data-team@example.com. Empty allows none."`
	WriteGroups []string `json:"write_groups,omitempty" label:"Groups tools may change" description:"Email addresses of the groups tools may add people to and remove people from. They can be read too. Empty allows no changes."`
}

// normalise checks the tools settings and lowercases them, as Google compares addresses without case.
func (c *ToolsConfig) normalise() error {
	for _, list := range []*[]string{&c.ReadGroups, &c.WriteGroups} {
		for i, e := range *list {
			e = strings.ToLower(strings.TrimSpace(e))
			if !emailPattern.MatchString(e) {
				return fmt.Errorf("tools: %q is not a group email address", e)
			}
			(*list)[i] = e
		}
	}
	return nil
}

func (c *ToolsConfig) readable(email string) bool {
	e := strings.ToLower(email)
	return slices.Contains(c.ReadGroups, e) || slices.Contains(c.WriteGroups, e)
}

func (c *ToolsConfig) writable(email string) bool {
	return slices.Contains(c.WriteGroups, strings.ToLower(email))
}

// kindGroup is the target kind of every tool and trigger, for policy to scope them by what they touch.
const kindGroup pluginsdk.TargetKind = "googleworkspace/group"

// Tool names.
const (
	toolListMembers  = "list_group_members"
	toolAddMember    = "add_group_member"
	toolRemoveMember = "remove_group_member"
)

const (
	emailChars       = `[A-Za-z0-9._%+'-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+`
	defaultListLimit = 50
	maxListLimit     = 500
)

var (
	groupParam = pluginsdk.ToolParam{
		Name: "group", Description: "The group's primary email address, such as data-team@example.com", Type: pluginsdk.ParamString, Required: true, MaxLength: 254, Pattern: emailChars,
	}
	userParam = pluginsdk.ToolParam{
		Name: "user", Description: "The person's work email address, such as ada@example.com", Type: pluginsdk.ParamString, Required: true, MaxLength: 254, Pattern: emailChars,
	}
)

// ToolSpecs is the plugin's tool manifest: one read that lists a group's members and a reversible pair that adds a person to a group as a member and removes them, each only on groups the runner allows. No tool creates, renames or deletes a group, changes a role or changes a user.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddMember,
			Version:     1,
			Title:       "Add a person to a group",
			Description: "Adds a person to an allowed Google group as a plain member, which gives them the group's mail, shared drives and anything else shared with the group. Undone by removing them again.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Params:      []pluginsdk.ToolParam{groupParam, userParam},
			// Bounded: one person in one group the runner chose, and remove_group_member takes it back.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveMember,
		},
		{
			Name:          toolRemoveMember,
			Version:       1,
			Title:         "Remove a person from a group",
			Description:   "Removes a plain member from an allowed Google group, which takes away what the group gives them. Owners and managers are never removed. Undone by adding them again.",
			Targets:       []pluginsdk.TargetKind{kindGroup},
			Params:        []pluginsdk.ToolParam{groupParam, userParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddMember,
		},
		{
			Name:        toolListMembers,
			Version:     1,
			Title:       "List a group's members",
			Description: "Returns the direct members of an allowed Google group by email, kind, role and status, sorted by email, at most limit of them. Member addresses are text people can choose.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Params: []pluginsdk.ToolParam{
				groupParam,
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
	svc    *services
	config *Config
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	scopes := []string{scopeGroupRead}
	if req.Tool != toolListMembers {
		scopes = append(scopes, scopeMemberWrite)
	}
	agent := userAgent + "/tools"
	if o := oneLine(req.Origin); o != "" && !strings.ContainsAny(o, " \t") && len(o) <= 200 {
		agent += " (origin " + o + ")"
	}
	svc, err := s.connect(ctx, config, scopes, agent)
	if err != nil {
		return nil, err
	}
	return &engine{svc: svc, config: config}, nil
}

// membership is the state a write is planned against.
type membership struct {
	Group   string
	GroupID string
	User    string
	Member  bool
	Role    string
	Type    string
	Status  string
}

func (m *membership) precondition() string {
	h := sha256.New()
	for _, part := range []string{m.GroupID, m.Group, m.User, fmt.Sprint(m.Member), m.Role, m.Type, m.Status} {
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// getGroup reads a group by the address a caller gave, which may be an alias, and returns its primary address and ID.
func (e *engine) getGroup(ctx context.Context, key string) (*admin.Group, error) {
	g, err := e.svc.dir.Groups.Get(key).Context(ctx).Fields("id,email,name").Do()
	if err != nil {
		return nil, fmt.Errorf("reading Google group %s: %w", key, err)
	}
	if !idPattern.MatchString(g.Id) || g.Email == "" {
		return nil, fmt.Errorf("reading Google group %s: Google sent no ID", key)
	}
	return g, nil
}

// state reads the group and whether the person is a direct member of it. Scope is checked against the group's primary address as Google gives it, so an alias cannot reach a group the runner did not allow.
func (e *engine) state(ctx context.Context, groupKey, user string) (*membership, error) {
	if !e.config.Tools.writable(groupKey) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.write_groups", groupKey, ErrOutOfScope)
	}
	g, err := e.getGroup(ctx, groupKey)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.writable(g.Email) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.write_groups", g.Email, ErrOutOfScope)
	}
	st := &membership{Group: strings.ToLower(g.Email), GroupID: g.Id, User: strings.ToLower(user)}
	m, err := e.svc.dir.Members.Get(g.Id, st.User).Context(ctx).Fields("id,email,type,status,role").Do()
	switch {
	case statusOf(err) == http.StatusNotFound:
	case err != nil:
		return nil, fmt.Errorf("reading the membership of %s in Google group %s: %w", st.User, g.Email, err)
	default:
		st.Member, st.Role, st.Type, st.Status = true, m.Role, m.Type, m.Status
	}
	return st, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	st      *membership
	add     bool
	summary string
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	groupKey, user := req.StringParam("group"), req.StringParam("user")
	st, err := e.state(ctx, groupKey, user)
	if err != nil {
		return nil, err
	}
	p := &prepared{st: st, add: req.Tool == toolAddMember}
	if p.add {
		if st.Member {
			return nil, fmt.Errorf("%s is already a member of %s, so there is nothing to add: %w", st.User, st.Group, ErrState)
		}
		p.summary = fmt.Sprintf("Add %s to the Google group %s", st.User, st.Group)
		return p, nil
	}
	if !st.Member {
		return nil, fmt.Errorf("%s is not a direct member of %s, so there is nothing to remove: %w", st.User, st.Group, ErrState)
	}
	if st.Type != "USER" {
		return nil, fmt.Errorf("%s is a %s member of %s; only people are removed: %w", st.User, st.Type, st.Group, ErrState)
	}
	if st.Role != "MEMBER" {
		return nil, fmt.Errorf("%s is an %s of %s; only plain members are removed, since adding them back would not restore the role: %w", st.User, st.Role, st.Group, ErrState)
	}
	p.summary = fmt.Sprintf("Remove %s from the Google group %s", st.User, st.Group)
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
	return "group/" + st.Group + "/member/" + st.User
}

// Execute runs a read, or a write only if the group and membership are still in the state its plan saw. The Directory API has no conditional writes, so the check is a fresh read just before the write.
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
	var undo string
	if p.add {
		_, err = e.svc.dir.Members.Insert(p.st.GroupID, &admin.Member{Email: p.st.User, Role: "MEMBER"}).Context(ctx).Fields("id").Do()
		undo = toolRemoveMember
	} else {
		err = e.svc.dir.Members.Delete(p.st.GroupID, p.st.User).Context(ctx).Do()
		undo = toolAddMember
	}
	if err != nil {
		return nil, fmt.Errorf("changing the members of Google group %s: %w", p.st.Group, err)
	}
	return &pluginsdk.ToolResult{
		Target:     target(p.st),
		TargetKind: kindGroup,
		Summary:    p.summary,
		Before:     mustJSON(memberState{p.st.Member}),
		After:      mustJSON(memberState{!p.st.Member}),
		Undo:       &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"group": p.st.Group, "user": p.st.User}},
	}, nil
}

type memberOut struct {
	Email  string `json:"email"`
	Type   string `json:"type,omitempty"`
	Role   string `json:"role,omitempty"`
	Status string `json:"status,omitempty"`
}

type membersOut struct {
	GroupID   string      `json:"group_id"`
	Group     string      `json:"group"`
	Members   []memberOut `json:"members"`
	Truncated bool        `json:"truncated,omitempty"`
}

func (e *engine) listMembers(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	groupKey := req.StringParam("group")
	if !e.config.Tools.readable(groupKey) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.read_groups", groupKey, ErrOutOfScope)
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	g, err := e.getGroup(ctx, groupKey)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.readable(g.Email) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.read_groups", g.Email, ErrOutOfScope)
	}
	members, err := listMembers(ctx, e.svc, g.Id)
	if err != nil {
		return nil, err
	}
	out := membersOut{GroupID: g.Id, Group: strings.ToLower(g.Email), Members: []memberOut{}}
	for _, m := range members {
		out.Members = append(out.Members, memberOut{Email: capText(oneLine(m.Email), 254), Type: m.Type, Role: m.Role, Status: m.Status})
	}
	slices.SortFunc(out.Members, func(a, b memberOut) int { return strings.Compare(a.Email, b.Email) })
	if len(out.Members) > int(limit) {
		out.Members = out.Members[:limit]
		out.Truncated = true
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     "group/" + out.Group,
		TargetKind: kindGroup,
		Summary:    fmt.Sprintf("%d members of the Google group %s", len(out.Members), out.Group),
		Output:     raw,
		Untrusted:  true,
	}, nil
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
