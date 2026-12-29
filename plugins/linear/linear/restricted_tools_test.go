package linear

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// sameRefusal checks that an issue of a private team is refused in the words for one that is not there.
func sameRefusal(t *testing.T, hidden, absent error, hiddenID, absentID string) {
	t.Helper()
	require.Error(t, hidden)
	require.Error(t, absent)
	assert.Equal(t, codes.NotFound, code(hidden))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, "X"), strings.ReplaceAll(hidden.Error(), hiddenID, "X"))
}

func TestToolsAnswerForAPrivateTeamAsForNone(t *testing.T) {
	for name, visibility := range map[string]any{"private": "private", "inside a private team": "restricted", "not sent": nil} {
		t.Run(name, func(t *testing.T) {
			w := newWorkspace(t)
			w.visibility = map[string]any{"OPS": visibility}
			w.relations = []fakeRelation{{ID: "r-1", From: "i-1", To: "i-3", Type: "related"}, {ID: "r-2", From: "i-1", To: "i-2", Type: "related"}}
			s := &Source{endpoint: w.srv.URL}
			get := func(config pluginsdk.RawConfig, id string) (string, error) {
				res, err := s.ExecuteTool(context.Background(), config, toolReq(toolGetIssue, map[string]any{"issue": id}))
				if err != nil {
					return "", err
				}
				return string(res.Output), nil
			}
			_, hidden := get(toolConfig("ENG"), "OPS-1")
			_, absent := get(toolConfig("ENG"), "OPS-9")
			sameRefusal(t, hidden, absent, "OPS-1", "OPS-9")

			out, err := get(toolConfig("ENG"), "ENG-1")
			require.NoError(t, err)
			assert.NotContains(t, out, "OPS-1", "a relation")
			assert.Contains(t, out, "ENG-2")

			_, hidden = s.PlanTool(context.Background(), toolConfig("ENG"), toolReq(toolSetPriority, map[string]any{"issue": "OPS-1", "priority": "low"}))
			_, absent = s.PlanTool(context.Background(), toolConfig("ENG"), toolReq(toolSetPriority, map[string]any{"issue": "OPS-9", "priority": "low"}))
			sameRefusal(t, hidden, absent, "OPS-1", "OPS-9")

			for how, config := range map[string]pluginsdk.RawConfig{"teams": {"token": testAPIKey, "teams": []string{"ops"}}, "tools.teams": toolConfig("OPS")} {
				_, err := get(config, "OPS-1")
				assert.NoError(t, err, "named in "+how)
			}
		})
	}
}

func TestAProjectOfPrivateTeamsIsNotToldOf(t *testing.T) {
	w := newWorkspace(t)
	w.visibility = map[string]any{"ENG": "private"}
	s := &Source{endpoint: w.srv.URL}
	other := strings.Replace(projectID, "f1", "f2", 1)
	create := func(id string) error {
		_, err := s.PlanTool(context.Background(), toolConfig("OPS"), toolReq(toolCreateIssue, map[string]any{"team": "OPS", "title": "x", "project_id": id}))
		return err
	}
	sameRefusal(t, create(projectID), create(other), projectID, other)
}

func TestASearchDoesNotGiveAwayIssuesOfPrivateTeams(t *testing.T) {
	w := newWorkspace(t)
	w.paged = true
	w.visibility = map[string]any{"OPS": "private"}
	hidden := w.issues[2]
	w.issues = []*fakeIssue{hidden, w.issues[0], hidden, w.issues[1], hidden, hidden}
	s := &Source{endpoint: w.srv.URL}
	search := func(limit int) ([]string, bool) {
		res, err := s.ExecuteTool(context.Background(), pluginsdk.RawConfig{"token": testAPIKey}, toolReq(toolSearchIssues, map[string]any{"limit": limit}))
		require.NoError(t, err)
		var out struct {
			Issues []issueSummary `json:"issues"`
			More   bool           `json:"more"`
		}
		require.NoError(t, json.Unmarshal(res.Output, &out))
		var ids []string
		for _, is := range out.Issues {
			ids = append(ids, is.Identifier)
		}
		return ids, out.More
	}
	ids, more := search(1)
	assert.Equal(t, []string{"ENG-1"}, ids)
	assert.True(t, more)
	for _, limit := range []int{2, 4, 20} {
		ids, more = search(limit)
		assert.Equal(t, []string{"ENG-1", "ENG-2"}, ids)
		assert.False(t, more, "only issues of the private team come after")
	}
}
