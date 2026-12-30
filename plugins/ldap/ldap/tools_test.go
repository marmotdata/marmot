package ldap

import (
	"context"
	"encoding/json"
	"testing"

	goldap "github.com/go-ldap/ldap/v3"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	dnSRE      = "cn=SRE,ou=Eng,ou=Groups," + suffix
	dnPlatform = "cn=Platform,ou=Eng,ou=Groups," + suffix
	dnDevs     = "cn=devs,ou=Groups," + suffix
	dnData     = "cn=Data,ou=Groups," + suffix
)

func toolsConfig(read, write []any) pluginsdk.RawConfig {
	return with(baseConfig(), "tools", map[string]any{"read_groups": read, "write_groups": write})
}

func req(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ops@example.org", Origin: "task_run:1", Precondition: precondition}
}

func code(err error) codes.Code { return status.Code(err) }

func TestToolSpecsAreValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
}

func TestAddAndRemoveMember(t *testing.T) {
	f := newFakeDir(t, openLDAPEntries()...)
	s := sourceFor(f)
	// The allow-list may spell the DN differently from the request.
	cfg := toolsConfig(nil, []any{"CN=SRE, OU=Eng,ou=Groups," + suffix})
	add := map[string]any{"group_dn": dnSRE, "member": "ada"}

	plan, err := s.PlanTool(context.Background(), cfg, req(toolAddMember, add, ""))
	require.NoError(t, err)
	assert.Equal(t, "Add Ada L. (ada@example.org) to the directory group SRE", plan.Summary)
	assert.Equal(t, `{"member":false}`, string(plan.Before))
	assert.Equal(t, `{"member":true}`, string(plan.After))
	assert.Equal(t, kindGroup, plan.TargetKind)
	assert.Empty(t, f.modifies, "planning changes nothing")

	_, err = s.ExecuteTool(context.Background(), cfg, req(toolAddMember, add, "sha256:0000"))
	assert.Equal(t, codes.FailedPrecondition, code(err), "a stale precondition is refused: %v", err)
	assert.Empty(t, f.modifies)

	res, err := s.ExecuteTool(context.Background(), cfg, req(toolAddMember, add, plan.Precondition))
	require.NoError(t, err)
	require.Len(t, f.modifies, 1)
	assert.Equal(t, dnSRE, f.modifies[0].DN)
	assert.Equal(t, "member", f.modifies[0].Changes[0].Modification.Type)
	assert.Equal(t, []string{"uid=ada,ou=People," + suffix}, f.modifies[0].Changes[0].Modification.Vals)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveMember, res.Undo.Tool)

	// Adding again: there is nothing to add.
	_, err = s.PlanTool(context.Background(), cfg, req(toolAddMember, add, ""))
	assert.Equal(t, codes.FailedPrecondition, code(err))

	// The undo, planned and run, takes it back by DN.
	undo := req(res.Undo.Tool, res.Undo.Params, "")
	plan, err = s.PlanTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	assert.Equal(t, []string{"uid=grace,ou=People," + suffix}, f.find(dnSRE).GetAttributeValues("member"))

	// Grace is SRE's last member, and a groupOfNames must keep one.
	_, err = s.PlanTool(context.Background(), cfg, req(toolRemoveMember, map[string]any{"group_dn": dnSRE, "member": "grace"}, ""))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Contains(t, err.Error(), "last member")
}

func TestPreconditionCatchesAChangeBetweenPlanAndExecute(t *testing.T) {
	f := newFakeDir(t, openLDAPEntries()...)
	s := sourceFor(f)
	cfg := toolsConfig(nil, []any{dnPlatform})
	p := map[string]any{"group_dn": dnPlatform, "member": "uid=ada,ou=People," + suffix}
	plan, err := s.PlanTool(context.Background(), cfg, req(toolRemoveMember, p, ""))
	require.NoError(t, err)
	// Someone else removes Ada first.
	require.NoError(t, f.modify(&goldap.ModifyRequest{DN: dnPlatform, Changes: []goldap.Change{{Operation: goldap.DeleteAttribute, Modification: goldap.PartialAttribute{Type: "member", Vals: []string{"uid=ada,ou=People," + suffix}}}}}))
	f.modifies = nil
	_, err = s.ExecuteTool(context.Background(), cfg, req(toolRemoveMember, p, plan.Precondition))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.modifies)
}

func TestPosixGroupChangesMemberUid(t *testing.T) {
	f := newFakeDir(t, openLDAPEntries()...)
	s := sourceFor(f)
	cfg := toolsConfig(nil, []any{dnDevs})
	p := map[string]any{"group_dn": dnDevs, "member": "uid=grace,ou=People," + suffix}
	plan, err := s.PlanTool(context.Background(), cfg, req(toolAddMember, p, ""))
	require.NoError(t, err)
	_, err = s.ExecuteTool(context.Background(), cfg, req(toolAddMember, p, plan.Precondition))
	require.NoError(t, err)
	assert.Equal(t, "memberUid", f.modifies[0].Changes[0].Modification.Type)
	assert.Equal(t, []string{"grace"}, f.modifies[0].Changes[0].Modification.Vals)
	// A posixGroup may lose its last member, so removing Linus is planned.
	_, err = s.PlanTool(context.Background(), cfg, req(toolRemoveMember, map[string]any{"group_dn": dnDevs, "member": "linus"}, ""))
	assert.NoError(t, err)
}

func TestToolScope(t *testing.T) {
	s := sourceFor(newFakeDir(t, openLDAPEntries()...))
	add := map[string]any{"group_dn": dnSRE, "member": "ada"}

	_, err := s.PlanTool(context.Background(), baseConfig(), req(toolAddMember, add, ""))
	assert.Equal(t, codes.PermissionDenied, code(err), "an empty list allows nothing")
	_, err = s.PlanTool(context.Background(), toolsConfig([]any{dnSRE}, nil), req(toolAddMember, add, ""))
	assert.Equal(t, codes.PermissionDenied, code(err), "a readable group is not writable")
	_, err = s.ExecuteTool(context.Background(), baseConfig(), req(toolListMembers, map[string]any{"group_dn": dnSRE}, ""))
	assert.Equal(t, codes.PermissionDenied, code(err))

	cfg := toolsConfig(nil, []any{dnSRE, "ou=Groups," + suffix})
	_, err = s.PlanTool(context.Background(), cfg, req(toolAddMember, map[string]any{"group_dn": dnSRE, "member": "cn=Platform,ou=Eng,ou=Groups," + suffix}, ""))
	assert.Equal(t, codes.FailedPrecondition, code(err), "tools never nest groups")
	_, err = s.PlanTool(context.Background(), cfg, req(toolAddMember, map[string]any{"group_dn": dnSRE, "member": "nobody"}, ""))
	assert.Equal(t, codes.NotFound, code(err))
	_, err = s.PlanTool(context.Background(), cfg, req(toolAddMember, map[string]any{"group_dn": "ou=Groups," + suffix, "member": "ada"}, ""))
	assert.Equal(t, codes.FailedPrecondition, code(err), "an allowed DN that is not a group is refused")
}

func TestListGroupMembers(t *testing.T) {
	f := newFakeDir(t, openLDAPEntries()...)
	s := sourceFor(f)
	cfg := toolsConfig([]any{dnPlatform, dnData}, []any{dnDevs})

	res, err := s.ExecuteTool(context.Background(), cfg, req(toolListMembers, map[string]any{"group_dn": dnPlatform}, ""))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out membersOut
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, membersOut{
		GroupDN: dnPlatform, Group: "Platform",
		Members:      []personOut{{DN: "uid=ada,ou=People," + suffix, DisplayName: "Ada L.", Mail: "ada@example.org"}},
		MemberGroups: []string{"cn=SRE,ou=Eng,ou=Groups," + suffix},
	}, out)

	res, err = s.ExecuteTool(context.Background(), cfg, req(toolListMembers, map[string]any{"group_dn": dnDevs, "limit": 1}, ""))
	require.NoError(t, err, "a writable group can be read")
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.True(t, out.Truncated)
	assert.Equal(t, []personOut{{DN: "uid=ada,ou=People," + suffix, DisplayName: "Ada L.", Mail: "ada@example.org"}}, out.Members)

	for _, trap := range []string{"794600467946", "Secret title", "424200424242", "boss", "SSHA"} {
		assert.NotContains(t, string(res.Output), trap)
	}
}

func TestWireError(t *testing.T) {
	assert.Equal(t, codes.PermissionDenied, code(wireError(goldap.NewError(goldap.LDAPResultInsufficientAccessRights, assert.AnError))))
	assert.Equal(t, codes.NotFound, code(wireError(goldap.NewError(goldap.LDAPResultNoSuchObject, assert.AnError))))
	assert.Equal(t, codes.FailedPrecondition, code(wireError(goldap.NewError(goldap.LDAPResultObjectClassViolation, assert.AnError))))
	assert.Equal(t, codes.Unknown, code(wireError(assert.AnError)))
	assert.NoError(t, wireError(nil))
}
