package actions

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/pluginserve"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestTesterZeroIsZeroHoweverItIsWritten(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	for name, zero := range map[string]any{"a float": float64(0), "minus nothing": math.Copysign(0, -1), "a whole number": int64(0)} {
		for _, req := range []Request{h.request("bob", "scale"), h.overMCP("scale")} {
			req.Params["replicas"] = zero
			assert.Equal(t, StatusPending, h.propose(req).Status, name)
		}
	}
	assert.Len(t, h.hub.executes, 1)

	req := h.request("bob", "scale")
	req.Params["replicas"] = float64(1)
	assert.Equal(t, StatusSucceeded, h.propose(req).Status)
}

func TestTesterBreakGlassTakesAReasonByEveryRoute(t *testing.T) {
	t.Run("a policy that asks for no approval, over MCP", func(t *testing.T) {
		h := newBreakGlass(t)
		h.hub.policy(breakGlassScale, func(s *pluginserve.ToolSummary) { s.Approvals = 0 })
		req := h.overMCP(breakGlassScale)
		req.Params["replicas"] = float64(4)
		p := h.propose(req)
		assert.Equal(t, StatusPending, p.Status)
		_, err := h.approve("alice", p.ID)
		require.ErrorIs(t, err, ErrReasonRequired)
		assert.Empty(t, h.hub.executes)
	})
	t.Run("one admin alone", func(t *testing.T) {
		h := newBreakGlass(t)
		h.hub.mu.Lock()
		h.hub.served.Policy.SoleAdmin = true
		h.hub.mu.Unlock()
		h.deactivate("alice", "carol", "bob")
		p := h.breakGlass("admin")
		can, err := h.Can(t.Context(), h.signIn("admin", time.Minute), p.ID)
		require.NoError(t, err)
		require.True(t, can[p.ID].Approve.Allowed, can[p.ID].Approve.Reason)
		require.ElementsMatch(t, []string{NeedsConfirmName, NeedsReason}, can[p.ID].Approve.Needs)
		typed := confirmName(p)
		for _, with := range []ApproveOptions{{Typed: typed}, {Typed: typed, Reason: "\u200b\u2060 \n"}, {Reason: "Checkout is down"}} {
			_, err = h.ApproveWith(t.Context(), h.person("admin"), p.ID, h.version(p.ID), with)
			require.Error(t, err)
		}
		require.Empty(t, h.hub.executes)
		p, err = h.ApproveWith(t.Context(), h.person("admin"), p.ID, h.version(p.ID), ApproveOptions{Typed: typed, Reason: "Checkout is down"})
		require.NoError(t, err)
		assert.Equal(t, StatusSucceeded, p.Status, p.Error)
		assert.Equal(t, FollowUpOpen, p.FollowUp)
	})
	t.Run("the approvals ran out", func(t *testing.T) {
		h := newBreakGlass(t)
		p := h.breakGlass("bob")
		_, err := h.because("alice", p.ID, "Checkout is down")
		require.NoError(t, err)
		h.clock = h.clock.Add(time.Hour)
		_, err = h.because("admin", p.ID, "")
		require.Error(t, err)
		assert.Empty(t, h.hub.executes)
	})
	t.Run("the first person twice", func(t *testing.T) {
		h := newBreakGlass(t)
		p := h.breakGlass("bob")
		_, err := h.because("alice", p.ID, "Checkout is down")
		require.NoError(t, err)
		_, err = h.because("alice", p.ID, "")
		require.Error(t, err)
		assert.Empty(t, h.hub.executes)
	})
	t.Run("in advance", func(t *testing.T) {
		h := newBreakGlass(t)
		h.hub.mu.Lock()
		h.hub.served.Policy.Standing = true
		h.hub.mu.Unlock()
		p := h.breakGlass("bob")
		_, err := h.ApproveWith(t.Context(), h.person("alice"), p.ID, h.version(p.ID), ApproveOptions{Reason: "x", DontAskAgain: true})
		require.ErrorIs(t, err, ErrNotInAdvance)
	})
}

// A break-glass change that may have happened leaves its target as adrift as one that did.
func TestTesterABreakGlassChangeThatMayHaveHappenedLeavesAFollowUp(t *testing.T) {
	for name, end := range map[string]error{"no answer": status.Error(codes.Unavailable, "the connection broke"), "out of time": status.Error(codes.DeadlineExceeded, "too slow")} {
		t.Run(name, func(t *testing.T) {
			h := newBreakGlass(t)
			h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
				return nil, nil, end
			}
			p := h.breakGlass("bob")
			_, err := h.because("alice", p.ID, "Checkout is down")
			require.NoError(t, err)
			p, err = h.because("admin", p.ID, "")
			require.NoError(t, err)
			require.Equal(t, CodeOutcomeUnknown, p.ErrorCode)
			assert.Equal(t, FollowUpOpen, p.FollowUp)
		})
	}
}

func TestTesterAReceiptPutWhereNoneCameShows(t *testing.T) {
	forged := `UPDATE task_action_proposals SET execute_receipt = '{"status":"verified","duration_ms":1}' WHERE id = $1`
	verify := func(h *harness) *LogVerification {
		v, err := h.VerifyLog(h.t.Context(), LogHead{})
		require.NoError(h.t, err)
		return v
	}
	t.Run("no answer came", func(t *testing.T) {
		h := newHarness(t)
		h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
			return nil, nil, status.Error(codes.Unavailable, "gone")
		}
		p := h.propose(h.request("bob", "scale"))
		_, err := h.approve("alice", p.ID)
		require.NoError(t, err)
		h.logVerifies()
		h.exec(forged, p.ID)
		assert.False(t, verify(h).Valid)
	})
	t.Run("its server went away", func(t *testing.T) {
		h := newHarness(t)
		p := h.propose(h.request("bob", "scale"))
		h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
			h.clock = h.clock.Add(2 * executingStale)
			require.NoError(t, h.Sweep(t.Context()))
			h.exec(forged, p.ID)
			return nil, nil, status.Error(codes.Unavailable, "gone")
		}
		_, err := h.approve("alice", p.ID)
		require.NoError(t, err)
		assert.False(t, verify(h).Valid)
	})
}

// Whatever text a runner puts in a receipt, the hash of what the database gives back is the one that was logged.
func TestTesterOddTextInAReceiptIsNoFalseAlarm(t *testing.T) {
	h := newHarness(t)
	h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		r := verified("")
		at := h.clock.Add(123456789 * time.Nanosecond).In(time.FixedZone("x", 3600))
		r.Summary, r.FinishedAt, r.DurationMS, r.Signed = "<a & b>\u2028\x00\xff \U0001F600 \\u0000", &at, math.MaxInt64, []byte{0, 255}
		return &pluginsdk.ToolResult{Target: target(call.Request), TargetKind: "kubernetes/deployment", Summary: "done"}, r, nil
	}
	p := h.propose(h.request("bob", "scale"))
	p, err := h.approve("alice", p.ID)
	require.NoError(t, err)
	require.Equal(t, StatusSucceeded, p.Status, p.Error)
	h.logVerifies()
}

func TestTesterNothingFollowsTheLastLineOfAnExport(t *testing.T) {
	h := newHarness(t)
	for range 3 {
		require.NoError(t, h.logEvent(t.Context(), Entry{Kind: EventRead, Actor: "user:alice"}))
	}
	var out bytes.Buffer
	require.NoError(t, h.ExportLog(t.Context(), h.principal("admin"), &out))
	first, _, _ := strings.Cut(out.String(), "\n")
	for _, more := range []string{first, "x", "]", "}" + first, "]\n" + first} {
		v, err := VerifyExport(strings.NewReader(out.String()+more), LogHead{})
		if err == nil {
			assert.False(t, v.Valid, "followed by %q", more[:min(len(more), 12)])
		}
	}
	empty := newHarness(t)
	out.Reset()
	require.NoError(t, empty.ExportLog(t.Context(), empty.principal("admin"), &out))
	v, err := VerifyExport(&out, LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, v.Problem)
}

func TestTesterAStopAtAnyMomentBeforeSendingSendsNothing(t *testing.T) {
	for _, at := range []int{1, 2} {
		h := newHarness(t)
		p := h.propose(h.request("bob", "scale"))
		seen := 0
		h.deps.Switches = switchFunc(func() {
			if seen++; seen == at {
				_, err := h.Pause(t.Context(), h.principal("admin"), "incident")
				assert.NoError(t, err)
			}
		})
		got, err := h.approve("alice", p.ID)
		t.Logf("stopped at look %d of %d: %v, %v, sent %d", at, seen, got != nil && got.Status == StatusRefused, err, len(h.hub.executes))
		if seen >= at {
			assert.Empty(t, h.hub.executes)
		}
		h.logVerifies()
	}
}

func TestTesterAStopDuringAnUndoLeavesTheChangeUndoneByNobody(t *testing.T) {
	h := newBreakGlass(t)
	p := h.broken()
	u, err := h.Undo(t.Context(), h.person("alice"), p.ID)
	require.NoError(t, err)
	_, err = h.because("alice", u.ID, "It is over")
	require.NoError(t, err)
	who := h.person("admin")
	h.deps.Hub = &slowHub{fakeHub: h.hub, during: func() {
		_, err := h.Pause(t.Context(), h.principal("admin"), "incident")
		assert.NoError(t, err)
	}}
	u, err = h.ApproveWith(t.Context(), who, u.ID, h.version(u.ID), ApproveOptions{})
	require.NoError(t, err)
	assert.Equal(t, CodeOutcomeUnknown, u.ErrorCode)
	orig := h.reload(p.ID)
	assert.Equal(t, []string{StatusSucceeded, FollowUpOpen}, []string{orig.Status, orig.FollowUp})
	h.logVerifies()
}

// A server of the release before knows neither the hash, the reason nor the follow-up.
func TestTesterEntriesOfTheReleaseBeforeStillVerify(t *testing.T) {
	h := newHarness(t)
	p := h.propose(h.request("bob", "scale"))
	require.NoError(t, pgx.BeginFunc(t.Context(), h.pool, func(tx pgx.Tx) error {
		for _, kind := range []string{EventReplanned, EventExecuting, EventSucceeded} {
			if err := Append(t.Context(), tx, h.clock, Entry{ProposalID: p.ID, Kind: kind, Actor: byMarmot}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(t.Context(), `UPDATE task_action_proposals SET status = 'succeeded', plan_receipt = '{"status":"verified"}', execute_receipt = '{"status":"verified"}' WHERE id = $1`, p.ID)
		return err
	}))
	h.logVerifies()
}

// Sweep closes a break-glass change whose server went away and leaves a follow-up. An answer that comes after all is worth more.
func TestTesterALateAnswerAfterASweepAndItsFollowUp(t *testing.T) {
	ran := func(h *harness, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		params := map[string]any{"namespace": "payments", "name": "api", "replicas": int64(3)}
		return &pluginsdk.ToolResult{Target: target(call.Request), TargetKind: "kubernetes/deployment", Summary: "done", Undo: &pluginsdk.ToolRequest{Tool: call.Request.Tool, Params: params}}, verified(""), nil
	}
	refused := func(*harness, pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		return nil, nil, status.Error(codes.PermissionDenied, "refused by the runner's policy")
	}
	for name, tc := range map[string]struct {
		answer func(*harness, pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error)
		done   bool
		status string
		want   string
	}{
		"it ran":                                  {answer: ran, status: StatusSucceeded, want: FollowUpOpen},
		"it ran and somebody has followed up":     {answer: ran, done: true, status: StatusSucceeded, want: FollowUpDone},
		"it never ran, so there is nothing to do": {answer: refused, status: StatusRefused, want: "not open"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newBreakGlass(t)
			p := h.breakGlass("bob")
			h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
				h.clock = h.clock.Add(2 * executingStale)
				require.NoError(t, h.Sweep(t.Context()))
				swept := h.reload(p.ID)
				assert.Equal(t, []string{CodeOutcomeUnknown, FollowUpOpen}, []string{swept.ErrorCode, swept.FollowUp})
				if tc.done {
					_, err := h.FollowedUp(t.Context(), h.person("bob"), p.ID)
					require.NoError(t, err)
				}
				return tc.answer(h, call)
			}
			_, err := h.because("alice", p.ID, "Checkout is down")
			require.NoError(t, err)
			_, err = h.because("admin", p.ID, "")
			require.NoError(t, err)
			got := h.reload(p.ID)
			assert.Equal(t, tc.status, got.Status)
			if tc.want == "not open" {
				assert.NotEqual(t, FollowUpOpen, got.FollowUp)
			} else {
				assert.Equal(t, tc.want, got.FollowUp)
			}
			opened := 0
			for _, k := range kinds(h.events(p.ID)) {
				if k == EventFollowUpOpened {
					opened++
				}
			}
			assert.Equal(t, 1, opened)
			h.logVerifies()
		})
	}
}

func TestTesterAnUndoWhoseServerWentAway(t *testing.T) {
	for _, followed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before anyone followed up", true: "after somebody did"}[followed], func(t *testing.T) {
			h := newBreakGlass(t)
			p := h.broken()
			if followed {
				_, err := h.FollowedUp(t.Context(), h.person("bob"), p.ID)
				require.NoError(t, err)
			}
			u, err := h.Undo(t.Context(), h.person("alice"), p.ID)
			require.NoError(t, err)
			orig, undo := FollowUpOpen, ""
			if followed {
				orig, undo = FollowUpDone, FollowUpOpen
			}
			answer := h.hub.onExecute
			h.hub.onExecute = func(call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
				h.clock = h.clock.Add(2 * executingStale)
				require.NoError(t, h.Sweep(t.Context()))
				require.NoError(t, h.Sweep(t.Context()))
				assert.Equal(t, []string{orig, undo}, []string{h.reload(p.ID).FollowUp, h.reload(u.ID).FollowUp}, "swept")
				h.logVerifies()
				return answer(call)
			}
			_, err = h.because("alice", u.ID, "It is over")
			require.NoError(t, err)
			_, err = h.because("admin", u.ID, "")
			require.NoError(t, err)
			require.Equal(t, StatusUndone, h.reload(p.ID).Status)
			assert.Equal(t, []string{FollowUpDone, undo}, []string{h.reload(p.ID).FollowUp, h.reload(u.ID).FollowUp}, "answered")
			h.logVerifies()
		})
	}
}
