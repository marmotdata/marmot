package asana

import (
	"context"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// sameRefusal checks that what discovery leaves out is refused in the words for something that is not there.
func sameRefusal(t *testing.T, hidden, absent error, hiddenID, absentID string) {
	t.Helper()
	require.Error(t, hidden)
	require.Error(t, absent)
	assert.ErrorContains(t, hidden, "the connection may lack a permission")
	assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
	assert.Equal(t, codes.NotFound, status.Code(hidden))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, "X"), strings.ReplaceAll(hidden.Error(), hiddenID, "X"))
}

func readTool(f *fake, config pluginsdk.RawConfig, tool string, params map[string]any) (string, error) {
	res, err := (&Source{baseURL: f.srv.URL}).ExecuteTool(context.Background(), config, toolReq(tool, params))
	if err != nil {
		return "", err
	}
	return string(res.Output), nil
}

func TestToolsAnswerForAPrivateProjectAsForNone(t *testing.T) {
	for name, hide := range map[string]func(*fake){
		"private":         func(f *fake) { f.projects["3002"]["privacy_setting"] = "private" },
		"not sent":        func(f *fake) { delete(f.projects["3002"], "privacy_setting") },
		"a secret team's": func(f *fake) { f.teams["1001"][1]["visibility"] = "secret" },
		"for a team one asks to join": func(f *fake) {
			f.teams["1001"][1]["visibility"] = "request_to_join"
			f.projects["3002"]["privacy_setting"] = "private_to_team"
		},
		"for a team that cannot be read": func(f *fake) {
			f.projects["3002"]["privacy_setting"] = "private_to_team"
			f.fail["/teams/2002"] = http.StatusForbidden
		},
		"private, its members not to be read": func(f *fake) {
			f.projects["3002"]["privacy_setting"] = "private"
			f.fail["/memberships"] = http.StatusForbidden
		},
		"a task and section that are refused": func(f *fake) {
			f.projects["3002"]["privacy_setting"] = "private"
			f.fail["/tasks/9003"], f.fail["/sections/4003"] = http.StatusForbidden, http.StatusForbidden
		},
		"a project that cannot be read": func(f *fake) { f.fail["/projects/3002"] = http.StatusForbidden },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			hide(f)
			f.tasks["9004"] = map[string]any{"gid": "9004", "name": "A subtask of it", "memberships": []any{}, "parent": ref("9003", "task", "Write launch copy")}
			none := pluginsdk.RawConfig{"token": testToken}
			for _, id := range []string{"9003", "9004"} {
				_, hidden := readTool(f, none, toolGetTask, map[string]any{"task_id": id})
				_, absent := readTool(f, none, toolGetTask, map[string]any{"task_id": "9999"})
				sameRefusal(t, hidden, absent, id, "9999")
			}
			_, hidden := readTool(f, none, toolListSection, map[string]any{"section_id": "4003"})
			_, absent := readTool(f, none, toolListSection, map[string]any{"section_id": "4999"})
			sameRefusal(t, hidden, absent, "4003", "4999")
			assert.Empty(t, f.reqs("GET", "/sections/4003/tasks"), "its tasks are not even read")

			for tool, params := range map[string]map[string]any{
				toolAddComment: {"task_id": "9003", "text": "x"},
				toolMoveTask:   {"task_id": "9001", "section_id": "4003"},
				toolCreateTask: {"project_id": "3001", "section_id": "4003", "name": "x"},
			} {
				_, err := (&Source{baseURL: f.srv.URL}).PlanTool(context.Background(), toolConfig("3001"), toolReq(tool, params))
				assert.Equal(t, codes.NotFound, status.Code(err), tool)
				assert.NotContains(t, err.Error(), "3002", tool)
			}

			delete(f.fail, "/tasks/9003")
			_, err := readTool(f, toolConfig("3002"), toolGetTask, map[string]any{"task_id": "9003"})
			assert.NoError(t, err, "tools.projects names its project")
		})
	}
}

func TestATaskDoesNotNameThePrivateProjectsItIsAlsoIn(t *testing.T) {
	f := newFake(t)
	f.projects["3002"]["privacy_setting"] = "private"
	f.tasks["9001"]["memberships"] = append(f.tasks["9001"]["memberships"].([]any), map[string]any{"project": ref("3002", "project", "Campaign Q1"), "section": ref("4003", "section", "Secret step")})
	out, err := readTool(f, pluginsdk.RawConfig{"token": testToken}, toolGetTask, map[string]any{"task_id": "9001"})
	require.NoError(t, err)
	assert.Contains(t, out, "Warehouse migration")
	assert.NotContains(t, out, "Campaign Q1")
	assert.NotContains(t, out, "Secret step")
}

func TestATeamsProjectsAndSubtasksAreStillRead(t *testing.T) {
	f := newFake(t)
	f.projects["3002"]["privacy_setting"], f.members = "private", map[string][]string{"3002": {"2002"}}
	f.tasks["9004"] = map[string]any{"gid": "9004", "name": "Proofread it", "memberships": []any{}, "parent": ref("9003", "task", "Write launch copy")}
	f.tasks["9005"] = map[string]any{"gid": "9005", "name": "My own list", "memberships": []any{}}
	none := pluginsdk.RawConfig{"token": testToken}
	out, err := readTool(f, none, toolGetTask, map[string]any{"task_id": "9004"})
	require.NoError(t, err)
	assert.Contains(t, out, "Proofread it")
	_, err = readTool(f, none, toolGetTask, map[string]any{"task_id": "9005"})
	assert.Equal(t, codes.NotFound, status.Code(err), "a task in no project")

	f.teams["1001"][1]["visibility"] = "secret"
	_, err = readTool(f, pluginsdk.RawConfig{"token": testToken, "teams": []string{"Marketing"}}, toolGetTask, map[string]any{"task_id": "9003"})
	assert.NoError(t, err, "the pipeline names the team")

	f.fail["/projects/3002"] = http.StatusInternalServerError
	_, err = readTool(f, none, toolGetTask, map[string]any{"task_id": "9003"})
	require.Error(t, err, "who may see it could not be told")
	assert.NotContains(t, err.Error(), "launch")
}

func TestAProjectOpenToTheWorkspaceNeedsNoTeam(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
		f := newFake(t)
		f.fail["/teams/2002"] = code
		out, err := readTool(f, pluginsdk.RawConfig{"token": testToken}, toolGetTask, map[string]any{"task_id": "9003"})
		require.NoError(t, err)
		assert.Contains(t, out, "launch copy")
	}
}

func TestToolsKeepToTheWorkspacesAndTeamsNamed(t *testing.T) {
	f := newFake(t)
	f.tasks["9100"] = map[string]any{"gid": "9100", "name": "Plant roses", "memberships": []any{map[string]any{"project": ref("3004", "project", "Garden")}}}
	acme := pluginsdk.RawConfig{"token": testToken, "workspaces": []any{"1001"}}
	_, err := readTool(f, acme, toolGetTask, map[string]any{"task_id": "9001"})
	require.NoError(t, err)
	_, err = readTool(f, pluginsdk.RawConfig{"token": testToken}, toolGetTask, map[string]any{"task_id": "9100"})
	require.NoError(t, err)
	_, absent := readTool(f, acme, toolGetTask, map[string]any{"task_id": "9999"})
	_, outside := readTool(f, acme, toolGetTask, map[string]any{"task_id": "9100"})
	sameRefusal(t, outside, absent, "9100", "9999")

	data := pluginsdk.RawConfig{"token": testToken, "teams": []any{"Data Platform"}}
	_, err = readTool(f, data, toolGetTask, map[string]any{"task_id": "9001"})
	require.NoError(t, err)
	for _, id := range []string{"9003", "9100"} {
		_, outside = readTool(f, data, toolGetTask, map[string]any{"task_id": id})
		sameRefusal(t, outside, absent, id, "9999")
	}
}

func TestAParentThatFailsIsAnError(t *testing.T) {
	for _, code := range []int{http.StatusInternalServerError, http.StatusUnauthorized} {
		f := newFake(t)
		f.tasks["9004"] = map[string]any{"gid": "9004", "name": "A subtask", "memberships": []any{}, "parent": ref("9001", "task", "x")}
		f.fail["/tasks/9001"] = code
		_, err := readTool(f, pluginsdk.RawConfig{"token": testToken}, toolGetTask, map[string]any{"task_id": "9004"})
		require.Error(t, err)
		assert.NotEqual(t, codes.NotFound, status.Code(err), "Asana did not say that nothing is there")
	}
}

func TestARefusalNamesThePermissionsThatMayBeMissing(t *testing.T) {
	_, err := readTool(newFake(t), pluginsdk.RawConfig{"token": testToken}, toolGetTask, map[string]any{"task_id": "9999"})
	for _, scope := range []string{"tasks:read", "projects:read", "teams:read", "full permissions"} {
		assert.ErrorContains(t, err, scope)
	}
}
