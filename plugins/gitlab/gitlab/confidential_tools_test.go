package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

const hiddenIssue = `"iid": 3, "title": "Hidden title", "state": "opened", "created_at": "2026-12-01T10:01:00.000Z", "updated_at": "2026-12-01T10:01:00.000Z", "web_url": "https://gitlab.example.com/hidden"`

func TestToolsAnswerForAConfidentialIssueAsForNone(t *testing.T) {
	const project = "acme/data/pipelines"
	for name, issue := range map[string]string{"confidential": `{` + hiddenIssue + `, "confidential": true}`, "unmarked": `{` + hiddenIssue + `}`} {
		t.Run(name, func(t *testing.T) {
			s := newStub(t)
			s.raw("GET /api/v4/projects/7/issues/3", 200, issue)
			e := s.engine(t, allowAll)
			proof := receipt(testToken, e.host, 7, 3)
			for tool, params := range map[string]map[string]any{
				toolCommentIssue: {"project": project, "iid": int64(3), "body": "x"},
				toolCloseIssue:   {"project": project, "iid": int64(3), "receipt": proof},
				toolReopenIssue:  {"project": project, "iid": int64(3), "receipt": proof},
			} {
				_, hidden := e.Plan(context.Background(), request(tool, params))
				require.Error(t, hidden, tool)
				s.raw("GET /api/v4/projects/7/issues/3", 404, `{"message": "404 Not found"}`)
				_, absent := e.Plan(context.Background(), request(tool, params))
				s.raw("GET /api/v4/projects/7/issues/3", 200, issue)
				require.Error(t, absent, tool)
				assert.Equal(t, absent.Error(), hidden.Error(), tool)
				assert.Equal(t, codes.NotFound, codeOf(hidden), tool)
				assert.ErrorContains(t, hidden, "the connection may lack a permission", tool)
				assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see", tool)
			}
		})
	}
}

func TestTheRunThatOpenedAConfidentialIssueMayFinishIt(t *testing.T) {
	const project = "acme/data/pipelines"
	s := newStub(t)
	e := s.engine(t, allowAll)
	mine := request(toolCommentIssue, map[string]any{"project": project, "iid": int64(3), "body": "x"})
	try := func(author, me int, origin string) error {
		is, err := json.Marshal(map[string]any{"iid": 3, "state": "opened", "confidential": true, "author": map[string]any{"id": author}, "description": "x" + footer(e.config.marmotRoot(), mine.Origin)})
		require.NoError(t, err)
		s.raw("GET /api/v4/projects/7/issues/3", 200, string(is))
		s.raw("GET /api/v4/user", 200, fmt.Sprintf(`{"id": %d}`, me))
		for _, req := range []pluginsdk.ToolRequest{mine, request(toolCloseIssue, map[string]any{"project": project, "iid": int64(3), "receipt": receipt(testToken, e.host, 7, 3)})} {
			req.Origin = origin
			if _, err = e.Plan(context.Background(), req); err != nil {
				return err
			}
		}
		return nil
	}
	assert.NoError(t, try(99, 99, mine.Origin))
	assert.Equal(t, codes.NotFound, codeOf(try(99, 99, pluginsdk.TaskRunOrigin+"another-run")))
	assert.Equal(t, codes.NotFound, codeOf(try(5, 99, mine.Origin)), "somebody else wrote it and copied the footer")
}

func TestAFindingWhoseIssueWasMadeConfidentialIsNotToldOf(t *testing.T) {
	s := newStub(t)
	s.raw("GET /api/v4/user", 200, `{"id": 99}`)
	s.raw("GET /api/v4/projects/7/issues", 200, `[{`+hiddenIssue+`, "confidential": true, "author": {"id": 99}, "description": "x\n<!-- created-by: marmot -->\n<!-- marmot-issue: orders-stale-1 -->"}]`)
	_, err := s.engine(t, allowAll).Plan(context.Background(), request(toolOpenIssue, map[string]any{"project": "acme/data/pipelines", "title": "t", "fingerprint": "orders-stale-1"}))
	require.Error(t, err, "a second issue would open to everyone what somebody made confidential")
	assert.NotContains(t, err.Error(), "#3")
	assert.NotContains(t, err.Error(), "idden")
}

func TestTheIssueTriggerLeavesOutConfidentialIssues(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	setClock(t, &now)
	s := newStub(t)
	s.raw("GET /api/v4/projects/7/issues", 200, `[{`+hiddenIssue+`, "confidential": true}, {`+hiddenIssue+`}, {"iid": 5, "title": "Open", "confidential": false, "created_at": "2026-12-01T10:01:00.000Z"}]`)
	w, events := startWatch(t, s, triggerIssueOpened, map[string]any{"projects": []any{"acme/data/pipelines"}})
	require.NoError(t, w.poll(context.Background()))
	assert.Contains(t, s.query["GET /api/v4/projects/7/issues"], "confidential=false")
	require.Len(t, *events, 1)
	assert.Equal(t, "5", (*events)[0].Target.Name)
}
