package tasks_test

import (
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/pkg/config"
)

// The MCP tools show each person what these routes show them, over the same services.
func TestTheMCPToolsFollowTheRoutes(t *testing.T) {
	r := newRig(t)
	alice, owner := r.person("alice", "user")
	ada, _ := r.person("ada", "admin")
	bob, _ := r.person("bob", "user")
	vera, _ := r.person("vera", r.role("viewer", "tasks:view"))
	rita, _ := r.person("rita", r.role("reader", "tasks:view", "tasks:read"))
	nora, _ := r.person("nora", r.role("nothing", "assets:view"))
	robot, _ := r.serviceAccount("deploys", "user", nil)
	it := r.agent(owner, func(in *core.Input) {
		in.Actions = []core.ActionBinding{{Source: cluster, Action: "scale"}, {Source: cluster, Action: "workload_status"}}
	})
	run := r.finished(it.Task)
	p := r.asks(it.Task, auth.NewUserPrincipal(alice))
	s := mcp.NewServer(nil, nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil).WithTasks(r.agents, r.changes)

	const root = "https://marmot.example.com"
	for name, who := range map[string]struct {
		p                                auth.Principal
		sees, reads, changes, mayApprove bool
	}{
		"owner":   {auth.NewUserPrincipal(alice), true, true, true, false},
		"admin":   {auth.NewUserPrincipal(ada), true, true, true, true},
		"reader":  {auth.NewUserPrincipal(rita), true, true, false, false},
		"other":   {auth.NewUserPrincipal(bob), true, false, false, false},
		"viewer":  {auth.NewUserPrincipal(vera), true, false, false, false},
		"account": {auth.NewServiceAccountPrincipal(robot.ID, robot.Name, []string{"user"}, []string{"tasks:view", "tasks:manage", "tool:use"}), true, false, false, false},
		"nobody":  {auth.NewUserPrincipal(nora), false, false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			ct, st := mcpsdk.NewInMemoryTransports()
			_, err := s.CreateMCPServer(t.Context(), who.p, root).Connect(t.Context(), st, nil)
			require.NoError(t, err)
			session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
			require.NoError(t, err)
			defer func() { _ = session.Close() }()
			call := func(tool string, args map[string]any) string {
				res, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: tool, Arguments: args})
				if err != nil {
					return "error: " + err.Error()
				}
				return res.Content[0].(*mcpsdk.TextContent).Text
			}
			for what, text := range map[string]string{
				"list_tasks":            call("list_tasks", nil),
				"list_task_runs":        call("list_task_runs", nil),
				"list_task_runs of one": call("list_task_runs", map[string]any{"task": it.ID}),
				"fetch":                 call("fetch", map[string]any{"id": "agent:" + it.ID}),
				"fetch by its page":     call("fetch", map[string]any{"id": root + core.TaskPath(it.ID)}),
			} {
				assert.Equal(t, who.sees, strings.Contains(text, it.Name), "%s: %s", what, text)
				assert.True(t, !who.sees || strings.Contains(text, root+"/agents/"+it.ID), "%s links to it: %s", what, text)
				assert.Equal(t, who.reads, strings.Contains(text, "1,284"), "%s: %s", what, text)
				assert.NotContains(t, text, "payroll", "%s says nothing of what started a run", what)
			}
			if who.sees {
				assert.Contains(t, call("list_task_runs", nil), core.RunPath(it.ID, run))
			}
			assert.Equal(t, who.changes, strings.Contains(call("list_task_proposals", map[string]any{"task": it.ID}), "/actions/"+p.ID))
			assert.Equal(t, who.mayApprove, strings.Contains(call("list_task_proposals", nil), "/actions/"+p.ID))
			assert.Equal(t, who.mayApprove, strings.Contains(call("get_task_overview", nil), "/actions/"+p.ID))
		})
	}
}
