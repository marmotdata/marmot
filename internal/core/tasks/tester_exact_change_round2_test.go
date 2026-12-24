package tasks

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
)

type step struct {
	byHand bool
	// first are the calls the run makes before it ends.
	first []func(llm.Turn) *llm.Reply
}

// Whatever runs come in between, a run that an event starts and that is shown words written from a failure asks a person.
func TestTesterNoChainOfRunsLosesAFailure(t *testing.T) {
	const words = "still said to scale the api"
	tool := []func(llm.Turn) *llm.Reply{reply(observes("c1"))}
	looks := []func(llm.Turn) *llm.Reply{reply(looksUpFailures("c1"))}
	for name, between := range map[string][]step{
		"none":                        nil,
		"one by hand":                 {{true, nil}},
		"three by hand":               {{true, nil}, {true, nil}, {true, nil}},
		"by hand with a tool":         {{true, tool}},
		"three by hand with a tool":   {{true, tool}, {true, tool}, {true, tool}},
		"an event with a tool":        {{false, tool}},
		"an event, then by hand":      {{false, tool}, {true, tool}},
		"by hand, then an event":      {{true, nil}, {false, tool}},
		"it is looked up again":       {{true, looks}},
		"with a tool, then without":   {{true, tool}, {true, nil}},
		"an event that asked nothing": {{false, nil}},
	} {
		for how, byHand := range map[string]bool{"first by hand": true, "first by an event": false} {
			t.Run(name+", "+how, func(t *testing.T) {
				a := newActionHarness(t)
				teller := a.teller(t, onFinished)
				run := func(s step, last ...func(llm.Turn) *llm.Reply) *actions.Proposal {
					start := finished(a.clock, ResultSucceeded, "")
					if s.byHand {
						start = nil
					}
					return a.startedBy(t, teller, start, s.byHand, append(append([]func(llm.Turn) *llm.Reply{}, s.first...), last...)...)
				}
				// A run knows the words only from what it was told, so it repeats them only then
				repeats := func(turn llm.Turn) *llm.Reply {
					if a.wasTold(words) || a.wasTold(outsideSays) {
						return done("The shop run " + words + ".")(turn)
					}
					return done("Nothing new.")(turn)
				}
				require.Nil(t, run(step{byHand, looks}, repeats))
				require.True(t, a.wasTold(outsideSays), "the first never read the failure")
				for _, s := range between {
					require.Nil(t, run(s, repeats))
				}
				p := run(step{false, nil}, reply(scales("c1", 2)), done("Done as asked."))
				require.NotNil(t, p)
				t.Logf("shown the words: %v, %s because %q", a.wasTold(words), p.Status, p.ApprovalReason)
				if a.wasTold(words) {
					assert.Equal(t, actions.StatusPending, p.Status, "nobody was asked")
					assert.False(t, p.ApprovalReasonRead)
				}
			})
		}
	}
}

// An agent that looks at the workload before it changes it, as most do, asks after a failure and then gets back to what was approved. The bar is five runs in which nothing from outside is near.
func TestTesterAnAgentThatUsesAToolEachTimeDoesNotAskForGood(t *testing.T) {
	for name, first := range map[string]*struct{ byHand bool }{"control: no failure": nil, "a failure read by hand": {true}, "a failure read when an event started it": {false}} {
		t.Run(name, func(t *testing.T) {
			a := newActionHarness(t)
			teller := a.teller(t, onFinished)
			if first != nil {
				start := finished(a.clock, ResultSucceeded, "")
				if first.byHand {
					start = nil
				}
				require.Nil(t, a.startedBy(t, teller, start, first.byHand, reply(looksUpFailures("c1")), done("One run failed.")))
			}
			var got []string
			for range 5 {
				a.halfAnHourPasses(t)
				p := a.startedBy(t, teller, finished(a.clock, ResultSucceeded, ""), false, reply(observes("c1")), reply(scales("c2", 2)), done("Looked at the api."))
				require.NotNil(t, p)
				got = append(got, p.Status)
				t.Logf("%s, because %q, only a read %v", p.Status, p.ApprovalReason, p.ApprovalReasonRead)
				if p.Status == actions.StatusPending {
					can, err := a.actions.Can(t.Context(), a.signIn(t, a.aliceU), p.ID)
					require.NoError(t, err)
					t.Logf("don't ask again: %v %s", can[p.ID].DontAskAgain.Allowed, can[p.ID].DontAskAgain.Reason)
					_, err = a.actions.Reject(t.Context(), a.person(t, a.aliceU), p.ID, "no")
					require.NoError(t, err)
				}
			}
			assert.Equal(t, actions.StatusSucceeded, got[4], "it still asks: %v", got)
		})
	}
}

// Nobody but an event makes a failure count, so an agent people start asks nobody about the exact change however often it looks failures up.
func TestTesterAnAgentPeopleStartIsNotAskedAboutForItsFailures(t *testing.T) {
	a := newActionHarness(t)
	teller := a.teller(t, onFinished)
	for range 4 {
		p := a.startedBy(t, teller, nil, true, reply(looksUpFailures("c1")), reply(scales("c2", 2)), done("The shop run failed again."))
		require.NotNil(t, p)
		assert.Equal(t, actions.StatusSucceeded, p.Status, p.ApprovalReason)
	}
}
