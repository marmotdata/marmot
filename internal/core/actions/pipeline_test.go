package actions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	editPipeline = `UPDATE ingestion_schedules SET config = '{"host": "prod", "password": "hunter2"}'`
	insertOther  = `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression, owner_user_id) VALUES ($1, 'kubernetes', '', $2)`
)

func (h *harness) swapNames() {
	h.exec(`UPDATE ingestion_schedules SET name = 'was-k8s' WHERE name = $1`, pipeline)
	h.exec(insertOther, pipeline, h.users["carol"].ID)
}

func TestAChangeIsNotApprovedForAPipelineItWasNotPlannedAgainst(t *testing.T) {
	for name, change := range map[string]func(*harness){
		"renamed, with its name given to another": (*harness).swapNames,
		"edited in place":                         func(h *harness) { h.exec(editPipeline) },
		"taken over by a runner outside Marmot": func(h *harness) {
			h.exec(`UPDATE ingestion_schedules SET served_by_type = 'service_account', served_by_id = uuid_generate_v4()`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			req := h.request("bob", "scale")
			req.Rule.Approvals = 2
			p := h.propose(req)
			_, err := h.approve("alice", p.ID)
			require.NoError(t, err)
			change(h)
			_, err = h.approve("admin", p.ID)
			require.ErrorIs(t, err, ErrPlanAgain)
			require.ErrorContains(t, err, "this pipeline has changed")
			assert.Zero(t, h.executes())
			h.logVerifies()
		})
	}
}

// The change to the pipeline lands after the last person approved and before it is sent.
func TestAnApprovedChangeIsNotSentToAnotherPipeline(t *testing.T) {
	for name, change := range map[string]func(*harness){
		"renamed": (*harness).swapNames,
		"edited":  func(h *harness) { h.exec(editPipeline) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := h.propose(h.request("bob", "scale"))
			h.exec(`UPDATE task_action_proposals SET status = 'executing', executed_at = NOW()`)
			change(h)
			h.execute(t.Context(), p.ID)
			got := h.reload(p.ID)
			assert.Equal(t, StatusStale, got.Status)
			assert.Contains(t, got.Error, "this pipeline has changed since the change was approved")
			assert.Zero(t, h.executes())
		})
	}
	t.Run("only the runner notices", func(t *testing.T) {
		h := newHarness(t)
		p := h.propose(h.request("bob", "scale"))
		h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
			return nil, nil, status.Error(codes.PermissionDenied, "refused by the serving process: this pipeline has changed since the change was approved; plan it again")
		}
		got, err := h.approve("alice", p.ID)
		require.NoError(t, err)
		assert.Equal(t, StatusStale, got.Status, "it can be planned again")
	})
}

func TestPlanningAgainFollowsThePipelineAndNotItsName(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	before := h.reload(p.ID).binding
	h.exec(editPipeline)
	got, err := h.Replan(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	after := h.reload(p.ID).binding
	assert.False(t, before.Equal(after))
	assert.True(t, after.Equal(h.hub.plans[len(h.hub.plans)-1].Binding), "the plan is asked for the settings as they are now")
	got, err = h.approve("alice", got.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, got.Status, got.Error)
	assert.True(t, after.Equal(h.hub.executes[0].Binding))

	// Renamed away, it is planned under the pipeline's new name, where this runner serves nothing. The pipeline that has its old name is never asked.
	p = h.propose(h.request("bob", "scale"))
	plans, _ := h.hub.sent()
	h.swapNames()
	_, err = h.Replan(t.Context(), h.person("alice"), p.ID)
	require.ErrorContains(t, err, "was-k8s")
	n, _ := h.hub.sent()
	assert.Equal(t, plans, n)
}

func TestAnUndoStaysWithTheSettingsItsChangeRanOn(t *testing.T) {
	h := newHarness(t)
	run := func() *Proposal {
		p := h.propose(h.request("bob", "scale"))
		got, err := h.approve("alice", p.ID)
		require.NoError(t, err)
		require.Equal(t, StatusSucceeded, got.Status)
		return got
	}
	first := run()
	undo, err := h.Undo(t.Context(), h.person("alice"), first.ID)
	require.NoError(t, err)
	assert.True(t, h.reload(undo.ID).binding.Equal(h.reload(first.ID).binding))

	second := run()
	h.exec(editPipeline)
	_, err = h.approve("alice", undo.ID)
	require.ErrorIs(t, err, ErrNotUndoable, "it says so at once, not after planning again")
	require.NotErrorIs(t, err, ErrPlanAgain)
	require.ErrorContains(t, err, "Ask for the opposite change instead")
	_, err = h.Replan(t.Context(), h.person("alice"), undo.ID)
	require.ErrorIs(t, err, ErrNotUndoable, "planning it again does not move an undo to other settings")
	_, err = h.Undo(t.Context(), h.person("alice"), second.ID)
	require.ErrorIs(t, err, ErrNotUndoable)
	require.ErrorContains(t, err, "settings changed")
	assert.Equal(t, 2, h.executes())

	third := run()
	h.exec(`DELETE FROM ingestion_schedules`)
	_, err = h.Undo(t.Context(), h.person("admin"), third.ID)
	require.ErrorIs(t, err, ErrNotUndoable)
}

func TestAListOfOnePipelinesChanges(t *testing.T) {
	h := newHarness(t)
	var id string
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT id::text FROM ingestion_schedules WHERE name = $1`, pipeline).Scan(&id))
	mine := h.propose(h.request("bob", "scale"))
	named := h.request("bob", "scale")
	named.Rule.Approvers = []ApproverRef{{Type: ApproverUser, ID: h.users["alice"].ID}}
	named.Rule.Approvals = 1
	other := h.propose(named)
	// The name passes to another pipeline, which has a change of its own.
	h.exec(`UPDATE ingestion_schedules SET name = 'renamed' WHERE id = $1`, id)
	h.exec(insertOther, pipeline, h.users["alice"].ID)
	theirs := h.propose(h.request("bob", "scale"))

	for _, who := range []string{"admin", "alice", "bob"} {
		for _, f := range []Filter{{PipelineID: id}, {PipelineID: id, Status: []string{StatusPending}}} {
			ps, n, err := h.List(t.Context(), h.principal(who), f)
			require.NoError(t, err)
			assert.Equal(t, 2, n, who)
			var ids []string
			for _, p := range ps {
				ids = append(ids, p.ID)
			}
			assert.ElementsMatch(t, []string{mine.ID, other.ID}, ids, who)
		}
		counts, err := h.Counts(t.Context(), h.principal(who), Filter{PipelineID: theirs.PipelineID})
		require.NoError(t, err)
		assert.Equal(t, map[string]int{StatusPending: 1}, counts, who)
	}
	ps, n, err := h.List(t.Context(), h.principal("alice"), Filter{PipelineID: id, Waiting: true})
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.Len(t, ps, 2)
	_, n, err = h.List(t.Context(), h.principal("carol"), Filter{PipelineID: id})
	require.NoError(t, err)
	assert.Zero(t, n, "it narrows and never widens")
}

func TestAReusedPipelineNamePassesNothingOn(t *testing.T) {
	h := newHarness(t)
	done := h.propose(h.request("bob", "scale"))
	_, err := h.approve("alice", done.ID)
	require.NoError(t, err)
	req := h.request("bob", "scale")
	req.Rule.Approvals = 2
	collecting := h.propose(req)
	_, err = h.approve("alice", collecting.ID)
	require.NoError(t, err)
	p := h.propose(h.request("bob", "scale"))
	h.exec(`DELETE FROM ingestion_schedules`)
	h.exec(insertOther, pipeline, h.users["carol"].ID)

	for _, id := range []string{done.ID, p.ID} {
		_, err = h.Get(t.Context(), h.principal("carol"), id)
		require.ErrorIs(t, err, ErrNotFound)
	}
	_, n, err := h.List(t.Context(), h.principal("carol"), Filter{})
	require.NoError(t, err)
	assert.Zero(t, n)
	_, err = h.approve("carol", p.ID)
	require.ErrorIs(t, err, ErrNotFound, "the new pipeline's owner learns nothing of it")
	_, err = h.approve("admin", p.ID)
	require.ErrorIs(t, err, ErrPipelineDeleted)
	_, err = h.Reject(t.Context(), h.person("carol"), p.ID, "no")
	require.ErrorIs(t, err, ErrNotFound)
	assert.False(t, h.reload(p.ID).CanApprove)

	require.NoError(t, h.Sweep(t.Context()))
	for _, id := range []string{p.ID, collecting.ID} {
		got := h.reload(id)
		assert.Equal(t, StatusRefused, got.Status)
		assert.Equal(t, CodePipelineDeleted, got.ErrorCode)
		assert.Contains(t, got.Error, "its pipeline was deleted")
		assert.Equal(t, CodePipelineDeleted, h.detail(id, EventRefused)["error_code"])
	}
	assert.Equal(t, StatusSucceeded, h.reload(done.ID).Status, "what ran stays as it ended")
	_, err = h.Get(t.Context(), h.principal("bob"), done.ID)
	require.NoError(t, err, "who asked still sees it")
	assert.Equal(t, 1, h.executes())
	h.logVerifies()
}

func TestToolsNeedToKnowWhatThePipelinePointsAt(t *testing.T) {
	h := newHarness(t)
	h.deps.Bindings = nil
	for _, tool := range []string{"scale", "workload_status"} {
		_, err := h.Propose(t.Context(), h.request("bob", tool))
		require.ErrorIs(t, err, ErrUnavailable, tool)
	}
	plans, executes := h.hub.sent()
	assert.Zero(t, plans+executes)
}

func TestTheSettingsHashIsInNoAnswerAndNoLog(t *testing.T) {
	h := newHarness(t)
	h.exec(editPipeline)
	p := h.propose(h.request("bob", "scale"))
	got, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	hash := h.reload(p.ID).binding.ConfigHash
	require.Len(t, hash, 32)
	answer, err := json.Marshal([]any{got, h.events(p.ID)})
	require.NoError(t, err)
	var log string
	require.NoError(t, h.pool.QueryRow(t.Context(), `SELECT string_agg(body, '') FROM task_action_events`).Scan(&log))
	sent, err := json.Marshal(h.hub.executes[0])
	require.NoError(t, err)
	for _, text := range []string{string(answer), log, string(sent)} {
		assert.NotContains(t, text, hex.EncodeToString(hash))
		assert.NotContains(t, text, "hunter2")
	}
}

func TestTheVersionCoversThePipelineAndItsSettings(t *testing.T) {
	h := newHarness(t)
	p := h.reload(h.propose(h.request("bob", "scale")).ID)
	for name, change := range map[string]func(*Proposal){
		"pipeline": func(p *Proposal) { p.PipelineID = h.users["bob"].ID },
		"settings": func(p *Proposal) {
			p.binding = &pluginserve.Binding{PipelineID: p.PipelineID, ConfigHash: make([]byte, 32)}
		},
		"no settings": func(p *Proposal) { p.binding = nil },
	} {
		other := *p
		was, err := versionOf(&other)
		require.NoError(t, err)
		change(&other)
		now, err := versionOf(&other)
		require.NoError(t, err)
		assert.NotEqual(t, was, now, name)
	}
}

func TestAnApprovalGivenBeforeThePipelineChangedIsWorthNothing(t *testing.T) {
	h := newHarness(t)
	req := h.request("bob", "scale")
	req.Rule.Approvals = 2
	p := h.propose(req)
	seen := h.version(p.ID)
	_, err := h.approve("alice", p.ID)
	require.NoError(t, err)

	h.exec(editPipeline)
	_, err = h.Service.Approve(t.Context(), h.person("admin"), p.ID, seen, "")
	require.ErrorIs(t, err, ErrPlanAgain)
	re, err := h.Replan(t.Context(), h.person("bob"), p.ID)
	require.NoError(t, err)
	assert.NotEqual(t, seen, re.Version, "the plan reads the same and runs on other settings")
	assert.Empty(t, re.Approvals)
	_, err = h.Service.Approve(t.Context(), h.person("admin"), p.ID, seen, "")
	require.ErrorIs(t, err, ErrPlanChanged)
	got, err := h.approve("admin", p.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusApproving, got.Status, "the first approval is not counted")
	assert.Zero(t, h.executes())

	// Another pipeline takes the name.
	seen = h.version(p.ID)
	h.exec(`DELETE FROM ingestion_schedules`)
	h.exec(insertOther, pipeline, h.users["carol"].ID)
	_, err = h.Service.Approve(t.Context(), h.person("admin"), p.ID, seen, "")
	require.ErrorIs(t, err, ErrPipelineDeleted)
	_, err = h.Replan(t.Context(), h.person("bob"), p.ID)
	require.Error(t, err)
	assert.Zero(t, h.executes())
}

// The settings change after the last approval of an undo, seen by the service or by the runner alone.
func TestAnApprovedUndoSaysAtOnceThatItCannotBe(t *testing.T) {
	for name, viaRunner := range map[string]bool{"before it is sent": false, "seen by the runner first": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			done, err := h.approve("alice", h.propose(h.request("bob", "scale")).ID)
			require.NoError(t, err)
			undo, err := h.Undo(t.Context(), h.person("alice"), done.ID)
			require.NoError(t, err)
			if viaRunner {
				h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
					h.exec(editPipeline)
					return nil, nil, status.Error(codes.PermissionDenied, "refused by the serving process: this pipeline has changed since the change was approved; plan it again")
				}
				_, err = h.approve("alice", undo.ID)
				require.NoError(t, err)
			} else {
				h.sending(undo.ID)
				h.exec(editPipeline)
				h.execute(t.Context(), undo.ID)
			}
			got := h.reload(undo.ID)
			assert.Equal(t, StatusRefused, got.Status)
			assert.Contains(t, got.Error, "Nothing was run")
			assert.Contains(t, got.Error, "Ask for the opposite change instead")
			assert.NotContains(t, got.Error, "Plan it again")
		})
	}
}

// A new name alone changes nothing an undo relies on, so it can still be planned again.
func TestAnUndoOfARenamedPipelineIsPlannedAgain(t *testing.T) {
	h := newHarness(t)
	done, err := h.approve("alice", h.propose(h.request("bob", "scale")).ID)
	require.NoError(t, err)
	undo, err := h.Undo(t.Context(), h.person("alice"), done.ID)
	require.NoError(t, err)
	h.exec(`UPDATE ingestion_schedules SET name = 'renamed'`)
	_, err = h.approve("alice", undo.ID)
	require.ErrorIs(t, err, ErrPlanAgain)
}

type noBindings struct{ err error }

func (b noBindings) Binding(context.Context, string) (*pluginserve.Binding, error) { return nil, b.err }

func TestAPipelineThatCannotHaveToolsSaysWhy(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	why := fmt.Errorf("%w: its plugin is writable by group 2000", pipelinetools.ErrNotEligible)
	const says = `Tools cannot be switched on for pipeline "` + pipeline + `": its plugin is writable by group 2000. An administrator can see what it needs in its Tools tab.`
	h.deps.Bindings = noBindings{why}
	h.switches.set("scale", false)

	o := h.can("alice", p.ID, time.Minute)
	assert.Equal(t, "not_eligible", o.Approve.Code)
	assert.Equal(t, says, o.Approve.Reason)
	_, err := h.approve("alice", p.ID)
	require.EqualError(t, err, says)
	_, err = h.Propose(t.Context(), h.request("bob", "scale"))
	require.EqualError(t, err, says, "switching it on would not help")

	h.deps.Bindings = dbBindings{h.pool}
	_, err = h.Propose(t.Context(), h.request("bob", "scale"))
	require.ErrorIs(t, err, ErrToolOff)
}

// Someone who asks by an old name must not be sent to an administrator to switch on a tool that is on.
func TestAPipelineThatIsNotThereIsNotCalledSwitchedOff(t *testing.T) {
	h := newHarness(t)
	h.switches.set("scale", false)
	h.switches.set("workload_status", false)
	h.hub.unserved = true
	gone := h.request("bob", "workload_status")
	gone.Pipeline = "old-name"
	for what, ask := range map[string]func() error{
		"asked":     func() error { _, err := h.Propose(t.Context(), gone); return err },
		"described": func() error { _, err := h.Describe(t.Context(), h.principal("bob"), "old-name", "scale"); return err },
		"listed":    func() error { _, err := h.ForPipeline(t.Context(), h.principal("bob"), "old-name"); return err },
	} {
		err := ask()
		require.ErrorIs(t, err, ErrNoPipeline, what)
		code, message, known := CodeOf(err)
		assert.True(t, known, what)
		assert.Equal(t, "not_found", code, what)
		assert.Equal(t, `There is no pipeline "old-name" that you can use. Check its name, or ask an administrator.`, message, what)
	}
	_, err := h.Describe(t.Context(), h.principal("bob"), pipeline, "scale")
	require.ErrorIs(t, err, ErrToolOff)
	_, err = h.ForPipeline(t.Context(), h.principal("bob"), pipeline)
	require.ErrorContains(t, err, "Tools are switched off")
}

func TestARefusedToolTellsAPlainUserNoAccountOfThePipeline(t *testing.T) {
	h := newHarness(t)
	for words, want := range map[string]string{
		`something odd for user "reader" at 10.0.0.1:5432`:                                    "The read failed: something odd for user … at …",
		"failed to connect to `user=reader database=shop`: 10.0.0.1:5432: connection refused": "The read failed: Marmot could not connect to the source",
		`could not read "401 Main Street"`:                                                    `The read failed: could not read "401 Main Street"`,
	} {
		h.hub.onRead = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
			return nil, verified("x"), status.Error(codes.Unknown, words)
		}
		_, err := h.Propose(t.Context(), h.request("bob", "workload_status"))
		require.EqualError(t, err, want)
	}
}

func TestASystemThatDoesNotTrustThePipelineIsToldApart(t *testing.T) {
	h := newHarness(t)
	jwt := status.Error(codes.PermissionDenied, "/api/datasources: Unauthorized: Failed to verify JWT.")
	for name, tc := range map[string]struct {
		subject string
		receipt *pluginserve.ToolReceipt
		err     error
		want    string
	}{
		"by name":                 {"pipeline:" + pipeline, verified("x"), jwt, `Failed to verify JWT. Marmot signed in as "pipeline:k8s", which the system must trust and which changes when the pipeline is renamed: see the README of the grafana plugin.`},
		"by id":                   {"pipeline-id:7", verified("x"), jwt, `Failed to verify JWT. Marmot signed in as "pipeline-id:7", which the system must trust: see the README of the grafana plugin.`},
		"no code":                 {"pipeline:" + pipeline, verified("x"), status.Error(codes.Unknown, "the server has asked for the client to provide credentials: Unauthorized"), "must trust"},
		"a code":                  {"pipeline:" + pipeline, verified("x"), status.Error(codes.Unauthenticated, "who are you"), "must trust"},
		"known but not let":       {"pipeline:" + pipeline, verified("x"), status.Error(codes.PermissionDenied, "/api/datasources: Forbidden: no permission"), ""},
		"a stored credential":     {"", verified("x"), jwt, ""},
		"the runner's own words":  {"pipeline:" + pipeline, nil, status.Error(codes.PermissionDenied, "refused by the serving process: unauthorized"), ""},
		"a number that is no 401": {"pipeline:" + pipeline, verified("x"), status.Error(codes.Unknown, "14012 rows"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			h.deps.SignsInAs = func(context.Context, string) (string, string, error) { return tc.subject, "grafana", nil }
			h.hub.onRead = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
				return nil, tc.receipt, tc.err
			}
			_, err := h.Propose(t.Context(), h.request("bob", "workload_status"))
			var r *Refusal
			require.ErrorAs(t, err, &r)
			assert.True(t, r.Outside)
			if tc.want == "" {
				assert.NotContains(t, r.Message, "Marmot signed in")
				return
			}
			assert.Contains(t, r.Message, tc.want)
		})
	}
}

// A connection may lose its token between the check before a read and the read itself, and the reason is in the same words then.
func TestAReadThatIsGivenNoTokenAtTheLastMomentSaysWhy(t *testing.T) {
	h := newHarness(t)
	refuse := func(reason, missing, wait string) error {
		st, err := status.New(codes.PermissionDenied, "refused by the serving process: x").WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: "connection.marmotdata.io", Metadata: map[string]string{"missing": missing, "retry_after": wait}})
		require.NoError(t, err)
		return st.Err()
	}
	for name, tc := range map[string]struct {
		receipt *pluginserve.ToolReceipt
		err     error
		now     bool
		want    string
	}{
		"a limit":            {nil, refuse("limited", "", "1m30s"), false, `GitHub takes no more requests for pipeline "k8s" for now. Try again in 2 minutes.`},
		"GitHub is down":     {nil, refuse("no_answer", "", ""), false, `GitHub did not answer for pipeline "k8s". Try again in a moment.`},
		"a right":            {nil, refuse("app_lacks", "checks,statuses", ""), false, `The GitHub App of pipeline "k8s" may not read checks and commit statuses. An administrator can allow it on GitHub, from Settings > Integrations.`},
		"asked once more":    {nil, refuse("not_connected", "", ""), true, `Whoever connected pipeline "k8s" to GitHub can no longer read "a". An administrator can connect it to GitHub again in its settings.`},
		"a plugin says it":   {verified("x"), refuse("limited", "", ""), false, `The read was refused: x`},
		"any other refusal":  {nil, status.Error(codes.PermissionDenied, "refused by the serving process: no"), false, `The read was refused: no`},
		"a plugin's refusal": {verified("x"), status.Error(codes.PermissionDenied, "outside the tools scope"), false, `The read was refused: outside the tools scope`},
		"it took too long":   {verified("x"), status.Error(codes.DeadlineExceeded, "context deadline exceeded"), false, `The read took over 2 minutes, so it was stopped. Try again, or ask for less.`},
	} {
		t.Run(name, func(t *testing.T) {
			asked := 0
			h.deps.MayConnect = func(_ context.Context, id, tool string, _ map[string]any) (*pipelinetools.Why, error) {
				if asked++; asked == 1 || !tc.now {
					return nil, nil
				}
				return nil, &pipelinetools.Why{Cause: pipelinetools.CauseConnection, Pipeline: pipeline, ID: id, Tool: tool, Repo: "a", Connection: &githubconnect.Error{Reason: githubconnect.ReasonPersonLost, Person: "ana"}}
			}
			h.hub.onRead = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
				return nil, tc.receipt, tc.err
			}
			_, err := h.Propose(t.Context(), h.request("bob", "workload_status"))
			require.EqualError(t, err, tc.want)
		})
	}
}
