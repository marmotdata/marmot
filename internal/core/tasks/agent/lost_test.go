package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

// lostEach loses the answer to every change; an empty state is a change that left no record.
type lostEach struct {
	actingBackend
	ends []Change
	n    int
}

func (b *lostEach) ProposeAction(_ context.Context, c ProposeCall) (*Change, error) {
	end := b.ends[b.n]
	b.n++
	if end.State != "" {
		end.ID, end.Action, end.Source = fmt.Sprint("p", b.n), c.Action, c.Source
		b.changes = append(b.changes, end)
	}
	return nil, errors.New("connection reset by peer")
}

func h3Lead(t *testing.T, ends ...Change) *Result {
	t.Helper()
	cfg := actingConfig()
	cfg.Actions.MaxProposals = 3
	var replies []any
	for i := range ends {
		replies = append(replies, calls(call(fmt.Sprint("p", i+1), toolProposeAction, h3Propose())))
	}
	replies = append(replies, calls(submitCall("c1", "Done as far as I know.")))
	out := runOn(context.Background(), &llmtest.Scripted{Replies: replies}, &lostEach{ends: ends}, &recorder{}, cfg)
	if out.Failure != nil {
		t.Fatal(out.Failure)
	}
	lead, _, _ := strings.Cut(out.Result.Summary, "\n\n")
	t.Logf("%s (%d named)", lead, len(out.Result.UnknownChanges))
	return out.Result
}

var (
	h3Made    = Change{State: ChangeSucceeded, Became: "A change was made"}
	h3Failed  = Change{State: ChangeFailed, Became: "A change failed"}
	h3Unknown = Change{State: ChangeUnknown, Became: "A change may have run"}
	h3Running = Change{State: ChangeRunning, Became: "A change is running"}
	h3Refused = Change{State: ChangeRefused, Became: "A change was refused"}
	h3Waits   = Change{State: ChangeWaiting}
)

func TestH3LeadsOneByOne(t *testing.T) {
	for _, c := range []Change{h3Made, h3Failed, h3Unknown, h3Running, h3Refused, h3Waits, {}} {
		h3Lead(t, c)
	}
	h3Lead(t, h3Made, h3Failed)
	h3Lead(t, h3Waits, h3Unknown)
}

// Two changes were lost and one left no record: what became of that one is not known, and the lead has to say so.
func TestH3OneOfTwoLeftNoRecord(t *testing.T) {
	if r := h3Lead(t, h3Made, Change{}); !strings.Contains(r.Summary, "not known") {
		t.Error("the change without a record is not mentioned")
	}
}

// Two changes were made. One sentence that says a change was made hides the second.
func TestH3TwoWithTheSameEnd(t *testing.T) {
	if r := h3Lead(t, h3Made, h3Made); strings.Contains(r.Summary, "its record said: A change was made.") {
		t.Error("two were made, and it says one")
	}
}

func h3Propose() map[string]any {
	return map[string]any{"source": "k8s", "action": "rollout_restart", "params": map[string]any{}, "reason": "It has a stale lock."}
}

// What the lead says for each number of lost answers and of records.
func TestTheLeadCountsTheLostAnswers(t *testing.T) {
	const one, two = "Marmot lost the answer to a change this run asked for", "Marmot lost the answers to 2 changes this run asked for"
	for want, ends := range map[string][]Change{
		one + ". When the run ended, its record said: A change was made.":                                                    {h3Made},
		one + ", so it is not known here whether it was made.":                                                               {{}},
		two + ". When the run ended, their records said: A change was made; A change was made.":                              {h3Made, h3Made},
		two + ". When the run ended, their records said: A change waits for approval; A change may have run.":                {h3Waits, h3Unknown},
		two + ". When the run ended, the records found said: A change was made. It is not known whether the rest were made.": {h3Made, {}},
		two + ", so it is not known here whether they were made.":                                                            {{}, {}},
	} {
		if lead, _, _ := strings.Cut(h3Lead(t, ends...).Summary, "\n\n"); lead != want {
			t.Errorf("%q, not %q", lead, want)
		}
	}
}
