package azuredevops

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

const (
	origin  = "task_run:0f3c5d2e-1b2a-4c3d-9e8f-7a6b5c4d3e2f"
	actor   = "user:ada@example.com"
	rAPI    = "/contoso/Retail/_apis"
	ordersR = rAPI + "/git/repositories/" + ordersID
)

func toolConfig() pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"organization": testOrg, "token": testPAT, "marmot_url": "https://marmot.example.com", "tools": map[string]any{
		"repos": []any{"Retail/orders-service"}, "projects": []any{"Retail"}, "pipelines": []any{"Retail/7"},
	}}
	return cfg
}

func req(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: actor, Origin: origin}
}

func plan(t *testing.T, f *fake, cfg pluginsdk.RawConfig, r pluginsdk.ToolRequest) *pluginsdk.ToolPlan {
	t.Helper()
	_, err := pluginsdk.CheckToolRequest(ToolSpecs(), r, false)
	require.NoError(t, err)
	p, err := f.source().PlanTool(context.Background(), cfg, r)
	require.NoError(t, err)
	return p
}

func execute(t *testing.T, f *fake, cfg pluginsdk.RawConfig, r pluginsdk.ToolRequest, precondition string) *pluginsdk.ToolResult {
	t.Helper()
	r.Precondition = precondition
	res, err := f.source().ExecuteTool(context.Background(), cfg, r)
	require.NoError(t, err)
	return res
}

func code(err error) codes.Code {
	s, _ := status.FromError(err)
	return s.Code()
}

func TestManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	assert.Len(t, ToolSpecs(), 14)
}

func prParams(path, old, new string) map[string]any {
	return map[string]any{"project": "Retail", "repo": "orders-service", "title": "Describe orders", "body": "Fills in the description.", "path_1": path, "old_1": old, "new_1": new}
}

func TestOpenPullRequest(t *testing.T) {
	f := newFake(t)
	f.routes["POST "+ordersR+"/pushes"] = map[string]any{"commits": []any{map[string]any{"commitId": "3333333333333333333333333333333333333333"}}}
	f.routes["POST "+ordersR+"/pullrequests"] = map[string]any{"pullRequestId": 41, "status": "active"}
	r := req(toolOpenPullRequest, prParams("models/orders.yml", "Old text", "Every order placed online"))

	p := plan(t, f, toolConfig(), r)
	assert.Equal(t, baseSHA, p.Precondition)
	assert.Contains(t, p.Diff, "-    description: Old text\n+    description: Every order placed online\n")
	assert.Contains(t, p.Summary, "Retail/orders-service")
	assert.False(t, f.called("POST"), "a plan changes nothing")

	res := execute(t, f, toolConfig(), r, p.Precondition)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolAbandonPullRequest, res.Undo.Tool)
	assert.Equal(t, int64(41), res.Undo.Params["number"])

	var push struct {
		RefUpdates []map[string]string `json:"refUpdates"`
		Commits    []struct {
			Comment string           `json:"comment"`
			Changes []map[string]any `json:"changes"`
		} `json:"commits"`
	}
	require.NoError(t, json.Unmarshal([]byte(f.bodies["POST "+ordersR+"/pushes"]), &push))
	assert.Regexp(t, `^refs/heads/marmot/describe-orders-[0-9a-f]{8}$`, push.RefUpdates[0]["name"])
	assert.Equal(t, baseSHA, push.RefUpdates[0]["oldObjectId"])
	assert.Contains(t, push.Commits[0].Comment, "Marmot-Origin: "+origin)
	assert.Equal(t, "/models/orders.yml", push.Commits[0].Changes[0]["item"].(map[string]any)["path"])
	assert.Contains(t, push.Commits[0].Changes[0]["newContent"].(map[string]any)["content"], "Every order placed online")

	var pr map[string]any
	require.NoError(t, json.Unmarshal([]byte(f.bodies["POST "+ordersR+"/pullrequests"]), &pr))
	assert.Equal(t, "refs/heads/main", pr["targetRefName"])
	assert.Contains(t, pr["description"], "Fills in the description.")
	assert.Contains(t, pr["description"], "[View the task run](https://marmot.example.com/tasks/runs/0f3c5d2e-1b2a-4c3d-9e8f-7a6b5c4d3e2f)")
	assert.Contains(t, pr["description"], commentMarker)
}

func TestOpenPullRequestRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg    pluginsdk.RawConfig
		params map[string]any
		code   codes.Code
		msg    string
	}{
		"pipeline file":     {params: prParams("azure-pipelines.yml", "- main", "- develop"), code: codes.PermissionDenied, msg: "pipeline definition"},
		"pipeline template": {params: prParams("templates/build.yml", "make", "make all"), code: codes.PermissionDenied, msg: "pipeline definition"},
		"repo not allowed":  {params: map[string]any{"project": "Retail", "repo": "dbt-models", "title": "x", "path_1": "a", "old_1": "b", "new_1": "c"}, code: codes.PermissionDenied, msg: "tools.repos"},
		"text not found":    {params: prParams("models/orders.yml", "missing", "x"), code: codes.FailedPrecondition, msg: "occurs 0 times"},
		"missing file":      {params: prParams("models/none.yml", "a", "b"), code: codes.FailedPrecondition, msg: "edits existing files only"},
		"traversal":         {params: prParams("models/../../etc/passwd", "a", "b"), code: codes.InvalidArgument, msg: "plain path"},
		"too many edits": {
			cfg: pluginsdk.RawConfig{"organization": testOrg, "token": testPAT, "tools": map[string]any{"repos": []any{"Retail/orders-service"}, "max_edits": 1}},
			params: func() map[string]any {
				p := prParams("models/orders.yml", "Old", "New")
				p["path_2"], p["old_2"], p["new_2"] = "models/orders.yml", "text", "words"
				return p
			}(),
			msg: "tools.max_edits",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			cfg := tc.cfg
			if cfg == nil {
				cfg = toolConfig()
			}
			_, err := f.source().PlanTool(context.Background(), cfg, req(toolOpenPullRequest, tc.params))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.msg)
			if tc.code != codes.OK {
				assert.Equal(t, tc.code, code(err))
			}
		})
	}
}

func TestOpenPullRequestAllowsCIWhenAsked(t *testing.T) {
	f := newFake(t)
	cfg := toolConfig()
	cfg["tools"].(map[string]any)["allow_ci_changes"] = true
	p := plan(t, f, cfg, req(toolOpenPullRequest, prParams("templates/build.yml", "make", "make all")))
	assert.Contains(t, p.Diff, "+  - script: make all")
}

func TestOpenPullRequestStale(t *testing.T) {
	f := newFake(t)
	r := req(toolOpenPullRequest, prParams("models/orders.yml", "Old text", "New text"))
	r.Precondition = "0000000000000000000000000000000000000000"
	_, err := f.source().ExecuteTool(context.Background(), toolConfig(), r)
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.False(t, f.called("POST"))
}

func TestOpenPullRequestFingerprint(t *testing.T) {
	f := newFake(t)
	params := prParams("models/orders.yml", "Old text", "New text")
	params["fingerprint"] = "orders-desc-1"
	f.routes["GET "+ordersR+"/pullrequests"] = list(map[string]any{"pullRequestId": 40, "status": "active", "sourceRefName": "refs/heads/marmot/describe-orders-orders-desc-1"})
	p := plan(t, f, toolConfig(), req(toolOpenPullRequest, params))
	assert.Contains(t, p.Summary, "already proposes")

	f.routes["GET "+ordersR+"/pullrequests"] = list(map[string]any{"pullRequestId": 40, "status": "abandoned"})
	_, err := f.source().PlanTool(context.Background(), toolConfig(), req(toolOpenPullRequest, params))
	require.ErrorContains(t, err, "already decided")
}

func TestAbandonPullRequest(t *testing.T) {
	f := newFake(t)
	f.routes["GET "+ordersR+"/pullrequests/41"] = map[string]any{"pullRequestId": 41, "status": "active", "title": "Describe orders", "sourceRefName": "refs/heads/marmot/describe-orders-1a2b3c4d"}
	f.routes["PATCH "+ordersR+"/pullrequests/41"] = map[string]any{"pullRequestId": 41, "status": "abandoned"}
	r := req(toolAbandonPullRequest, map[string]any{"project": "Retail", "repo": "orders-service", "number": int64(41)})
	p := plan(t, f, toolConfig(), r)
	res := execute(t, f, toolConfig(), r, p.Precondition)
	assert.JSONEq(t, `{"status":"abandoned"}`, f.bodies["PATCH "+ordersR+"/pullrequests/41"])
	assert.Equal(t, toolReactivatePullRequest, res.Undo.Tool)

	// Pull request 12 is from a person's branch.
	_, err := f.source().PlanTool(context.Background(), toolConfig(), req(toolAbandonPullRequest, map[string]any{"project": "Retail", "repo": "orders-service", "number": int64(12)}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestCommentAndDelete(t *testing.T) {
	f := newFake(t)
	f.routes["POST "+ordersR+"/pullRequests/12/threads"] = map[string]any{"id": 5, "comments": []any{map[string]any{"id": 1}}}
	r := req(toolComment, map[string]any{"project": "Retail", "repo": "orders-service", "number": int64(12), "body": "orders.amount has no tests"})
	p := plan(t, f, toolConfig(), r)
	res := execute(t, f, toolConfig(), r, p.Precondition)
	assert.Contains(t, f.bodies["POST "+ordersR+"/pullRequests/12/threads"], "orders.amount has no tests")
	require.NotNil(t, res.Undo)
	assert.Equal(t, map[string]any{"project": "Retail", "repo": "orders-service", "number": int64(12), "thread_id": int64(5), "comment_id": int64(1)}, res.Undo.Params)

	posted := "orders.amount has no tests" + footer("Posted", "", origin)
	thread := func(author string) map[string]any {
		return map[string]any{"id": 5, "comments": []any{map[string]any{"id": 1, "content": posted, "author": map[string]any{"id": author, "displayName": author}, "lastContentUpdatedDate": "2026-02-02T00:00:00Z"}}}
	}
	f.routes["GET "+ordersR+"/pullRequests/12/threads/5"] = thread("marmot-sp")
	f.routes["DELETE "+ordersR+"/pullRequests/12/threads/5/comments/1"] = map[string]any{}
	del := req(toolDeleteComment, res.Undo.Params)
	p = plan(t, f, toolConfig(), del)
	res = execute(t, f, toolConfig(), del, p.Precondition)
	assert.True(t, f.called("DELETE "+ordersR+"/pullRequests/12/threads/5/comments/1"))
	assert.Equal(t, "orders.amount has no tests", res.Undo.Params["body"])

	f.routes["GET "+ordersR+"/pullRequests/12/threads/5"] = thread("someone-else")
	_, err := f.source().PlanTool(context.Background(), toolConfig(), del)
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func TestWorkItemTags(t *testing.T) {
	f := newFake(t)
	f.routes["GET "+rAPI+"/wit/workitems/77"] = map[string]any{"id": 77, "rev": 4, "fields": map[string]any{"System.TeamProject": "Retail", "System.Tags": "data; urgent", "System.Title": "Orders late"}}
	f.routes["PATCH "+rAPI+"/wit/workitems/77"] = map[string]any{"id": 77, "rev": 5, "fields": map[string]any{"System.Tags": "data; urgent; marmot"}}
	r := req(toolAddTag, map[string]any{"project": "Retail", "id": int64(77), "tag": "marmot"})
	p := plan(t, f, toolConfig(), r)
	assert.Equal(t, "rev:4", p.Precondition)
	res := execute(t, f, toolConfig(), r, p.Precondition)
	assert.JSONEq(t, `[{"op":"test","path":"/rev","value":4},{"op":"add","path":"/fields/System.Tags","value":"data; urgent; marmot"}]`, f.bodies["PATCH "+rAPI+"/wit/workitems/77"])
	assert.Equal(t, "application/json-patch+json", f.ctypes["PATCH "+rAPI+"/wit/workitems/77"])
	assert.Equal(t, toolRemoveTag, res.Undo.Tool)

	_, err := f.source().PlanTool(context.Background(), toolConfig(), req(toolAddTag, map[string]any{"project": "Retail", "id": int64(77), "tag": "URGENT"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))

	p = plan(t, f, toolConfig(), req(toolRemoveTag, map[string]any{"project": "Retail", "id": int64(77), "tag": "urgent"}))
	assert.Contains(t, p.Diff, "+ tags: data\n")

	cfg := toolConfig()
	cfg["tools"] = map[string]any{}
	_, err = f.source().PlanTool(context.Background(), cfg, r)
	assert.Equal(t, codes.PermissionDenied, code(err))
}

func runReq(params ...string) pluginsdk.ToolRequest {
	p := map[string]any{"project": "Retail", "pipeline_id": int64(7)}
	for i := 0; i+1 < len(params); i += 2 {
		n := i/2 + 1
		p["param_"+itoa(n)+"_name"] = params[i]
		p["param_"+itoa(n)+"_value"] = params[i+1]
	}
	return req(toolRunPipeline, p)
}

func TestRunPipeline(t *testing.T) {
	f := newFake(t)
	f.routes["GET "+rAPI+"/build/builds"] = list()
	f.routes["POST "+rAPI+"/pipelines/7/runs"] = map[string]any{"id": 501, "state": "inProgress"}
	r := runReq("environment", "production", "dryRun", "false")
	p := plan(t, f, toolConfig(), r)
	assert.Contains(t, p.Summary, "orders-ci on main")
	res := execute(t, f, toolConfig(), r, p.Precondition)
	assert.Nil(t, res.Undo)
	assert.JSONEq(t, `{"resources":{"repositories":{"self":{"refName":"refs/heads/main"}}},"templateParameters":{"environment":"production","dryRun":"false"}}`, f.bodies["POST "+rAPI+"/pipelines/7/runs"])
}

func TestRunPipelineRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		r   pluginsdk.ToolRequest
		msg string
	}{
		"value not allowed": {r: runReq("environment", "qa"), msg: "takes one of"},
		"not a boolean":     {r: runReq("dryRun", "yes"), msg: "boolean"},
		"undeclared":        {r: runReq("region", "eu"), msg: "declares no parameter"},
		"not scalar":        {r: runReq("steps", "[]"), msg: "cannot set"},
		"twice":             {r: runReq("dryRun", "true", "dryRun", "false"), msg: "twice"},
		"not allowed":       {r: req(toolRunPipeline, map[string]any{"project": "Retail", "pipeline_id": int64(8)}), msg: "tools.pipelines"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.routes["GET "+rAPI+"/build/builds"] = list()
			_, err := f.source().PlanTool(context.Background(), toolConfig(), tc.r)
			require.ErrorContains(t, err, tc.msg)
		})
	}
	t.Run("already running", func(t *testing.T) {
		f := newFake(t)
		f.routes["GET "+rAPI+"/build/builds"] = list(map[string]any{"id": 500, "status": "inProgress"})
		_, err := f.source().PlanTool(context.Background(), toolConfig(), runReq())
		require.ErrorContains(t, err, "already has run 500")
		assert.Equal(t, codes.FailedPrecondition, code(err))
	})
}

func TestCancelRun(t *testing.T) {
	f := newFake(t)
	f.routes["GET "+rAPI+"/build/builds/500"] = map[string]any{"id": 500, "buildNumber": "20260201.1", "status": "inProgress", "startTime": "2026-02-01T00:00:00Z", "sourceBranch": "refs/heads/main", "definition": ref7(7, "orders-ci")}
	f.routes["PATCH "+rAPI+"/build/builds/500"] = map[string]any{"id": 500, "status": "cancelling"}
	r := req(toolCancelRun, map[string]any{"project": "Retail", "run_id": int64(500)})
	p := plan(t, f, toolConfig(), r)
	execute(t, f, toolConfig(), r, p.Precondition)
	assert.JSONEq(t, `{"status":"cancelling"}`, f.bodies["PATCH "+rAPI+"/build/builds/500"])

	f.routes["GET "+rAPI+"/build/builds/500"] = map[string]any{"id": 500, "status": "completed", "definition": ref7(7, "orders-ci")}
	_, err := f.source().PlanTool(context.Background(), toolConfig(), r)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func readOutput(t *testing.T, f *fake, r pluginsdk.ToolRequest) map[string]any {
	t.Helper()
	_, err := pluginsdk.CheckToolRequest(ToolSpecs(), r, true)
	require.NoError(t, err)
	res, err := f.source().ExecuteTool(context.Background(), pluginsdk.RawConfig{"organization": testOrg, "token": testPAT}, r)
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out
}

func TestReads(t *testing.T) {
	f := newFake(t)
	out := readOutput(t, f, req(toolReadFile, map[string]any{"project": "Retail", "repo": "orders-service", "path": "README.md"}))
	assert.Equal(t, "# Orders service\n", out["content"])
	assert.Equal(t, "main", out["ref"])

	f.routes["GET "+ordersR+"/pullRequests/12/threads"] = list(map[string]any{"id": 5, "status": "active", "comments": []any{
		map[string]any{"id": 1, "content": "Looks good", "author": map[string]any{"displayName": "Grace"}},
		map[string]any{"id": 2, "content": "voted", "commentType": "system"},
	}})
	out = readOutput(t, f, req(toolReadPullRequest, map[string]any{"project": "Retail", "repo": "orders-service", "number": int64(12)}))
	assert.Equal(t, "Add refunds", out["title"])
	assert.Len(t, out["comments"], 1)
	assert.Equal(t, "approved", out["reviewers"].([]any)[0].(map[string]any)["vote"])

	f.routes["GET "+rAPI+"/wit/workitems/77"] = map[string]any{"id": 77, "rev": 4, "fields": map[string]any{"System.TeamProject": "Retail", "System.Title": "Orders late", "System.Tags": "data", "System.AssignedTo": map[string]any{"displayName": "Ada"}}}
	out = readOutput(t, f, req(toolReadWorkItem, map[string]any{"project": "Retail", "id": int64(77)}))
	assert.Equal(t, "Ada", out["assigned_to"])
	assert.Equal(t, []any{"data"}, out["tags"])

	f.routes["GET "+rAPI+"/build/builds/500"] = map[string]any{"id": 500, "status": "completed", "result": "failed", "definition": ref7(7, "orders-ci")}
	f.routes["GET "+rAPI+"/build/builds/500/timeline"] = map[string]any{"records": []any{
		map[string]any{"name": "Run tests", "type": "Task", "result": "failed", "issues": []any{map[string]any{"type": "error", "message": "3 tests failed"}}},
		map[string]any{"name": "Checkout", "type": "Task", "result": "succeeded"},
	}}
	out = readOutput(t, f, req(toolGetRun, map[string]any{"project": "Retail", "run_id": int64(500)}))
	assert.Equal(t, []any{map[string]any{"name": "Run tests", "type": "Task", "errors": []any{"3 tests failed"}}}, out["failed_steps"])

	f.routes["GET "+rAPI+"/build/builds"] = list(map[string]any{"id": 500, "result": "failed"}, map[string]any{"id": 499, "result": "succeeded"})
	out = readOutput(t, f, req(toolListRuns, map[string]any{"project": "Retail", "pipeline_id": int64(7), "limit": int64(1)}))
	assert.Len(t, out["runs"], 1)
	assert.True(t, f.calledWith("GET "+rAPI+"/build/builds?", "%24top=1&", "definitions=7", "queryOrder=queueTimeDescending"))
}

func TestPublicRoot(t *testing.T) {
	assert.Equal(t, "https://marmot.example.com", publicRoot("https://marmot.example.com/"))
	for _, bad := range []string{"http://marmot.example.com", "https://marmot.example.com/x", "https://a@b", "https://x)[y](z"} {
		assert.Empty(t, publicRoot(bad), bad)
	}
}
