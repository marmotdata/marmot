package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// broker is an approval service whose changes outlive the conversation: state is how each stands, whoever moved it.
type broker struct {
	t *testing.T
	// asks are the refs the next calls to scale ask for.
	asks    []string
	state   map[string]*ActionState
	decided []Decision
	// after is how a change stands once the person has decided.
	after *ActionState
	err   error
	undo  *Action
	// open are the refs that wait while the model goes on.
	open []string
}

func (b *broker) Defs(context.Context, Caller) []llm.ToolDef {
	return []llm.ToolDef{{Name: "scale", Description: "Scale something."}}
}

func (b *broker) Call(ctx context.Context, _ Caller, _ string, _ llm.ToolCall) (modelconn.Result, *Action) {
	if !origin.IsAssistant(ctx) {
		b.t.Error("a call of the model's was not marked as the assistant's")
	}
	ref := b.asks[0]
	b.asks = b.asks[1:]
	if slices.Contains(b.open, ref) {
		return modelconn.Result{ToolResult: llm.ToolResult{Content: "Which one?"}}, &Action{Ref: ref, Open: true, Summary: "Scale", Display: &Display{Title: "Scale " + ref, Verb: "Approve"}}
	}
	return modelconn.Result{ToolResult: llm.ToolResult{Content: "It waits for ada."}}, &Action{Ref: ref, Stays: true, Summary: "Scale", Display: &Display{Title: "Scale " + ref, Verb: "Approve"}}
}

func (b *broker) Decide(ctx context.Context, _ Caller, ref string, d Decision) (*ActionState, error) {
	if origin.IsAssistant(ctx) {
		b.t.Error("a decision of the person's was marked as the assistant's")
	}
	if b.err != nil {
		return nil, b.err
	}
	b.decided = append(b.decided, d)
	b.state[ref] = b.after
	return b.after, nil
}

func (b *broker) Undo(context.Context, Caller, string) (*Action, error) { return b.undo, b.err }

func (b *broker) State(ctx context.Context, _ Caller, refs []string) map[string]*ActionState {
	if origin.IsAssistant(ctx) {
		b.t.Error("what the person may do was asked as the assistant")
	}
	out := map[string]*ActionState{}
	for _, ref := range refs {
		if st := b.state[ref]; st != nil {
			out[ref] = st
		}
	}
	return out
}

func status(s, result string) *ActionState { return &ActionState{Status: s, Result: result} }

func lastTurn(h *harness) llm.Turn { return h.model.Turns[len(h.model.Turns)-1] }

func TestAChangeThatWaitsForSomeoneElseHoldsNothingUp(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", "scale", map[string]any{})), answer("I asked ada."), answer("Still waiting."), answer("It ran."), answer("Yes."))
	b := &broker{t: t, asks: []string{"web"}, state: map[string]*ActionState{"web": status(ActionWaiting, "It waits for ada.")}}
	b.state["web"].Details = map[string]string{"id": "web"}
	h.svc.WithTools(b)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "scale web to 3", nil, e); err != nil {
		t.Fatal(err)
	}
	a := e.last("action").(*Action)
	if a.Status != ActionWaiting || !a.Stays || a.Details == nil {
		t.Errorf("action = %+v", a)
	}
	if got := e.last("done").(map[string]string)["status"]; got != "done" {
		t.Errorf("the turn ended %q", got)
	}
	if r := lastTurn(h).Results; len(r) != 1 || r[0].IsError || !strings.Contains(r[0].Content, "It waits for ada.") || !strings.Contains(r[0].Content, "<data-") {
		t.Errorf("results = %+v", r)
	}

	send := func(text string) string {
		t.Helper()
		if err := h.svc.Send(t.Context(), h.alice, a.ConversationID, text, nil, &events{}); err != nil {
			t.Fatal(err)
		}
		return lastTurn(h).Text
	}
	if got := send("thanks"); !strings.Contains(got, "still wait for approval") || !strings.Contains(got, "do not ask for them again") || !strings.Contains(got, "- Scale web") {
		t.Errorf("the model heard %q", got)
	}
	if len(b.decided) != 0 {
		t.Errorf("a new message decided it: %+v", b.decided)
	}
	// Someone else approves it on its own page
	b.state["web"] = &ActionState{Status: ActionDone, Result: "scaled to 3", CanUndo: true}
	d, err := h.svc.View(t.Context(), h.alice, a.ConversationID)
	if err != nil || d.Actions[0].Status != ActionDone || d.Actions[0].Undo == nil {
		t.Fatalf("seen as %+v, %v", d.Actions[0], err)
	}
	if got := send("ok"); !strings.Contains(got, "moved on") || !strings.Contains(got, "Scale web: scaled to 3") || strings.Contains(got, "still wait") {
		t.Errorf("the model heard %q", got)
	}
	if got := send("fine"); strings.Contains(got, "moved on") {
		t.Errorf("it was told twice: %q", got)
	}
}

func TestANewMessageLeavesAChangeThatStaysToBeDecidedLater(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", "scale", map[string]any{})), answer("OK."), answer("Good."))
	b := &broker{t: t, asks: []string{"web"}, state: map[string]*ActionState{"web": status(ActionPending, "")}, after: status(ActionDone, "scaled to 3")}
	h.svc.WithTools(b)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "scale web", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	if got := e.last("done").(map[string]string)["status"]; got != "waiting" {
		t.Errorf("the turn ended %q", got)
	}
	if err := h.svc.Send(t.Context(), h.alice, a.ConversationID, "never mind", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	turn := lastTurn(h)
	if len(turn.Results) != 1 || turn.Results[0].IsError || !strings.Contains(turn.Results[0].Content, "was not cancelled") || strings.Contains(turn.Text, "still wait") {
		t.Errorf("turn = %+v", turn)
	}
	if len(b.decided) != 0 {
		t.Fatalf("a new message decided it: %+v", b.decided)
	}
	// Past the time the conversation gives its own changes, since the service that keeps it says when it ends
	h.clock = h.clock.Add(2 * DefaultActionTTL)
	asked := len(h.model.Turns)
	e = &events{}
	if err := h.svc.DecideOn(t.Context(), h.alice, a.ID, Decision{Approve: true, Version: "v1", Typed: "web"}, e); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.decided, []Decision{{Approve: true, Version: "v1", Typed: "web"}}) {
		t.Errorf("decided = %+v", b.decided)
	}
	if got := e.last("action").(*Action); got.Status != ActionDone {
		t.Errorf("action = %+v", got)
	}
	if len(h.model.Turns) != asked {
		t.Error("the model was asked for a turn that waited for nothing")
	}
	if err := h.svc.Send(t.Context(), h.alice, a.ConversationID, "thanks", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if got := lastTurn(h).Text; !strings.Contains(got, "Scale web: scaled to 3") {
		t.Errorf("the model heard %q", got)
	}
}

func TestAnApprovalThatIsNotTheLastLetsTheTurnGoOn(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", "scale", map[string]any{})), answer("One more person has to approve it."))
	b := &broker{t: t, asks: []string{"web"}, state: map[string]*ActionState{"web": status(ActionPending, "")}, after: status(ActionWaiting, "1 of 2 approved")}
	h.svc.WithTools(b)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "scale web", nil, e); err != nil {
		t.Fatal(err)
	}
	id := pendingAction(t, e).ID
	// What the service refuses reaches the person as it said it, and the card stays open
	for given, want := range map[error]error{
		&Refusal{Status: 409, Code: "plan_changed", Message: "read it again"}: nil,
		errors.New("dial tcp 10.0.0.7"):                                       ErrUnavailable,
	} {
		b.err = given
		err := h.svc.Decide(t.Context(), h.alice, id, true, &events{})
		var r *Refusal
		if want == nil && (!errors.As(err, &r) || r.Code != "plan_changed") || want != nil && !errors.Is(err, want) {
			t.Errorf("%v answered %v", given, err)
		}
	}
	b.err = nil
	if err := h.svc.Decide(t.Context(), h.bob, id, true, &events{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob's approval = %v", err)
	}
	e = &events{}
	if err := h.svc.Decide(t.Context(), h.alice, id, true, e); err != nil {
		t.Fatal(err)
	}
	if got := e.last("action").(*Action); got.Status != ActionWaiting {
		t.Errorf("action = %+v", got)
	}
	if r := lastTurn(h).Results; len(r) != 1 || r[0].IsError || !strings.Contains(r[0].Content, "1 of 2 approved") {
		t.Errorf("results = %+v", r)
	}
}

func TestUndoingAChangeThatStaysIsAChangeOfItsOwn(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", "scale", map[string]any{})), answer("Done."))
	at := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	b := &broker{t: t, asks: []string{"web"}, state: map[string]*ActionState{
		"web":  status(ActionPending, ""),
		"back": status(ActionPending, ""),
	}, after: &ActionState{Status: ActionDone, Result: "scaled", CanUndo: true, DecidedAt: &at}}
	h.svc.WithTools(b)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "scale web", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
		t.Fatal(err)
	}
	b.undo = &Action{Ref: "back", Display: &Display{Title: "Scale web back"}}
	if _, err := h.svc.Undo(t.Context(), h.bob, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob's undo = %v", err)
	}
	got, err := h.svc.Undo(t.Context(), h.alice, a.ID)
	if err != nil || got.ID != a.ID || got.UndoneAt != nil {
		t.Fatalf("undo = %+v, %v", got, err)
	}
	d, err := h.svc.View(t.Context(), h.alice, a.ConversationID)
	if err != nil || len(d.Actions) != 2 {
		t.Fatalf("actions = %+v, %v", d, err)
	}
	card := d.Actions[slices.IndexFunc(d.Actions, func(x *Action) bool { return x.ID != a.ID })]
	if card.Ref != "back" || card.Status != ActionPending || !card.Stays || card.Display.Title != "Scale web back" {
		t.Errorf("card = %+v", card)
	}
	if err := h.svc.Decide(t.Context(), h.alice, card.ID, true, &events{}); err != nil {
		t.Errorf("approving the undo: %v", err)
	}
}

// A set's actions go back to that set however the sets are ordered, and no set hears of another's.
func TestJoinedToolsKeepToTheirOwn(t *testing.T) {
	drafts := &fakeTools{}
	b := &broker{t: t, asks: []string{"web"}, state: map[string]*ActionState{"web": status(ActionWaiting, "")}, after: status(ActionDone, "")}
	ctx := t.Context()
	j := JoinTools(ToolSet{"tools", b}, ToolSet{"drafts", drafts}, ToolSet{"again", &fakeTools{}})
	var names []string
	for _, d := range j.Defs(ctx, Caller{}) {
		names = append(names, d.Name)
	}
	if !slices.Equal(names, []string{"scale", "list_containers", "restart_container", toolCallAPI, "getUsersMe"}) {
		t.Errorf("offered %v", names)
	}
	_, a := j.Call(origin.WithAssistant(ctx), Caller{}, "t1", llm.ToolCall{Name: "scale"})
	_, r := j.Call(origin.WithAssistant(ctx), Caller{}, "t1", llm.ToolCall{Name: "restart_container"})
	if a.Ref != "tools:web" || r.Ref != "drafts:ref-1" {
		t.Fatalf("refs = %s, %s", a.Ref, r.Ref)
	}
	if res, none := j.Call(ctx, Caller{}, "t1", llm.ToolCall{ID: "x", Name: "nope"}); !res.IsError || none != nil || res.CallID != "x" {
		t.Errorf("a tool of no set = %+v", res)
	}
	if st := j.State(ctx, Caller{}, []string{"tools:web", "drafts:ref-1", "gone:1", "bare"}); len(st) != 1 || st["tools:web"] == nil {
		t.Errorf("state = %v", st)
	}
	if _, err := JoinTools(ToolSet{"drafts", drafts}, ToolSet{"tools", b}).Decide(ctx, Caller{}, r.Ref, Decision{Approve: true}); err != nil || !slices.Equal(drafts.decided, []string{"approved ref-1"}) || len(b.decided) != 0 {
		t.Errorf("decided = %v, %v, %v", drafts.decided, b.decided, err)
	}
	if _, err := j.Undo(ctx, Caller{}, r.Ref); err != nil || !slices.Equal(drafts.undone, []string{"ref-1"}) {
		t.Errorf("undone = %v, %v", drafts.undone, err)
	}
	if _, err := j.Decide(ctx, Caller{}, "gone:1", Decision{Approve: true}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("an action of a set that is gone = %v", err)
	}
	for _, bad := range [][]ToolSet{{{"", b}}, {{"a:b", b}}, {{"a", b}, {"a", b}}, {{"a", nil}}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%v was joined", bad)
				}
			}()
			JoinTools(bad...)
		}()
	}
}

// The model goes on past an open card. When another card holds it up afterwards, what became of the first is kept for it and told in words.
func TestAnOpenCardIsDecidedWhileAnotherHoldsTheModelUp(t *testing.T) {
	h := newHarness(t, PlanLimits{}, calls(call("c1", "scale", map[string]any{})), calls(call("c2", "scale", map[string]any{})), answer("Both done."))
	b := &broker{t: t, asks: []string{"web", "api"}, open: []string{"web"}, state: map[string]*ActionState{"api": status(ActionPending, "")}, after: status(ActionDone, "scaled")}
	h.svc.WithTools(b)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "scale both", nil, e); err != nil {
		t.Fatal(err)
	}
	if got := e.last("done").(map[string]string)["status"]; got != "waiting" {
		t.Fatalf("the turn ended %q", got)
	}
	if r := lastTurn(h).Results; len(r) != 1 || !strings.Contains(r[0].Content, "Which one?") {
		t.Errorf("it went on with %+v", r)
	}
	d, err := h.svc.View(t.Context(), h.alice, e.last("action").(*Action).ConversationID)
	if err != nil || len(d.Actions) != 2 {
		t.Fatalf("%v %+v", err, d)
	}
	turns := len(h.model.Turns)
	slices.SortFunc(d.Actions, func(a, b *Action) int { return strings.Compare(b.Ref, a.Ref) })
	for i, a := range d.Actions {
		if a.Status != ActionPending {
			t.Fatalf("%s is %s", a.Ref, a.Status)
		}
		if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, &events{}); err != nil {
			t.Fatal(err)
		}
		if got := len(h.model.Turns) - turns; got != i {
			t.Errorf("after %d decisions the model was asked %d times", i+1, got)
		}
	}
	got := lastTurn(h)
	if len(got.Results) != 1 || got.Results[0].CallID != "c2" || !strings.Contains(got.Text, "Scale web") || !strings.Contains(got.Text, "scaled") {
		t.Errorf("the model heard %+v", got)
	}
}
