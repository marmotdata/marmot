package actions

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// An agent that looks and then restarts is started on time and asks for its change a moment later, once the model has answered, which takes longer one time than another. Hourly and half-hourly are ordinary schedules, and neither is a change that is wanted again at once.
func TestUsefulAScheduleIsNotHeldUpByHowLongTheModelTakes(t *testing.T) {
	for _, every := range []time.Duration{time.Hour, 30 * time.Minute} {
		t.Run(every.String(), func(t *testing.T) {
			h := newStanding(t)
			h.exactly(readBefore(h.request("bob", "rollout_restart")))
			start := h.clock.Add(time.Hour)
			rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // how long a model takes is no secret
			asked, first := 0, -1
			for i := range 24 {
				h.clock = start.Add(time.Duration(i) * every).Add(time.Duration(10+rng.IntN(50)) * time.Second)
				if p := h.propose(readBefore(h.request("bob", "rollout_restart"))); p.Status != StatusSucceeded {
					if asked++; first < 0 {
						first = i
						t.Logf("run %d: %s", i+1, p.ApprovalReason)
					}
				}
			}
			t.Logf("asked in %d of 24 runs", asked)
			assert.Zero(t, asked, "first asked in run %d", first+1)
		})
	}
}

// The Kubernetes plugin's plan ends with the run that asked in an annotation, as those of other plugins do in a note or a footer. The end is the same all the same, or whoever ticks the box is asked every time.
func TestUsefulARunInThePlanIsNotAnotherEnd(t *testing.T) {
	for name, stamped := range map[string]bool{"control: no run in it": false, "the run that asked": true} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			h.hub.respecify("label", func(s *pluginsdk.ToolSpec) {
				s.Name, s.Title, s.Inverse = "rollout_undo", "Roll back a Deployment", "rollout_undo"
			})
			h.hub.policy("label", func(s *pluginserve.ToolSummary) { s.Name = "rollout_undo" })
			h.hub.plan = func(p *pluginsdk.ToolPlan) {
				after := map[string]any{"image": "app:v1"}
				if stamped {
					after["marmot.io/origin"] = h.hub.plans[len(h.hub.plans)-1].Request.Origin
				}
				p.Before = json.RawMessage(`{"image":"app:v2"}`)
				p.After, _ = json.Marshal(after)
			}
			req := readBefore(h.request("bob", "rollout_undo"))
			h.exactly(req)
			h.clock = h.clock.Add(24 * time.Hour)
			p := h.propose(readBefore(h.request("bob", "rollout_undo")))
			assert.Equal(t, StatusSucceeded, p.Status, "from v2 to v1 again, and it asks: %s", p.ApprovalReason)
		})
	}
}

// The Kubernetes plugin's plan holds only what differs, and it notes on the workload who asked last. So who asked is in the first plan and, asked by the same person, in none after it. The rollback is the same all the same: v2 was deployed again and goes back to v1.
func TestUsefulWhoAskedLastIsNotAnotherEnd(t *testing.T) {
	for name, stamped := range map[string]bool{"control: nobody in it": false, "who asked last": true} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			h.hub.respecify("label", func(s *pluginsdk.ToolSpec) {
				s.Name, s.Title, s.Inverse = "rollout_undo", "Roll back a Deployment", "rollout_undo"
			})
			h.hub.policy("label", func(s *pluginserve.ToolSummary) { s.Name = "rollout_undo" })
			last := ""
			h.hub.plan = func(p *pluginsdk.ToolPlan) {
				after := map[string]any{"image": "app:v1"}
				if by := h.hub.plans[len(h.hub.plans)-1].Request.Identity; stamped && by != last {
					after["marmot.io/actor"] = by
				}
				p.Before = json.RawMessage(`{"image":"app:v2"}`)
				p.After, _ = json.Marshal(after)
			}
			req := readBefore(h.request("bob", "rollout_undo"))
			h.exactly(req)
			last = h.hub.plans[len(h.hub.plans)-1].Request.Identity
			require.NotEmpty(t, last)
			h.clock = h.clock.Add(24 * time.Hour)
			p := h.propose(readBefore(h.request("bob", "rollout_undo")))
			assert.Equal(t, StatusSucceeded, p.Status, "from v2 to v1 again for the same person, and it asks: %s", p.ApprovalReason)
		})
	}
}

// undoTo serves a rollback that may leave out its version, whose plan goes from the first state to the second. ACTOR and ORIGIN in them are who asks and from where.
func (h *harness) undoTo(before, after *string) {
	h.hub.respecify("label", func(s *pluginsdk.ToolSpec) {
		s.Name, s.Title, s.Inverse = "rollout_undo", "Roll back a Deployment", "rollout_undo"
	})
	h.hub.policy("label", func(s *pluginserve.ToolSummary) { s.Name = "rollout_undo" })
	h.hub.plan = func(p *pluginsdk.ToolPlan) {
		req := h.hub.plans[len(h.hub.plans)-1].Request
		fill := strings.NewReplacer("ACTOR", req.Identity, "ORIGIN", req.Origin)
		p.Before, p.After = json.RawMessage(fill.Replace(*before)), json.RawMessage(fill.Replace(*after))
	}
}

// The Kubernetes plugin's plan holds what differs, so what a rollback takes away is in the state before and nowhere in the one after. Taking back a restart is approved, and the next rollback would take away that no container runs as root.
func TestUsefulWhatARollbackTakesAwayIsPartOfItsEnd(t *testing.T) {
	const restarted = `{"template":{"annotations":{"restartedAt":"2026-12-01"}}}`
	for name, tc := range map[string]struct{ before, want string }{
		"control: the same is taken away": {restarted, StatusSucceeded},
		"another field is taken away":     {`{"template":{"securityContext":{"runAsNonRoot":true}}}`, StatusPending},
		"more is taken away":              {`{"template":{"annotations":{"restartedAt":"2026-12-01"},"nodeSelector":{"zone":"eu"}}}`, StatusPending},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			before, after := restarted, `{"metadata":{"marmot.io/actor":"ACTOR","marmot.io/origin":"ORIGIN"}}`
			h.undoTo(&before, &after)
			h.exactly(readBefore(h.request("bob", "rollout_undo")))
			before = tc.before
			h.clock = h.clock.Add(24 * time.Hour)
			assert.Equal(t, tc.want, h.propose(readBefore(h.request("bob", "rollout_undo"))).Status)
		})
	}
}

// The next release that fails is seldom the last one with another number: it has a new environment variable, or a second container. The way back leads to the same v1, and the plan shows all of its containers.
func TestUsefulTheWayBackFromAnotherReleaseIsTheSame(t *testing.T) {
	for name, before := range map[string]string{
		"control: only another image":   `{"containers":[{"name":"app","image":"app:v3"}]}`,
		"with an environment variable":  `{"containers":[{"name":"app","image":"app:v3","env":[{"name":"FLAG","value":"1"}]}]}`,
		"with a second container in it": `{"containers":[{"name":"app","image":"app:v3"},{"name":"proxy","image":"proxy:1"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			was, after := `{"containers":[{"name":"app","image":"app:v2"}]}`, `{"containers":[{"name":"app","image":"app:v1"}]}`
			h.undoTo(&was, &after)
			h.exactly(readBefore(h.request("bob", "rollout_undo")))
			was = before
			h.clock = h.clock.Add(24 * time.Hour)
			p := h.propose(readBefore(h.request("bob", "rollout_undo")))
			assert.Equal(t, StatusSucceeded, p.Status, "to the same v1, and it asks: %s", p.ApprovalReason)
		})
	}
}

// A state that is too large to keep cannot be compared, so such a rollback asks and its card offers no approval in advance. A change that leaves no value open is not compared, and is not held up.
func TestUsefulAStateTooLargeToKeepAsks(t *testing.T) {
	large := `{"image":"app:v1","note":"` + strings.Repeat("x", maxShownJSON) + `"}`
	for name, tc := range map[string]struct{ before, after string }{
		"before": {large, `{"image":"app:v1"}`},
		"after":  {`{"image":"app:v2"}`, large},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			before, after := `{"image":"app:v2"}`, `{"image":"app:v1"}`
			h.undoTo(&before, &after)
			h.exactly(readBefore(h.request("bob", "rollout_undo")))
			before, after = tc.before, tc.after
			h.clock = h.clock.Add(24 * time.Hour)
			p := h.propose(readBefore(h.request("bob", "rollout_undo")))
			require.Equal(t, StatusPending, p.Status)
			_, err := h.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
			t.Log(err)
			assert.Error(t, err)
		})
	}
	t.Run("control: nothing left open", func(t *testing.T) {
		h := newStanding(t)
		h.hub.plan = func(p *pluginsdk.ToolPlan) { p.After = json.RawMessage(large) }
		h.exactly(readBefore(h.request("bob", "scale")))
		h.clock = h.clock.Add(24 * time.Hour)
		p := h.propose(readBefore(h.request("bob", "scale")))
		assert.Equal(t, StatusSucceeded, p.Status, p.ApprovalReason)
	})
}

// Leaving out who asked hides no other difference between two ends.
func TestUsefulLeavingOutWhoAskedHidesNoOtherChange(t *testing.T) {
	const approved = `{"image":"app:v1","by":"ACTOR","from":"ORIGIN","owners":["ACTOR"],"note":"for ACTOR"}`
	for name, tc := range map[string]struct{ after, want string }{
		"control: the same":                {approved, StatusSucceeded},
		"control: who asked is not noted":  {`{"image":"app:v1","owners":["ACTOR"],"note":"for ACTOR"}`, StatusSucceeded},
		"another image":                    {`{"image":"app:v2","by":"ACTOR","from":"ORIGIN","owners":["ACTOR"],"note":"for ACTOR"}`, StatusPending},
		"somebody else than who asked":     {`{"image":"app:v1","by":"user:mallory","from":"ORIGIN","owners":["ACTOR"],"note":"for ACTOR"}`, StatusPending},
		"who asked where the image was":    {`{"image":"ACTOR","by":"ACTOR","from":"ORIGIN","owners":["ACTOR"],"note":"for ACTOR"}`, StatusPending},
		"who asked is no longer in a list": {`{"image":"app:v1","by":"ACTOR","from":"ORIGIN","owners":[],"note":"for ACTOR"}`, StatusPending},
		"who asked is not in a text":       {`{"image":"app:v1","by":"ACTOR","from":"ORIGIN","owners":["ACTOR"],"note":"for "}`, StatusPending},
		"who asked with a space after":     {`{"image":"app:v1","by":"ACTOR ","from":"ORIGIN","owners":["ACTOR"],"note":"for ACTOR"}`, StatusPending},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			before, after := `{"image":"app:v3"}`, approved
			h.undoTo(&before, &after)
			h.exactly(readBefore(h.request("bob", "rollout_undo")))
			after = tc.after
			h.clock = h.clock.Add(24 * time.Hour)
			assert.Equal(t, tc.want, h.propose(readBefore(h.request("bob", "rollout_undo"))).Status)
		})
	}
}

// A change that was sent and found its target moved on did not run, so the approval was not used and no card may say that Marmot did it.
func TestUsefulWhatDidNotRunIsNotAUse(t *testing.T) {
	h := newStanding(t)
	h.exactly(readBefore(h.request("bob", "rollout_restart")))
	h.hub.onExecute = func(pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error) {
		err := status.Error(codes.FailedPrecondition, "it moved on")
		return nil, verified(err.Error()), err
	}
	p := h.propose(readBefore(h.request("bob", "rollout_restart")))
	require.Equal(t, StatusStale, p.Status, p.Error)
	h.hub.onExecute = nil
	h.clock = h.clock.Add(time.Minute)
	p = h.propose(readBefore(h.request("bob", "rollout_restart")))
	assert.Equal(t, StatusSucceeded, p.Status, "it asks: %s", p.ApprovalReason)
	assert.NotContains(t, p.ApprovalReason, "Marmot did this", "it did not")
}

// What says that Marmot did this is about this change. Another number under a wide approval was another change.
func TestUsefulTheCardSaysDidThisOnlyOfThisChange(t *testing.T) {
	h := newStanding(t)
	h.dontAsk("alice", "scale")
	six := h.request("bob", "scale")
	six.Params["replicas"] = float64(6)
	require.Equal(t, StatusSucceeded, h.propose(six).Status)
	h.clock = h.clock.Add(5 * time.Minute)
	p := h.propose(readBefore(h.request("bob", "scale")))
	t.Logf("%s to 4 after 6: %s", p.Status, p.ApprovalReason)
	if p.Status == StatusPending {
		assert.NotContains(t, p.ApprovalReason, "Marmot did this", "it scaled to 6, and to 4 a person approved")
	}
}

// One approval that rests holds up no other: another target, another tool, another person's.
func TestUsefulAnApprovalThatRestsHoldsUpNoOther(t *testing.T) {
	h := newStanding(t)
	web := func(tool string) Request {
		r := readBefore(h.request("bob", tool))
		r.Params["name"] = "web"
		return r
	}
	api := func(tool string) Request { return readBefore(h.request("carol", tool)) }
	for _, req := range []Request{api("rollout_restart"), web("rollout_restart"), api("scale")} {
		h.exactly(req)
	}
	for round := range 3 {
		h.clock = h.clock.Add(time.Hour)
		for _, req := range []Request{api("rollout_restart"), web("rollout_restart"), api("scale")} {
			h.clock = h.clock.Add(time.Second)
			p := h.propose(req)
			assert.Equal(t, StatusSucceeded, p.Status, "round %d, %s on %s: %s", round, p.Action, p.Target, p.ApprovalReason)
		}
		assert.Equal(t, StatusPending, h.propose(api("rollout_restart")).Status, "control: the same one again rests")
	}
}

// What somebody does with a card that waits because its approval rests, and what the next runs then do.
func TestUsefulAfterACardThatWaitsIsDecided(t *testing.T) {
	restart := func(h *harness) *Proposal { return h.propose(readBefore(h.request("bob", "rollout_restart"))) }
	for name, tc := range map[string]struct {
		decide func(h *harness, p *Proposal)
		// next is how a run a minute after the decision ends, and later one after half an hour more.
		next, later string
	}{
		"approved": {func(h *harness, p *Proposal) {
			p, err := h.approve("alice", p.ID)
			require.NoError(h.t, err)
			require.Equal(h.t, StatusSucceeded, p.Status, p.Error)
		}, StatusPending, StatusSucceeded},
		"approved and not asked again": {func(h *harness, p *Proposal) {
			p, err := h.ApproveWith(h.t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
			require.NoError(h.t, err)
			require.Equal(h.t, StatusSucceeded, p.Status, p.Error)
			require.Len(h.t, h.rulesOf("alice"), 1)
		}, StatusSucceeded, StatusSucceeded},
		"planned again, then approved and not asked again": {func(h *harness, p *Proposal) {
			why := p.ApprovalReason
			p, err := h.Replan(h.t.Context(), h.person("alice"), p.ID)
			require.NoError(h.t, err)
			assert.Equal(h.t, StatusPending, p.Status, "planning again asks, and does not run it")
			assert.Equal(h.t, why, p.ApprovalReason)
			assert.True(h.t, p.ApprovalReasonRead)
			can, err := h.Can(h.t.Context(), h.signIn("alice", time.Minute), p.ID)
			require.NoError(h.t, err)
			assert.True(h.t, can[p.ID].DontAskAgain.Allowed, can[p.ID].DontAskAgain.Reason)
			p, err = h.ApproveWith(h.t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
			require.NoError(h.t, err)
			require.Equal(h.t, StatusSucceeded, p.Status, p.Error)
		}, StatusSucceeded, StatusSucceeded},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStanding(t)
			h.exactly(readBefore(h.request("bob", "rollout_restart")))
			h.clock = h.clock.Add(time.Hour)
			require.Equal(t, StatusSucceeded, restart(h).Status)
			h.clock = h.clock.Add(10 * time.Minute)
			p := restart(h)
			require.Equal(t, StatusPending, p.Status)
			tc.decide(h, h.reload(p.ID))
			h.clock = h.clock.Add(time.Minute)
			p = restart(h)
			assert.Equal(t, tc.next, p.Status, p.ApprovalReason)
			h.clock = h.clock.Add(31 * time.Minute)
			p = restart(h)
			assert.Equal(t, tc.later, p.Status, p.ApprovalReason)
			h.logVerifies()
		})
	}
}

// What people read of a card that waits, wherever they are asked.
func TestUsefulWhatPeopleReadOfACardThatWaits(t *testing.T) {
	h := newStanding(t)
	h.exactly(readBefore(h.request("bob", "rollout_restart")))
	h.clock = h.clock.Add(time.Hour)
	require.Equal(t, StatusSucceeded, h.propose(readBefore(h.request("bob", "rollout_restart"))).Status)
	h.announcer.take()
	h.clock = h.clock.Add(10 * time.Minute)
	p := h.propose(readBefore(h.request("bob", "rollout_restart")))
	for _, l := range h.card(p).Lines(p) {
		t.Log(l)
	}
	for _, n := range h.announcer.take() {
		t.Logf("%+v", n)
	}
	can, err := h.Can(t.Context(), h.signIn("alice", time.Minute), p.ID)
	require.NoError(t, err)
	t.Log(can[p.ID].Says)
	assert.Contains(t, toDecide(p), "that approval was already used at ")
}
