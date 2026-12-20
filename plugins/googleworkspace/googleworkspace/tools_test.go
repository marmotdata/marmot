package googleworkspace

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func toolsConfig(read, write []string) pluginsdk.RawConfig {
	return testConfig(map[string]any{"tools": map[string]any{"read_groups": read, "write_groups": write}})
}

func req(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada", Origin: "task_run:1"}
}

func codeOf(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestToolSpecsAreValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestAddThenUndoRemoves(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := toolsConfig(nil, []string{"Data@example.com"})
	add := req(toolAddMember, map[string]any{"group": "data@example.com", "user": "Ada@example.com"})

	plan, err := s.PlanTool(context.Background(), cfg, add)
	require.NoError(t, err)
	assert.Equal(t, "group/data@example.com/member/ada@example.com", plan.Target)
	assert.Empty(t, f.writes, "planning wrote")

	add.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, add)
	require.NoError(t, err)
	assert.Equal(t, []string{"add " + gData + " ada@example.com MEMBER"}, f.writes)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveMember, res.Undo.Tool)

	undo := req(res.Undo.Tool, res.Undo.Params)
	plan, err = s.PlanTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, undo)
	require.NoError(t, err)
	assert.Equal(t, "remove "+gData+" ada@example.com", f.writes[1])
}

func TestWriteRefusedWhenStateChanged(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := toolsConfig(nil, []string{"data@example.com"})
	add := req(toolAddMember, map[string]any{"group": "data@example.com", "user": "ada@example.com"})
	plan, err := s.PlanTool(context.Background(), cfg, add)
	require.NoError(t, err)
	// Someone else adds Ada between plan and execute.
	f.members[gData] = append(f.members[gData], memberObj("u1", "ada@example.com", "USER", "MEMBER", "ACTIVE"))
	add.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, add)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.writes)

	// A stale precondition alone is refused too.
	rm := req(toolRemoveMember, map[string]any{"group": "data@example.com", "user": "grace@example.com"})
	rm.Precondition = "sha256:00"
	_, err = s.ExecuteTool(context.Background(), cfg, rm)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Empty(t, f.writes)
}

func TestWritesOnlyOnAllowedGroups(t *testing.T) {
	f := newFake(t)
	s := f.source()
	add := req(toolAddMember, map[string]any{"group": "eng@example.com", "user": "grace@example.com"})
	// An empty list allows nothing; a read allow-list does not allow writes.
	for _, cfg := range []pluginsdk.RawConfig{testConfig(nil), toolsConfig([]string{"eng@example.com"}, nil)} {
		_, err := s.PlanTool(context.Background(), cfg, add)
		assert.Equal(t, codes.PermissionDenied, codeOf(err))
	}
	// A group is named by its primary address: an alias of an allowed group is refused, and so is an allowed alias whose group's primary address is not allowed.
	_, err := s.PlanTool(context.Background(), toolsConfig(nil, []string{"eng@example.com"}), req(toolAddMember, map[string]any{"group": "engineering@example.com", "user": "grace@example.com"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	_, err = s.PlanTool(context.Background(), toolsConfig(nil, []string{"engineering@example.com"}), req(toolAddMember, map[string]any{"group": "engineering@example.com", "user": "grace@example.com"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))
	assert.Empty(t, f.writes)
}

func TestRemoveRefusesOwnersGroupsAndNonMembers(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := toolsConfig(nil, []string{"eng@example.com"})
	for _, user := range []string{"ada@example.com", "data@example.com", "nobody@example.com"} {
		_, err := s.PlanTool(context.Background(), cfg, req(toolRemoveMember, map[string]any{"group": "eng@example.com", "user": user}))
		assert.Equal(t, codes.FailedPrecondition, codeOf(err), user)
	}
	_, err := s.PlanTool(context.Background(), cfg, req(toolAddMember, map[string]any{"group": "eng@example.com", "user": "ada@example.com"}))
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
}

func TestListMembers(t *testing.T) {
	f := newFake(t)
	s := f.source()
	_, err := s.ExecuteTool(context.Background(), testConfig(nil), req(toolListMembers, map[string]any{"group": "eng@example.com"}))
	assert.Equal(t, codes.PermissionDenied, codeOf(err))

	res, err := s.ExecuteTool(context.Background(), toolsConfig([]string{"eng@example.com"}, nil), req(toolListMembers, map[string]any{"group": "eng@example.com", "limit": 2}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out membersOut
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, gEng, out.GroupID)
	assert.True(t, out.Truncated)
	assert.Equal(t, []memberOut{
		{Email: "ada@example.com", Type: "USER", Role: "OWNER", Status: "ACTIVE"},
		{Email: "data@example.com", Type: "GROUP", Role: "MEMBER"},
	}, out.Members)
	assert.NotContains(t, string(res.Output), "ALL_MAIL")
	for _, r := range f.requests {
		assert.NotContains(t, r, "/users/", "the list tool reads no user records")
	}
}
