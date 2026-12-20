package ldap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	goldap "github.com/go-ldap/ldap/v3"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the bind account itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	ReadGroups  []string `json:"read_groups,omitempty" label:"Groups tools may read" description:"DNs of the groups whose members tools may list, such as cn=Platform,ou=Groups,dc=example,dc=com. Empty allows none."`
	WriteGroups []string `json:"write_groups,omitempty" label:"Groups tools may change" description:"DNs of the groups tools may add people to and remove people from. They can be read too. Empty allows no changes."`
}

// Validate checks that every listed group is a DN.
func (c *ToolsConfig) Validate() error {
	for _, dn := range append(slices.Clone(c.ReadGroups), c.WriteGroups...) {
		if _, err := key(dn); err != nil {
			return fmt.Errorf("tools: %w", err)
		}
	}
	return nil
}

// listed says whether a list holds the DN with key k, however either is spelt.
func listed(dns []string, k string) bool {
	return slices.ContainsFunc(dns, func(dn string) bool {
		lk, err := key(dn)
		return err == nil && lk == k
	})
}

func (c *ToolsConfig) readable(k string) bool {
	return listed(c.ReadGroups, k) || listed(c.WriteGroups, k)
}

func (c *ToolsConfig) writable(k string) bool {
	return listed(c.WriteGroups, k)
}

// allows checks a request's group against the list its tool needs: write_groups for a change, either list for a read.
func (c *ToolsConfig) allows(req pluginsdk.ToolRequest) error {
	dn := req.StringParam("group_dn")
	k, err := key(dn)
	if err != nil {
		return fmt.Errorf("group_dn: %w: %w", err, ErrState)
	}
	if req.Tool == toolListMembers {
		if !c.readable(k) {
			return fmt.Errorf("group %s is %w: add it to tools.read_groups", dn, ErrOutOfScope)
		}
		return nil
	}
	if !c.writable(k) {
		return fmt.Errorf("group %s is %w: add it to tools.write_groups", dn, ErrOutOfScope)
	}
	return nil
}

// kindGroup is the target kind of every tool, for policy to scope tools by what they touch.
const kindGroup pluginsdk.TargetKind = "ldap/group"

// Tool names.
const (
	toolListMembers  = "list_group_members"
	toolAddMember    = "add_group_member"
	toolRemoveMember = "remove_group_member"
)

const (
	defaultListLimit = 50
	maxListLimit     = 500
)

var (
	groupDNParam = pluginsdk.ToolParam{
		Name: "group_dn", Description: "The group's DN, such as cn=Platform,ou=Groups,dc=example,dc=com", Type: pluginsdk.ParamString, Required: true, MaxLength: 1024,
	}
	memberParam = pluginsdk.ToolParam{
		Name: "member", Description: "The person's DN, or their sign-in name: uid in OpenLDAP, sAMAccountName in Active Directory", Type: pluginsdk.ParamString, Required: true, MaxLength: 1024,
	}
)

// ToolSpecs is the plugin's tool manifest: one read that lists a group's members and a reversible pair that adds a person to a group and removes them, each only on groups the runner allows. No tool creates, renames or deletes a group, nests one group in another or changes a person.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddMember,
			Version:     1,
			Title:       "Add a person to a group",
			Description: "Adds a person to an allowed directory group, which gives them whatever the group grants in the systems that read it. The member is never a group. Undone by removing them again.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Params:      []pluginsdk.ToolParam{groupDNParam, memberParam},
			// Bounded: one person in one group the runner chose, and remove_group_member takes it back.
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveMember,
		},
		{
			Name:          toolRemoveMember,
			Version:       1,
			Title:         "Remove a person from a group",
			Description:   "Removes a person from an allowed directory group, which takes away what the group grants them. A group class that needs a member, such as groupOfNames, refuses to lose its last one. Undone by adding them again.",
			Targets:       []pluginsdk.TargetKind{kindGroup},
			Params:        []pluginsdk.ToolParam{groupDNParam, memberParam},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddMember,
		},
		{
			Name:        toolListMembers,
			Version:     1,
			Title:       "List a group's members",
			Description: "Returns the people in an allowed directory group by DN, display name and email, and the groups nested in it by DN, at most limit people. Display names are text people can edit.",
			Targets:     []pluginsdk.TargetKind{kindGroup},
			Params: []pluginsdk.ToolParam{
				groupDNParam,
				{Name: "limit", Description: "Most people to return. Defaults to 50", Type: pluginsdk.ParamInt, Min: 1, Max: maxListLimit},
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
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	e, err := s.newEngine(rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	defer e.ss.d.close()
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true); err != nil {
		return nil, err
	}
	e, err := s.newEngine(rawConfig, req)
	if err != nil {
		return nil, wireError(err)
	}
	defer e.ss.d.close()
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
	// ErrNotFound is returned for a group or person the directory does not have.
	ErrNotFound = errors.New("not found")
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
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	switch ldapCode(err) {
	case goldap.LDAPResultInvalidCredentials, goldap.LDAPResultInsufficientAccessRights:
		return status.Error(codes.PermissionDenied, err.Error())
	case goldap.LDAPResultNoSuchObject:
		return status.Error(codes.NotFound, err.Error())
	case goldap.LDAPResultAttributeOrValueExists, goldap.LDAPResultNoSuchAttribute, goldap.LDAPResultObjectClassViolation,
		goldap.LDAPResultConstraintViolation, goldap.LDAPResultUnwillingToPerform:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// engine plans and executes the plugin's tools.
type engine struct {
	ss *session
}

// newEngine checks the request against the runner's allow-list before it reaches the directory, then connects.
func (s *Source) newEngine(rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := config.Tools.allows(req); err != nil {
		return nil, err
	}
	ss, err := s.open(config)
	if err != nil {
		return nil, err
	}
	return &engine{ss: ss}, nil
}

// groupEntry reads an allowed group, refusing an entry that is not a group of the directory's flavour.
func (e *engine) groupEntry(dn string) (*goldap.Entry, string, error) {
	g, err := e.ss.readEntry(dn, append([]string{"cn", "objectClass"}, e.memberAttrs()...))
	if err != nil {
		return nil, "", err
	}
	if g == nil {
		return nil, "", fmt.Errorf("group %s: %w", dn, ErrNotFound)
	}
	class := e.ss.f.groupClass(g.GetAttributeValues("objectClass"))
	if class == "" {
		return nil, "", fmt.Errorf("%s is not a group: %w", dn, ErrState)
	}
	return g, class, nil
}

func (e *engine) memberAttrs() []string {
	attrs := slices.Clone(e.ss.f.memberDNAttrs)
	if e.ss.f.memberUIDAttr != "" {
		attrs = append(attrs, e.ss.f.memberUIDAttr)
	}
	return attrs
}

// personOut is how a person appears in a tool's answer: DN, display name and email, nothing else.
type personOut struct {
	DN          string `json:"dn"`
	DisplayName string `json:"display_name,omitempty"`
	Mail        string `json:"mail,omitempty"`
}

// membership is the state a write is planned against.
type membership struct {
	groupDN  string
	groupKey string
	group    string
	class    string
	attr     string
	// value is what the member attribute holds for the person: their DN, or their sign-in name for a posixGroup.
	value      string
	person     personOut
	member     bool
	lastMember bool
}

func (m *membership) precondition() string {
	h := sha256.New()
	for _, part := range []string{m.groupKey, m.class, m.attr, strings.ToLower(m.value), fmt.Sprint(m.member), fmt.Sprint(m.lastMember)} {
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// findPerson reads the person a tool names, by DN when the value has an =, otherwise by sign-in name. A group is refused: tools change people's memberships, never nest groups.
func (e *engine) findPerson(member string) (*goldap.Entry, error) {
	attrs := append(slices.Clone(personAttrs), e.ss.f.loginAttr)
	var p *goldap.Entry
	var err error
	if strings.Contains(member, "=") {
		if _, err := canonical(member); err != nil {
			return nil, fmt.Errorf("member: %w: %w", err, ErrState)
		}
		p, err = e.ss.readEntry(member, attrs)
	} else {
		p, err = e.ss.findLogin(member, attrs)
	}
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("no single person %s under %s: %w", member, e.ss.config.UserBaseDN, ErrNotFound)
	}
	if e.ss.f.isGroup(p.GetAttributeValues("objectClass")) {
		return nil, fmt.Errorf("%s is a group, and tools never nest groups: %w", p.DN, ErrState)
	}
	return p, nil
}

// hasValue asks the directory whether a group's member attribute holds a value, with an equality filter on the group entry, so a large Active Directory group is never read in full.
func (e *engine) hasValue(groupDN, attr, value string) (bool, error) {
	entries, err := e.ss.d.search(goldap.NewSearchRequest(groupDN, goldap.ScopeBaseObject, goldap.NeverDerefAliases, 0, 0, false,
		"("+attr+"="+goldap.EscapeFilter(value)+")", []string{"1.1"}, nil))
	if ldapCode(err) == goldap.LDAPResultNoSuchObject {
		return false, fmt.Errorf("group %s: %w", groupDN, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("checking the members of %s: %w", groupDN, err)
	}
	return len(entries) == 1, nil
}

// state reads the group, the person and whether one is in the other.
func (e *engine) state(groupDN, member string) (*membership, error) {
	k, err := key(groupDN)
	if err != nil {
		return nil, fmt.Errorf("group_dn: %w: %w", err, ErrState)
	}
	if !e.ss.config.Tools.writable(k) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.write_groups", groupDN, ErrOutOfScope)
	}
	g, class, err := e.groupEntry(groupDN)
	if err != nil {
		return nil, err
	}
	p, err := e.findPerson(member)
	if err != nil {
		return nil, err
	}
	attr, isDN := memberAttr(class)
	value := p.DN
	if !isDN {
		if value = p.GetAttributeValue(e.ss.f.loginAttr); value == "" {
			return nil, fmt.Errorf("%s has no %s, which a posixGroup lists its members by: %w", p.DN, e.ss.f.loginAttr, ErrState)
		}
	}
	in, err := e.hasValue(g.DN, attr, value)
	if err != nil {
		return nil, err
	}
	who := personOf(p)
	st := &membership{
		groupDN: g.DN, groupKey: k, group: groupName(g), class: class, attr: attr, value: value, member: in,
		person: personOut{DN: who.DN, DisplayName: who.DisplayName, Mail: who.Mail},
	}
	// groupOfNames and groupOfUniqueNames must keep at least one member, so the directory refuses to remove the last.
	if in && (class == "groupOfNames" || class == "groupOfUniqueNames") {
		values, err := allValues(e.ss.d, g, attr)
		if err != nil {
			return nil, err
		}
		st.lastMember = len(values) <= 1
	}
	return st, nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	st      *membership
	add     bool
	summary string
}

func (e *engine) prepare(req pluginsdk.ToolRequest) (*prepared, error) {
	st, err := e.state(req.StringParam("group_dn"), req.StringParam("member"))
	if err != nil {
		return nil, err
	}
	p := &prepared{st: st, add: req.Tool == toolAddMember}
	who := st.person.DisplayName
	if st.person.Mail != "" {
		who += " (" + st.person.Mail + ")"
	}
	if who = strings.TrimSpace(who); who == "" {
		who = st.person.DN
	}
	if p.add {
		if st.member {
			return nil, fmt.Errorf("%s is already a member of %s, so there is nothing to add: %w", st.person.DN, st.groupDN, ErrState)
		}
		p.summary = fmt.Sprintf("Add %s to the directory group %s", who, st.group)
		return p, nil
	}
	if !st.member {
		return nil, fmt.Errorf("%s is not a member of %s, so there is nothing to remove: %w", st.person.DN, st.groupDN, ErrState)
	}
	if st.lastMember {
		return nil, fmt.Errorf("%s is the last member of %s, and a %s needs one: %w", st.person.DN, st.groupDN, st.class, ErrState)
	}
	p.summary = fmt.Sprintf("Remove %s from the directory group %s", who, st.group)
	return p, nil
}

type memberState struct {
	Member bool `json:"member"`
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(_ context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if req.Tool == toolListMembers {
		return nil, fmt.Errorf("%s is a read and has no plan: %w", req.Tool, ErrState)
	}
	p, err := e.prepare(req)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target:       target(p.st),
		TargetKind:   kindGroup,
		Summary:      p.summary,
		Before:       mustJSON(memberState{p.st.member}),
		After:        mustJSON(memberState{!p.st.member}),
		Diff:         fmt.Sprintf("member: %t -> %t", p.st.member, !p.st.member),
		Precondition: p.st.precondition(),
	}, nil
}

func target(st *membership) string {
	return "group/" + st.groupDN + "/member/" + st.person.DN
}

// Execute runs a read, or a write only if the group and person are still in the state its plan saw. The check is a fresh read just before the write; the directory itself refuses to add a value that is there or remove one that is not, which closes the gap between the two.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool == toolListMembers {
		return e.listMembers(ctx, req)
	}
	p, err := e.prepare(req)
	if err != nil {
		return nil, err
	}
	if now := p.st.precondition(); now != req.Precondition {
		return nil, fmt.Errorf("%s %w", target(p.st), ErrStale)
	}
	mod := goldap.NewModifyRequest(p.st.groupDN, nil)
	undo := toolRemoveMember
	if p.add {
		mod.Add(p.st.attr, []string{p.st.value})
	} else {
		mod.Delete(p.st.attr, []string{p.st.value})
		undo = toolAddMember
	}
	// LDAP has no field for who asked for a change, so the task run is logged where the host keeps plugin logs.
	log.Info().Str("tool", req.Tool).Str("group", oneLine(p.st.groupDN)).Str("origin", req.Origin).Str("identity", req.Identity).Msg("changing group members")
	if err := e.ss.d.modify(mod); err != nil {
		return nil, fmt.Errorf("changing the members of %s: %w", p.st.groupDN, err)
	}
	return &pluginsdk.ToolResult{
		Target:     target(p.st),
		TargetKind: kindGroup,
		Summary:    p.summary,
		Before:     mustJSON(memberState{p.st.member}),
		After:      mustJSON(memberState{!p.st.member}),
		Undo:       &pluginsdk.ToolRequest{Tool: undo, Params: map[string]any{"group_dn": p.st.groupDN, "member": p.st.person.DN}},
	}, nil
}

type membersOut struct {
	GroupDN      string      `json:"group_dn"`
	Group        string      `json:"group"`
	Members      []personOut `json:"members"`
	MemberGroups []string    `json:"member_groups,omitempty"`
	Truncated    bool        `json:"truncated,omitempty"`
}

func (e *engine) listMembers(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	groupDN := req.StringParam("group_dn")
	k, err := key(groupDN)
	if err != nil {
		return nil, fmt.Errorf("group_dn: %w: %w", err, ErrState)
	}
	if !e.ss.config.Tools.readable(k) {
		return nil, fmt.Errorf("group %s is %w: add it to tools.read_groups", groupDN, ErrOutOfScope)
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	g, _, err := e.groupEntry(groupDN)
	if err != nil {
		return nil, err
	}
	grp, err := e.ss.readGroup(g)
	if err != nil {
		return nil, err
	}
	out := membersOut{GroupDN: g.DN, Group: groupName(g), Members: []personOut{}}
	pp := newPeople(e.ss)
	var people []personOut
	// Sorted, so a cut-short answer keeps the same people on every call.
	dns := slices.Clone(grp.memberDNs)
	slices.SortFunc(dns, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	uids := slices.Clone(grp.memberUIDs)
	slices.Sort(uids)
	for _, dn := range dns {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(people) > int(limit) || len(out.MemberGroups) >= maxListLimit {
			break
		}
		entry, err := e.ss.readEntry(dn, personAttrs)
		if err != nil {
			return nil, err
		}
		if entry == nil {
			continue
		}
		if e.ss.f.isGroup(entry.GetAttributeValues("objectClass")) {
			out.MemberGroups = append(out.MemberGroups, oneLine(entry.DN))
			continue
		}
		v := personOf(entry)
		people = append(people, personOut{DN: oneLine(v.DN), DisplayName: v.DisplayName, Mail: v.Mail})
	}
	for _, uid := range uids {
		if len(people) > int(limit) {
			break
		}
		p, err := pp.login(uid)
		if err != nil {
			return nil, err
		}
		if p != nil {
			people = append(people, personOut{DN: oneLine(p.DN), DisplayName: p.DisplayName, Mail: p.Mail})
		}
	}
	slices.SortFunc(people, func(a, b personOut) int { return strings.Compare(strings.ToLower(a.DN), strings.ToLower(b.DN)) })
	people = slices.CompactFunc(people, func(a, b personOut) bool { return strings.EqualFold(a.DN, b.DN) })
	if len(people) > int(limit) {
		people, out.Truncated = people[:limit], true
	}
	out.Members = append(out.Members, people...)
	slices.Sort(out.MemberGroups)
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     "group/" + g.DN,
		TargetKind: kindGroup,
		Summary:    fmt.Sprintf("%d members of the directory group %s", len(out.Members), out.Group),
		Output:     raw,
		Untrusted:  true,
	}, nil
}

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
