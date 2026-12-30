package okta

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
	cfg["tools"] = map[string]any{"read_groups": []string{gEng}, "write_groups": []string{gPlat, gAD}}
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
	assert.True(t, out.Truncated)
	assert.Equal(t, []personOut{
		{ID: uAda, Email: "ada@acme.com", DisplayName: "Ada Lovelace", Status: "ACTIVE"},
		{ID: uGrace, Email: "grace@acme.com", DisplayName: "Rear Admiral Hopper", Status: "ACTIVE"},
	}, out.Members)
	assert.NotContains(t, string(res.Output), "770000770077")

	// A write group can be read; any other cannot.
	_, err = s.ExecuteTool(context.Background(), toolsConfig(), req(toolListMembers, map[string]any{"group_id": gPlat}))
	require.NoError(t, err)
	_, err = s.ExecuteTool(context.Background(), toolsConfig(), req(toolListMembers, map[string]any{"group_id": gAdmins}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Zero(t, f.requested("GET /api/v1/groups/"+gAdmins))
}

func TestAddAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	add := req(toolAddMember, map[string]any{"group_id": gPlat, "user": "ada@acme.com"})

	plan, err := s.PlanTool(ctx, toolsConfig(), add)
	require.NoError(t, err)
	assert.Equal(t, "group/"+gPlat+"/user/"+uAda, plan.Target)
	assert.Equal(t, "Add Ada Lovelace (ada@acme.com) to the Okta group Platform", plan.Summary)
	assert.JSONEq(t, `{"member":false}`, string(plan.Before))
	assert.JSONEq(t, `{"member":true}`, string(plan.After))
	assert.Empty(t, f.writes, "planning changes nothing")

	add.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, toolsConfig(), add)
	require.NoError(t, err)
	require.Len(t, f.writes, 1)
	assert.True(t, strings.HasPrefix(f.writes[0], "add "+gPlat+" "+uAda+" "))
	assert.Contains(t, f.writes[0], "marmot-plugin-okta/tools (origin "+origin+")", "the task run is in the user agent Okta logs")
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveMember, res.Undo.Tool)
	assert.Equal(t, map[string]any{"group_id": gPlat, "user": uAda}, res.Undo.Params)

	// Executing the same plan again is stale: Ada is a member now.
	_, err = s.ExecuteTool(ctx, toolsConfig(), add)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))

	undo := req(res.Undo.Tool, res.Undo.Params)
	plan, err = s.PlanTool(ctx, toolsConfig(), undo)
	require.NoError(t, err)
	assert.Equal(t, []string{"group rules that assign this group may add the user back: Engineers to Platform"}, plan.Warnings)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, toolsConfig(), undo)
	require.NoError(t, err)
	assert.Equal(t, "remove "+gPlat+" "+uAda, f.writes[1])
	assert.Equal(t, []string{uLinus}, f.members[gPlat])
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
		{"app group", toolAddMember, map[string]any{"group_id": gAD, "user": uAda}, codes.FailedPrecondition},
		{"already a member", toolAddMember, map[string]any{"group_id": gPlat, "user": uLinus}, codes.FailedPrecondition},
		{"deactivated", toolAddMember, map[string]any{"group_id": gPlat, "user": uRetired}, codes.FailedPrecondition},
		{"not a member", toolRemoveMember, map[string]any{"group_id": gPlat, "user": uAda}, codes.FailedPrecondition},
		{"no such user", toolAddMember, map[string]any{"group_id": gPlat, "user": "nobody@acme.com"}, codes.NotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := s.PlanTool(ctx, toolsConfig(), req(c.tool, c.params))
			assert.Equal(t, c.code, codeOf(err), "%v", err)
		})
	}
	assert.Empty(t, f.writes)

	// A plan whose user's state moved on refuses to run.
	r := req(toolAddMember, map[string]any{"group_id": gPlat, "user": uAda})
	plan, err := s.PlanTool(ctx, toolsConfig(), r)
	require.NoError(t, err)
	f.members[gPlat] = append(f.members[gPlat], uAda)
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, toolsConfig(), r)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.writes)
}

func TestNoWritesWithoutConfig(t *testing.T) {
	f := newFake(t)
	_, err := f.source().PlanTool(context.Background(), baseConfig(), req(toolAddMember, map[string]any{"group_id": gPlat, "user": uAda}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = f.source().ExecuteTool(context.Background(), baseConfig(), req(toolListMembers, map[string]any{"group_id": gEng}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
}
