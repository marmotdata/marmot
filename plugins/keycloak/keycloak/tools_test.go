package keycloak

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const origin = "task_run:5f0c7d1e-0000-4000-8000-000000000001"

func (f *fake) toolsConfig() pluginsdk.RawConfig {
	cfg := f.config()
	cfg["tools"] = map[string]any{"read_groups": []string{gEng}, "write_groups": []string{gFinance}}
	return cfg
}

func req(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: origin}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestListMembers(t *testing.T) {
	f := newFake(t)
	s := f.source()
	res, err := s.ExecuteTool(context.Background(), f.toolsConfig(), req(toolListMembers, map[string]any{"group_id": gEng, "limit": 1}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out membersOut
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "/engineering", out.Path)
	assert.Equal(t, "acme", out.Realm)
	assert.True(t, out.Truncated)
	assert.Equal(t, []personOut{{ID: uGrace, Username: "grace", Email: "grace@example.com", DisplayName: "Grace Hopper", Enabled: true}}, out.Members)
	assert.NotContains(t, string(res.Output), "770000770077")
	assert.NotContains(t, string(res.Output), "bob", "disabled users are left out")

	// A write group can be read; any other cannot, and is never asked for.
	_, err = s.ExecuteTool(context.Background(), f.toolsConfig(), req(toolListMembers, map[string]any{"group_id": gFinance}))
	require.NoError(t, err)
	_, err = s.ExecuteTool(context.Background(), f.toolsConfig(), req(toolListMembers, map[string]any{"group_id": gData}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Zero(t, f.requested("GET /admin/realms/acme/groups/"+gData))

	// Empty lists allow nothing.
	_, err = s.ExecuteTool(context.Background(), f.config(), req(toolListMembers, map[string]any{"group_id": gEng}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}

func TestAddAndRemoveMember(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()

	add := req(toolAddMember, map[string]any{"group_id": gFinance, "user": "ada"})
	plan, err := s.PlanTool(ctx, f.toolsConfig(), add)
	require.NoError(t, err)
	assert.Equal(t, "Add Ada Lovelace (ada@example.com) to the Keycloak group /finance", plan.Summary)
	assert.Equal(t, "group/"+gFinance+"/user/"+uAda, plan.Target)
	assert.Equal(t, "member: false -> true", plan.Diff)
	assert.Empty(t, f.writes, "planning changes nothing")

	add.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, f.toolsConfig(), add)
	require.NoError(t, err)
	require.Len(t, f.writes, 1)
	assert.Equal(t, "add "+gFinance+" "+uAda+" marmot-plugin-keycloak/tools (origin "+origin+")", f.writes[0])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveMember, res.Undo.Tool)
	assert.Equal(t, map[string]any{"group_id": gFinance, "user": uAda}, res.Undo.Params)

	// Adding again is refused: there is nothing to add.
	_, err = s.PlanTool(ctx, f.toolsConfig(), add)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	undo := req(res.Undo.Tool, res.Undo.Params)
	plan, err = s.PlanTool(ctx, f.toolsConfig(), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, f.toolsConfig(), undo)
	require.NoError(t, err)
	assert.NotContains(t, f.members[gFinance], uAda)
}

func TestWriteRefusals(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()

	// A read group is not a write group.
	_, err := s.PlanTool(ctx, f.toolsConfig(), req(toolAddMember, map[string]any{"group_id": gEng, "user": "ada"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	// A disabled user is not added; someone not in the group is not removed.
	_, err = s.PlanTool(ctx, f.toolsConfig(), req(toolAddMember, map[string]any{"group_id": gFinance, "user": uBob}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	_, err = s.PlanTool(ctx, f.toolsConfig(), req(toolRemoveMember, map[string]any{"group_id": gFinance, "user": "linus"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	// An unknown user is not found.
	_, err = s.PlanTool(ctx, f.toolsConfig(), req(toolAddMember, map[string]any{"group_id": gFinance, "user": "nobody"}))
	assert.Equal(t, codes.NotFound, codeOf(err))

	// State that changed after planning is refused before any write.
	add := req(toolAddMember, map[string]any{"group_id": gFinance, "user": "linus"})
	plan, err := s.PlanTool(ctx, f.toolsConfig(), add)
	require.NoError(t, err)
	f.users[uLinus]["enabled"] = false
	add.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, f.toolsConfig(), add)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	f.users[uLinus]["enabled"] = true
	f.members[gFinance] = append(f.members[gFinance], uLinus)
	remove := req(toolRemoveMember, map[string]any{"group_id": gFinance, "user": "linus"})
	plan, err = s.PlanTool(ctx, f.toolsConfig(), remove)
	require.NoError(t, err)
	f.groups[3].path = "/renamed"
	remove.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, f.toolsConfig(), remove)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.True(t, strings.Contains(err.Error(), "plan it again"))
	assert.Empty(t, f.writes)

	// A write without a precondition is refused by the SDK.
	_, err = s.ExecuteTool(ctx, f.toolsConfig(), req(toolRemoveMember, map[string]any{"group_id": gFinance, "user": "linus"}))
	assert.Error(t, err)
	assert.Empty(t, f.writes)
}
