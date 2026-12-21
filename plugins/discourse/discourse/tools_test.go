package discourse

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

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:a@example.com", Origin: "task_run:42"}
}

func (f *fake) toolConfig() pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{"categories": []any{"engineering"}}})
}

// write plans a tool and executes it with the plan's precondition.
func write(t *testing.T, s *Source, cfg pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err)
	return plan, res
}

func code(err error) codes.Code { return status.Code(err) }

func TestManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestCreateAndWithdraw(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	cfg := f.toolConfig()
	plan, res := write(t, s, cfg, toolReq(toolCreateTopic, map[string]any{"category": "engineering", "title": "Orders moved to the new warehouse", "text": "Ping @ada and @oncall.", "tags": "Orders,deploy,orders"}))
	assert.Equal(t, "category:1:engineering", plan.Precondition)
	require.Len(t, f.posts, 1)
	assert.Equal(t, "Ping @\u2060ada and @\u2060oncall.\n\n_Posted by a Marmot task (run 42)_", f.posts[0]["raw"])
	assert.Equal(t, []any{"orders", "deploy"}, f.posts[0]["tags"])
	assert.Equal(t, float64(1), f.posts[0]["category"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolWithdrawTopic, res.Undo.Tool)
	id := res.Undo.Params["topic_id"]

	_, undo := write(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []string{"101:closed=true", "101:visible=false"}, f.statuses)
	assert.Equal(t, true, undo.Undo.Params["restore"])
	write(t, s, cfg, toolReq(undo.Undo.Tool, undo.Undo.Params))
	assert.Equal(t, []string{"101:closed=true", "101:visible=false", "101:visible=true", "101:closed=false"}, f.statuses)

	// A receipt for another topic, or no receipt at all, is refused: withdraw_topic cannot touch topics the tools did not make.
	_, err := s.PlanTool(context.Background(), cfg, toolReq(toolWithdrawTopic, map[string]any{"topic_id": int64(12), "receipt": res.Undo.Params["receipt"]}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_ = id
}

func TestToolScope(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	ctx := context.Background()

	_, err := s.PlanTool(ctx, f.config(nil), toolReq(toolCreateTopic, map[string]any{"category": "engineering", "title": "t", "text": "x"}))
	assert.Equal(t, codes.PermissionDenied, code(err), "no tools.categories allows nothing")

	cfg := f.toolConfig()
	for _, c := range []struct {
		tool   string
		params map[string]any
		want   codes.Code
	}{
		{toolCreateTopic, map[string]any{"category": "runbooks", "title": "t", "text": "x"}, codes.PermissionDenied},
		{toolCreateTopic, map[string]any{"category": "nope", "title": "t", "text": "x"}, codes.NotFound},
		{toolReplyToTopic, map[string]any{"topic_id": int64(11), "text": "x"}, codes.PermissionDenied},
		{toolReplyToTopic, map[string]any{"topic_id": int64(17), "text": "x"}, codes.PermissionDenied},
		{toolReplyToTopic, map[string]any{"topic_id": int64(16), "text": "x"}, codes.PermissionDenied},
		{toolReplyToTopic, map[string]any{"topic_id": int64(999), "text": "x"}, codes.NotFound},
		{toolSetTopicTags, map[string]any{"topic_id": int64(15), "tags": "x"}, codes.PermissionDenied},
		{toolSetTopicTags, map[string]any{"topic_id": int64(10), "tags": "a,b,c,d,e,f,g,h,i,j,k"}, codes.InvalidArgument},
	} {
		_, err := s.PlanTool(ctx, cfg, toolReq(c.tool, c.params))
		assert.Equal(t, c.want, code(err), "%s %v: %v", c.tool, c.params, err)
	}
	assert.Empty(t, f.posts)
}

func TestReply(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	cfg := f.toolConfig()
	plan, res := write(t, s, cfg, toolReq(toolReplyToTopic, map[string]any{"topic_id": int64(10), "text": "Done, @everyone."}))
	assert.NotEmpty(t, plan.Warnings)
	assert.Nil(t, res.Undo)
	require.Len(t, f.posts, 1)
	assert.Equal(t, float64(10), f.posts[0]["topic_id"])
	assert.Equal(t, "Done, @\u2060everyone.\n\n_Posted by a Marmot task (run 42)_", f.posts[0]["raw"])

	// A plan made before the topic closed no longer runs.
	req := toolReq(toolReplyToTopic, map[string]any{"topic_id": int64(10), "text": "x"})
	plan, err := s.PlanTool(context.Background(), cfg, req)
	require.NoError(t, err)
	f.topic(10).closed = true
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestSetTagsAndUndo(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	cfg := f.toolConfig()
	req := toolReq(toolSetTopicTags, map[string]any{"topic_id": int64(10), "tags": "runbook,orders"})
	plan, res := write(t, s, cfg, req)
	assert.Equal(t, "tags:10:orders", plan.Precondition)
	assert.Equal(t, []string{"runbook", "orders"}, f.topic(10).tags)
	assert.Equal(t, map[string]any{"topic_id": int64(10), "tags": "orders"}, res.Undo.Params)

	// The first plan is stale now the tags changed.
	req.Precondition = plan.Precondition
	_, err := s.ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))

	write(t, s, cfg, toolReq(res.Undo.Tool, res.Undo.Params))
	assert.Equal(t, []string{"orders"}, f.topic(10).tags)

	write(t, s, cfg, toolReq(toolSetTopicTags, map[string]any{"topic_id": int64(10), "tags": ""}))
	assert.Empty(t, f.topic(10).tags)
}

func TestSearchTopics(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	cfg := f.toolConfig()
	res, err := s.ExecuteTool(context.Background(), cfg, toolReq(toolSearchTopics, map[string]any{"query": "orders in:personal @ada #staff"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Topics []searchHit `json:"topics"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	// Deploying orders is in Runbooks, which the runner does not allow; the operators never reach the forum.
	require.Len(t, out.Topics, 1)
	assert.Equal(t, searchHit{TopicID: 10, Title: "Orders service", Category: "engineering", Tags: []string{"orders"}, URL: f.url() + "/t/orders-service/10", Extract: "Blurb of Orders service"}, out.Topics[0])
	assert.Equal(t, 1, f.callsTo("GET /search.json?q=orders"))
	assert.NotContains(t, string(res.Output), trapPM)

	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolSearchTopics, map[string]any{"query": "in:messages"}))
	assert.Equal(t, codes.InvalidArgument, code(err))
	_, err = s.ExecuteTool(context.Background(), cfg, toolReq(toolSearchTopics, map[string]any{"query": "orders", "category": "runbooks"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}
