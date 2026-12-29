package gitlab

import (
	"context"
	"testing"
	"time"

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
			}
		})
	}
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
