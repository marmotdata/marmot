package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the tool and trigger manifests survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "gitea", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 16)
	assert.Len(t, meta.Triggers, 2)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"url": "https://git.example.com", "owner": "analytics", "token": "4f1c0b8e"})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"url": "http://git.example.com", "owner": "analytics", "token": "4f1c0b8e"})
	assert.Error(t, err)
}

// TestToolsAgainstARealServer runs a read and a reversible write through the built binary against a real Gitea or Forgejo. It needs GITEA_TEST_URL, GITEA_TEST_TOKEN (a token that can write issues), GITEA_TEST_OWNER, GITEA_TEST_REPO and GITEA_TEST_ISSUE, an open issue in that repository; the E2E fixture in test/e2e/plugins/gitea seeds one.
func TestToolsAgainstARealServer(t *testing.T) {
	env := map[string]string{}
	for _, k := range []string{"GITEA_TEST_URL", "GITEA_TEST_TOKEN", "GITEA_TEST_OWNER", "GITEA_TEST_REPO", "GITEA_TEST_ISSUE"} {
		env[k] = os.Getenv(k)
		if env[k] == "" {
			t.Skipf("set %s to run the tools against a real server", k)
		}
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")
	repo := env["GITEA_TEST_REPO"]
	cfg := pluginsdk.RawConfig{
		"url": env["GITEA_TEST_URL"], "owner": env["GITEA_TEST_OWNER"], "token": env["GITEA_TEST_TOKEN"],
		"tools": map[string]any{"repos": []any{repo}},
	}
	var number int64
	require.NoError(t, json.Unmarshal([]byte(env["GITEA_TEST_ISSUE"]), &number))
	req := func(tool string, params map[string]any) pluginsdk.ToolRequest {
		return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:e2e@example.com", Origin: "task_run:0f8fad5b-d9cb-469f-a165-70867728950e"}
	}

	// A read: the issue, with its comments.
	read, err := bin.ExecuteTool(ctx, cfg, req("read_issue", map[string]any{"repo": repo, "number": number}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	var issue struct {
		Number   int64            `json:"number"`
		State    string           `json:"state"`
		Comments []map[string]any `json:"comments"`
	}
	require.NoError(t, json.Unmarshal(read.Output, &issue))
	assert.Equal(t, number, issue.Number)
	assert.Equal(t, "open", issue.State)
	before := len(issue.Comments)

	// A write and its undo: comment, then delete the comment.
	comment := req("comment_on_issue", map[string]any{"repo": repo, "number": number, "body": "Checked against orders_daily."})
	plan, err := bin.PlanTool(ctx, cfg, comment)
	require.NoError(t, err)
	comment.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, cfg, comment)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, "delete_issue_comment", done.Undo.Tool)

	read, err = bin.ExecuteTool(ctx, cfg, req("read_issue", map[string]any{"repo": repo, "number": number}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(read.Output, &issue))
	require.Len(t, issue.Comments, before+1)
	body, _ := issue.Comments[before]["body"].(string)
	assert.True(t, strings.HasPrefix(body, "Checked against orders_daily."), body)
	assert.Contains(t, body, "<!-- created-by: marmot -->")

	undo := req(done.Undo.Tool, done.Undo.Params)
	plan, err = bin.PlanTool(ctx, cfg, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, cfg, undo)
	require.NoError(t, err)

	read, err = bin.ExecuteTool(ctx, cfg, req("read_issue", map[string]any{"repo": repo, "number": number}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(read.Output, &issue))
	assert.Len(t, issue.Comments, before)
}
