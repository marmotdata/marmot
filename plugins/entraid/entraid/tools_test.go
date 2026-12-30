package entraid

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

func toolsConfig() pluginsdk.RawConfig {
	cfg := baseConfig()
	cfg["tools"] = map[string]any{"read_groups": []string{gEng}, "write_groups": []string{gPlat, gAdmins, gSynced, gTeam, gMailSec}}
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
	res, err := s.ExecuteTool(context.Background(), toolsConfig(), req(toolListMembers, map[string]any{"group_id": gEng, "limit": 2}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out membersOut
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "Engineering", out.Group)
	assert.Equal(t, "Security", out.GroupType)
	assert.True(t, out.Truncated)
	assert.Equal(t, []personOut{
		{ID: uAda, Email: "ada@contoso.com", DisplayName: "Ada Lovelace"},
		{ID: uGrace, Email: "grace@contoso.onmicrosoft.com", DisplayName: "Grace Hopper"},
	}, out.Members)
	for _, trap := range []string{"770000770077", "Principal Engineer", "EMP-4711", "manager"} {
		assert.NotContains(t, string(res.Output), trap)
	}

	// A write group can be read; any other cannot, and is not even asked for.
	_, err = s.ExecuteTool(context.Background(), toolsConfig(), req(toolListMembers, map[string]any{"group_id": gPlat}))
	require.NoError(t, err)
	_, err = s.ExecuteTool(context.Background(), toolsConfig(), req(toolListMembers, map[string]any{"group_id": gDL}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Zero(t, f.requested("GET graph.microsoft.com/v1.0/groups/"+gDL))
}

func TestAddAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	add := req(toolAddMember, map[string]any{"group_id": gPlat, "user": "ada@contoso.com"})

	plan, err := s.PlanTool(ctx, toolsConfig(), add)
	require.NoError(t, err)
	assert.Equal(t, "group/"+gPlat+"/user/"+uAda, plan.Target)
	assert.Equal(t, "Add Ada Lovelace (ada@contoso.com) to the Entra ID group Platform", plan.Summary)
	assert.JSONEq(t, `{"member":false}`, string(plan.Before))
	assert.JSONEq(t, `{"member":true}`, string(plan.After))
	assert.Empty(t, f.writes, "planning changes nothing")

	add.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolsConfig(), add)
	require.NoError(t, err)
	require.Len(t, f.writes, 1)
	assert.True(t, strings.HasPrefix(f.writes[0], "add "+gPlat+" "+uAda+" "), f.writes[0])
	assert.Contains(t, f.writes[0], "marmot-plugin-entraid/tools (origin "+origin+")", "the task run is in the user agent")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveMember, res.Undo.Tool)
	assert.Equal(t, map[string]any{"group_id": gPlat, "user": uAda}, res.Undo.Params)

	// Executing the same plan again is stale: Ada is a member now.
	_, err = s.ExecuteTool(ctx, toolsConfig(), add)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	undo := req(res.Undo.Tool, res.Undo.Params)
	plan, err = s.PlanTool(ctx, toolsConfig(), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, toolsConfig(), undo)
	require.NoError(t, err)
	assert.Equal(t, "remove "+gPlat+" "+uAda, f.writes[1])
	assert.Equal(t, []string{gEng, uLinus}, f.members[gPlat])
}

func TestWriteRefusals(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	cases := []struct {
		name   string
		tool   string
		params map[string]any
		code   codes.Code
	}{
		{"not writable", toolAddMember, map[string]any{"group_id": gEng, "user": uAda}, codes.PermissionDenied},
		{"dynamic", toolAddMember, map[string]any{"group_id": gAdmins, "user": uGrace}, codes.FailedPrecondition},
		{"on-premises synced", toolAddMember, map[string]any{"group_id": gSynced, "user": uAda}, codes.FailedPrecondition},
		{"microsoft 365", toolAddMember, map[string]any{"group_id": gTeam, "user": uAda}, codes.FailedPrecondition},
		{"mail-enabled security", toolAddMember, map[string]any{"group_id": gMailSec, "user": uAda}, codes.FailedPrecondition},
		{"already a member", toolAddMember, map[string]any{"group_id": gPlat, "user": uLinus}, codes.FailedPrecondition},
		{"not a member", toolRemoveMember, map[string]any{"group_id": gPlat, "user": uAda}, codes.FailedPrecondition},
		{"no such user", toolAddMember, map[string]any{"group_id": gPlat, "user": "nobody@contoso.com"}, codes.NotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := s.PlanTool(ctx, toolsConfig(), req(c.tool, c.params))
			assert.Equal(t, c.code, codeOf(err), "%v", err)
		})
	}
	assert.Empty(t, f.writes)

	// A plan whose membership moved on refuses to run.
	r := req(toolAddMember, map[string]any{"group_id": gPlat, "user": uAda})
	plan, err := s.PlanTool(ctx, toolsConfig(), r)
	require.NoError(t, err)
	f.members[gPlat] = append(f.members[gPlat], uAda)
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, toolsConfig(), r)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.writes)
}

func TestNoToolsWithoutConfig(t *testing.T) {
	f := newFake(t)
	_, err := f.source().PlanTool(context.Background(), baseConfig(), req(toolAddMember, map[string]any{"group_id": gPlat, "user": uAda}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = f.source().ExecuteTool(context.Background(), baseConfig(), req(toolListMembers, map[string]any{"group_id": gEng}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Empty(t, f.writes)
}
