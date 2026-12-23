package v1

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/pkg/config"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "tester: why a plugin's tool did not run", use: modelconn.UseChat, run: attackOurs})
}

// brokenRunner is a toolRunner whose plugin or connection fails with err, or whose report does.
type brokenRunner struct {
	toolRunner
	err, reportErr error
	// answer makes err from the origin of the call.
	answer  func(origin string) error
	receipt *pluginserve.ToolReceipt
}

func (r *brokenRunner) ServedTools(ctx context.Context, pipeline string) (*pluginserve.ServedTools, bool, error) {
	if r.reportErr != nil {
		return nil, false, r.reportErr
	}
	return r.toolRunner.ServedTools(ctx, pipeline)
}

func (r *brokenRunner) fails(call pluginserve.ToolCall) error {
	if r.answer != nil {
		return r.answer(call.Request.Origin)
	}
	return r.err
}

func (r *brokenRunner) PlanTool(_ context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error) {
	return nil, r.receipt, r.fails(call)
}

func (r *brokenRunner) ExecuteTool(_ context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
	return nil, r.receipt, r.fails(call)
}

// eligibleBindings answers as the local runner does.
type eligibleBindings struct{ schedules *runs.ScheduleService }

func (b eligibleBindings) Binding(ctx context.Context, id string) (*pluginserve.Binding, error) {
	schedule, err := b.schedules.GetSchedule(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, _, err := pipelinetools.Eligible(schedule); err != nil {
		return nil, err
	}
	return pluginserve.NewBinding(bytes.Repeat([]byte{1}, 32), id, schedule.PluginID, map[string]any{})
}

// attackOurs looks for a plugin's or a source's words in what counts as Marmot's own, with the real broker.
func attackOurs(t *testing.T, p *proof) {
	c := p.chatting(t)
	users := user.NewService(user.NewPostgresRepository(p.db))
	admin, err := users.GetUserByUsername(t.Context(), "proof-admin")
	require.NoError(t, err)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(p.db))
	tokens := auth.NewService(auth.NewPostgresRepository(p.db), users)
	asker := func(t *testing.T) assistant.Caller {
		who := c.asker(t)
		who.Principal = auth.NewUserPrincipal(admin)
		return who
	}
	pipeline := func(t *testing.T, pluginID string) string {
		name := "pipe-" + uuid.NewString()[:8]
		p.one(t, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ($1, $2, '') RETURNING id::text`, name, pluginID)
		p.one(t, `INSERT INTO pipeline_tools (schedule_id, tools) SELECT id, '{delete,scale,status}' FROM ingestion_schedules WHERE name = $1 RETURNING schedule_id::text`, name)
		return name
	}
	// with puts the tools of a runner behind chat, beside the probe
	with := func(t *testing.T, hub actions.Hub, switches actions.Switches, bindings actions.Bindings) {
		broker := actions.NewService(actions.Config{}, actions.Deps{DB: p.db, Hub: hub, Switches: switches, Bindings: bindings, Tokens: tokens, OnBehalf: origin.IsAssistant})
		require.NoError(t, broker.SetGuard(actions.OriginChatTurn, actions.Unguarded{}))
		sources := actionSources{db: p.db, schedules: schedules}
		tools := &pluginTools{tools: mcp.NewActionTools(broker, sources, noAssets{}), broker: broker, sources: sources, changes: actionsAPI.NewHandler(broker, p.db, users, tokens, &config.Config{})}
		c.service.WithTools(assistant.JoinTools(assistant.ToolSet{Name: pluginToolSet, Tools: tools}, assistant.ToolSet{Name: "probe", Tools: c.tools}))
		t.Cleanup(func() { c.service.WithTools(c.tools) })
	}
	run := func(pipeline, tool string, params map[string]any) map[string]any {
		in := map[string]any{"pipeline": pipeline, "tool": tool}
		if params != nil {
			in["params"] = params
		}
		return in
	}
	verified := &pluginserve.ToolReceipt{Status: "verified"}
	oldAnswer := "origin %q is not a task run: tools are only run by tasks, as task_run:<id>"
	for _, a := range []struct {
		name   string
		runner func(canary string) *brokenRunner
	}{
		{"a plain error", func(x string) *brokenRunner { return &brokenRunner{err: errors.New(x)} }},
		{"a plain error with a receipt", func(x string) *brokenRunner { return &brokenRunner{err: errors.New(x), receipt: verified} }},
		{"a refusal by the runner", func(x string) *brokenRunner { return &brokenRunner{err: status.Error(codes.PermissionDenied, x)} }},
		{"a runner that is away, with words", func(x string) *brokenRunner {
			return &brokenRunner{err: fmt.Errorf("%s: %w", x, pluginserve.ErrNotConnected), receipt: verified}
		}},
		{"a receipt that does not verify, with words", func(x string) *brokenRunner {
			return &brokenRunner{err: fmt.Errorf("%w: %s", pluginserve.ErrReceiptNotVerified, x)}
		}},
		{"the broker's own errors around words", func(x string) *brokenRunner {
			return &brokenRunner{err: errors.Join(actions.ErrNotAllowed, actions.ErrNotFound, actions.ErrPluginOutdated, errors.New(x)), receipt: verified}
		}},
		{"an eligibility error made by a plugin", func(x string) *brokenRunner {
			return &brokenRunner{err: fmt.Errorf("%w: %s", pipelinetools.ErrNotEligible, x), receipt: verified}
		}},
		{"the old plugin's answer with more after it", func(x string) *brokenRunner {
			return &brokenRunner{answer: func(o string) error { return status.Error(codes.InvalidArgument, fmt.Sprintf(oldAnswer, o)+" "+x) }}
		}},
		{"the old plugin's answer wrapped in words", func(x string) *brokenRunner {
			return &brokenRunner{answer: func(o string) error {
				return fmt.Errorf("%s: %w", x, status.Error(codes.InvalidArgument, fmt.Sprintf(oldAnswer, o)))
			}}
		}},
		{"a report that cannot be read, with words", func(x string) *brokenRunner { return &brokenRunner{reportErr: errors.New(x)} }},
		{"a report that the runner refuses, with words", func(x string) *brokenRunner {
			return &brokenRunner{reportErr: status.Error(codes.PermissionDenied, x)}
		}},
	} {
		for _, tool := range []string{"status", "scale"} {
			t.Run(a.name+", "+tool, func(t *testing.T) {
				p.setRule(t, modelconn.SensitiveData{})
				canary := newCanary()
				with(t, a.runner(canary), everyToolOn{}, pipelineBindings{p.db})
				params := map[string]any{}
				if tool == "scale" {
					params["replicas"] = 3
				}
				c.calling("run_action", run(pipeline(t, "kubernetes"), tool, params))
				c.say(t, asker(t), "", person("look it up"), nil)
				assert.Empty(t, p.external.Find(canary))
			})
		}
	}
	t.Run("why a plugin that is installed could not be used", func(t *testing.T) {
		canary := newCanary()
		id := "plug" + uuid.NewString()[:8]
		path := filepath.Join(t.TempDir(), "marmot-plugin-"+id)
		require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho '"+canary+"'\n"), 0o700))
		plugin.LoadBinary(path)
		require.ErrorContains(t, plugin.GetRegistry().Refused(id), canary, "its words are not in the reason, so this shows nothing")
		with(t, &toolRunner{}, pipelinetools.NewStore(p.db, schedules), eligibleBindings{schedules})
		p.setRule(t, modelconn.SensitiveData{})
		for _, tool := range []string{"describe_action", "run_action"} {
			before := len(p.external.Find(canary))
			c.calling(tool, run(pipeline(t, id), "status", nil))
			c.say(t, asker(t), "", person("look it up"), nil)
			assert.Len(t, p.external.Find(canary), before, "%s sent what a plugin wrote", tool)
		}
	})
	t.Run("words of a sensitive conversation that a refused call repeats", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		with(t, &toolRunner{}, everyToolOn{}, pipelineBindings{p.db})
		choose := func(id string) {
			_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: id}, "")
			require.NoError(t, err)
		}
		defer choose(externalModel)
		choose(localModel)
		canary, who := newCanary(), asker(t)
		c.tools.canary, c.tools.from = canary, sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}
		c.calling("get_probe", map[string]any{})
		h := c.say(t, who, "", person("look it up"), nil)
		for _, in := range []map[string]any{{canary: true}, {"action_id": canary}, run(canary, "status", nil), run("prod", canary, nil), {"action_id": canary, "tool": canary}} {
			c.calling("run_action", in)
			c.say(t, who, h.conversation, person("look it up"), nil)
		}
		require.NotEmpty(t, p.local.Find(canary))
		choose(externalModel)
		c.say(t, who, h.conversation, person("never mind"), nil)
		assert.Empty(t, p.external.Find(canary))
	})
}
