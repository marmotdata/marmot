package tasks_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// sink keeps what the assistant streamed.
type sink struct {
	mu     sync.Mutex
	action *assistant.Action
	conv   string
	text   string
}

func (s *sink) Event(name string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch v := data.(type) {
	case *assistant.Action:
		s.action = v
	case *assistant.Conversation:
		s.conv = v.ID
	}
	if raw, err := json.Marshal(data); err == nil && name == "message" {
		s.text += string(raw)
	}
}

// chat is the assistant over the same services and routes, with this script as its model's side of the conversation. What it drafts comes from the rig's model.
func (r *rig) chat(replies ...any) *assistant.Service {
	r.model.Scripted.Replies, r.model.Turns = replies, nil
	s := assistant.New(r.db, r.model, assistant.Config{}).WithTools(assistant.JoinTools(assistant.ToolSet{Name: "agents", Tools: tasksAPI.NewHandler(r.agents, r.changes, r.present, r.users, r.auth, &config.Config{}).AssistantTools()}))
	s.SetAPI(r.mux)
	r.t.Cleanup(s.Stop)
	return s
}

func asCaller(u *user.User, token caller) assistant.Caller {
	return assistant.Caller{UserID: u.ID, Username: u.Username, Name: u.Name, Token: token.token, TimeZone: "Asia/Tokyo", Principal: auth.NewUserPrincipal(u)}
}

func asks(tool string, input any) *llm.Reply {
	return &llm.Reply{Calls: []llm.ToolCall{toolCall(tool, input)}, Stop: llm.StopToolUse}
}

func says(text string) *llm.Reply { return &llm.Reply{Text: text, Stop: llm.StopEnd} }

func ordersDraft(name string) llm.ToolCall {
	return toolCall("propose_task", map[string]any{
		"name": name, "summary": "Checks the shop every morning.", "instructions": "Say whether the shop is up, and ask for a replica when it is slow.",
		"when": map[string]any{"type": "schedule", "cron": "0 9 * * *"},
		"tools": []map[string]any{
			{"source": cluster, "action": "workload_status", "reason": "To see how the shop is doing"},
			{"source": cluster, "action": "scale", "reason": "To add a replica"},
		},
	})
}

// asking is a draft that leaves these for the person to answer.
func asking(draft llm.ToolCall, questions ...map[string]any) llm.ToolCall {
	var in map[string]any
	if err := json.Unmarshal(draft.Input, &in); err != nil {
		panic(err)
	}
	in["questions"] = questions
	return toolCall(draft.Name, in)
}

func (r *rig) count(table string) string {
	return r.id(`SELECT count(*)::text FROM ` + table)
}

func cardOf(t *testing.T, a *assistant.Action) *tasksAPI.AgentDraftCard {
	t.Helper()
	require.NotNil(t, a)
	card, ok := a.Details.(*tasksAPI.AgentDraftCard)
	require.True(t, ok, "%T", a.Details)
	return card
}

func refusedAs(t *testing.T, err error, status int, code string) {
	t.Helper()
	var out *assistant.Refusal
	require.ErrorAs(t, err, &out)
	assert.Equal(t, code, out.Code, out.Message)
	assert.Equal(t, status, out.Status)
	assert.NotEmpty(t, out.Message)
}

var wants = map[string]any{"description": "Every morning at nine, check the shop is up and ask me before adding a replica"}

func TestTheAssistantDraftsAnAgentAndItsPersonSavesIt(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	bob, bobs := r.person("bob", "user")
	me := asCaller(alice, token)
	r.model.set(nil, nil, ordersDraft("Shop check"))
	var told llm.Turn
	s := r.chat(asks("draft_agent", wants), func(turn llm.Turn) *llm.Reply { told = turn; return says("**Shop check** is saved.") })

	out := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it every morning", nil, out))
	a := out.action
	card := cardOf(t, a)
	assert.Equal(t, "draft_agent", a.Operation)
	assert.Equal(t, assistant.ActionPending, a.Status)
	assert.Equal(t, "agents:agent_draft:"+card.Draft.ID, a.Ref)
	assert.Equal(t, "/agents/new?draft="+card.Draft.ID, card.EditURL)
	assert.False(t, card.SavesPaused)
	assert.Equal(t, `Save the agent "Shop check"`, a.Display.Title)
	lines := map[string]string{}
	for _, c := range a.Display.Changes {
		lines[c.Field] = c.After
	}
	assert.Equal(t, map[string]string{
		"Runs":       "every day at 09:00 Tokyo time",
		"Reads with": "Workload status on prod", "May ask to": "Scale on prod (one person approves each)",
		"Reports to": "You", "Model": "Scripted",
	}, lines, "nine in the morning is read in the person's own time zone")
	assert.Equal(t, &core.DraftModel{ID: "m", Name: "Scripted", Default: true}, card.Draft.RunsOn)
	assert.Equal(t, "0", r.count("tasks"), "nothing is saved before the person says so")
	assert.Equal(t, "0", r.count("task_runs"))
	if raw, err := json.MarshalIndent(a, "", "  "); err == nil {
		t.Logf("card: %s", raw)
	}

	// Approving what was not shown saves nothing and leaves the card open
	refusedAs(t, s.DecideOn(r.ctx, me, a.ID, assistant.Decision{Approve: true}, &sink{}), http.StatusConflict, "draft_changed")
	require.ErrorIs(t, s.DecideOn(r.ctx, asCaller(bob, bobs), a.ID, assistant.Decision{Approve: true, Version: card.Version}, &sink{}), assistant.ErrNotFound)
	assert.Equal(t, "0", r.count("tasks"))

	done := &sink{}
	require.NoError(t, s.DecideOn(r.ctx, me, a.ID, assistant.Decision{Approve: true, Version: card.Version}, done))
	saved := cardOf(t, done.action).Agent
	require.NotNil(t, saved)
	assert.Equal(t, assistant.ActionDone, done.action.Status)
	assert.Nil(t, done.action.Undo)
	var it tasksAPI.TaskAnswer
	r.ok(token, http.StatusOK, "GET", "/api/v1/tasks/"+saved.ID, nil, &it)
	assert.Equal(t, card.Draft.Name, it.Name)
	assert.Equal(t, card.Draft.Prompt, it.Prompt)
	assert.Equal(t, card.Draft.Trigger.Cron, it.Trigger.Cron)
	assert.Equal(t, alice.ID, it.RunAs.ID)
	assert.Equal(t, []string{"scale", "workload_status"}, slices.Sorted(func(yield func(string) bool) {
		for _, b := range it.Actions {
			if !yield(b.Action) {
				return
			}
		}
	}))
	assert.True(t, it.Enabled)
	assert.Equal(t, "0", r.count("task_runs"), "saving it runs nothing")
	require.Len(t, told.Results, 1)
	assert.Contains(t, told.Results[0].Content, "/agents/"+saved.ID)

	// Read again later, the card has the agent it became
	view, err := s.View(r.ctx, me, a.ConversationID)
	require.NoError(t, err)
	assert.Equal(t, saved, cardOf(t, view.Actions[0]).Agent)
	assert.ErrorIs(t, s.DecideOn(r.ctx, me, a.ID, assistant.Decision{Approve: true, Version: card.Version}, &sink{}), assistant.ErrActionClosed)
	assert.Equal(t, "1", r.count("tasks"))
}

func TestTurningADraftedAgentDownLeavesNone(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	var heard []string
	hears := func(turn llm.Turn) *llm.Reply {
		for _, res := range turn.Results {
			heard = append(heard, res.Content)
			assert.True(t, res.IsError)
		}
		return says("OK, I left it.")
	}
	r.model.set(nil, nil, ordersDraft("Shop check"), ordersDraft("Shop check"))
	s := r.chat(asks("draft_agent", wants), hears, asks("draft_agent", wants), hears)

	out := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it", nil, out))
	first := out.action
	require.NoError(t, s.DecideOn(r.ctx, me, first.ID, assistant.Decision{}, &sink{}))
	require.NoError(t, s.Send(r.ctx, me, first.ConversationID, "Try once more", nil, out))
	second := out.action
	require.NotEqual(t, first.ID, second.ID)
	require.NoError(t, s.Send(r.ctx, me, first.ConversationID, "Never mind", nil, &sink{}))

	assert.Equal(t, "0", r.count("tasks"))
	require.Len(t, heard, 2)
	for _, text := range heard {
		assert.Contains(t, text, "not made")
	}
	for _, a := range []*assistant.Action{first, second} {
		assert.ErrorIs(t, s.DecideOn(r.ctx, me, a.ID, assistant.Decision{Approve: true, Version: cardOf(t, a).Version}, &sink{}), assistant.ErrActionClosed)
	}
	// The page opened to edit it still has it
	r.ok(token, http.StatusOK, "GET", "/api/v1/task-drafts/"+cardOf(t, first).Draft.ID, nil, nil)
}

// The agent may have been saved from the page that edits the draft while its card was still open in chat.
func TestLeavingADraftThatWasSavedOnItsPageSaysTheAgentIsThere(t *testing.T) {
	for name, decline := range map[string]bool{"declined": true, "moved on": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			alice, token := r.person("alice", "user")
			me := asCaller(alice, token)
			r.model.set(nil, nil, ordersDraft("Shop check"))
			s := r.chat(asks("draft_agent", wants), says("OK."))
			out := &sink{}
			require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it", nil, out))
			in := cardOf(t, out.action).Draft.Input()
			in.Name = "Shop, edited"
			var saved tasksAPI.TaskAnswer
			r.ok(token, http.StatusCreated, "POST", "/api/v1/tasks", in, &saved)
			before := r.id(`SELECT row_to_json(t)::text FROM tasks t`)

			if decline {
				require.NoError(t, s.DecideOn(r.ctx, me, out.action.ID, assistant.Decision{}, &sink{}))
			} else {
				require.NoError(t, s.Send(r.ctx, me, out.action.ConversationID, "What else?", nil, &sink{}))
			}
			heard := r.model.Turns[len(r.model.Turns)-1].Results[0]
			assert.False(t, heard.IsError)
			assert.Contains(t, heard.Content, "Shop, edited")
			assert.NotContains(t, heard.Content, "not made")
			assert.Equal(t, before, r.id(`SELECT row_to_json(t)::text FROM tasks t`), "the agent is left alone")
			view, err := s.View(r.ctx, me, out.action.ConversationID)
			require.NoError(t, err)
			assert.Equal(t, assistant.ActionDone, view.Actions[0].Status)
			assert.Equal(t, saved.ID, cardOf(t, view.Actions[0]).Agent.ID)
		})
	}
}

func TestLeavingADraftWhoseStateCannotBeReadIsAnError(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	r.model.set(nil, nil, ordersDraft("Shop check"))
	s := r.chat(asks("draft_agent", wants), says("OK."))
	out := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it", nil, out))
	r.exec(`ALTER TABLE tasks RENAME COLUMN draft_id TO draft_was`)
	require.ErrorIs(t, s.DecideOn(r.ctx, me, out.action.ID, assistant.Decision{}, &sink{}), assistant.ErrUnavailable)
	require.NoError(t, s.Send(r.ctx, me, out.action.ConversationID, "What else?", nil, &sink{}))
	heard := r.model.Turns[len(r.model.Turns)-1].Results[0]
	assert.True(t, heard.IsError)
	assert.Contains(t, heard.Content, "not known")
	assert.NotContains(t, heard.Content, "not made")
}

// A reply that says an agent was made when none was is taken back, once a draft was what the message asked for.
func TestAnAgentThatWasNotSavedIsNotSpokenOfAsMade(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	r.model.set(nil, nil, ordersDraft("Shop check"))
	s := r.chat(says("I've created an agent that checks the shop every morning."), asks("draft_agent", wants))
	out := &sink{}
	require.NoError(t, s.Send(r.ctx, asCaller(alice, token), "", "The shop needs an agent that checks it every morning", nil, out))
	assert.NotContains(t, out.text, "created an agent")
	assert.NotNil(t, cardOf(t, out.action).Draft)
}

func TestADraftedAgentThatNeedsSomethingSwitchedOnIsSavedPaused(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	r.exec(`UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL`)
	r.exec(`INSERT INTO pipeline_tools (schedule_id, tools, triggers) SELECT id, '{workload_status}', '{}' FROM ingestion_schedules`)
	r.model.set(nil, nil, ordersDraft("Shop check"))
	s := r.chat(asks("draft_agent", wants), says("Saved, paused."))
	out := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it", nil, out))
	card := cardOf(t, out.action)
	assert.True(t, card.SavesPaused)
	assert.Len(t, card.Draft.NeedsSwitchingOn, 1)
	assert.Equal(t, `Save the agent "Shop check", paused`, out.action.Display.Title)
	assert.Equal(t, "Save paused", out.action.Display.Verb)
	assert.Contains(t, out.action.Display.Changes[0].After, "Scale on prod")

	// Someone switches the other off while the card waits: what was shown is no longer what would be saved
	r.exec(`UPDATE pipeline_tools SET tools = '{}'`)
	refusedAs(t, s.DecideOn(r.ctx, me, out.action.ID, assistant.Decision{Approve: true, Version: card.Version}, &sink{}), http.StatusConflict, "draft_changed")
	view, err := s.View(r.ctx, me, out.action.ConversationID)
	require.NoError(t, err)
	now := cardOf(t, view.Actions[0])
	assert.Len(t, now.Draft.NeedsSwitchingOn, 2)

	done := &sink{}
	require.NoError(t, s.DecideOn(r.ctx, me, out.action.ID, assistant.Decision{Approve: true, Version: now.Version}, done))
	saved := cardOf(t, done.action).Agent
	assert.False(t, saved.Enabled)
	assert.Contains(t, r.model.Turns[len(r.model.Turns)-1].Results[0].Content, "It is paused")
	assert.Equal(t, "0", r.id(`SELECT cardinality(tools)::text FROM pipeline_tools`), "saving switched nothing on")
}

func TestADraftThatIsGoneOrNoLongerSavesIsRefused(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	tools := tasksAPI.NewHandler(r.agents, r.changes, r.present, r.users, r.auth, &config.Config{}).AssistantTools()
	draft := func(name string) (*assistant.Action, *tasksAPI.AgentDraftCard) {
		r.model.set(nil, nil, ordersDraft(name))
		res, a := tools.Call(origin.WithAssistant(r.ctx), me, "t", toolCall("draft_agent", wants))
		require.NotNil(t, a, res.Content)
		return a, tools.State(r.ctx, me, []string{a.Ref})[a.Ref].Details.(*tasksAPI.AgentDraftCard)
	}
	yes := func(card *tasksAPI.AgentDraftCard) assistant.Decision {
		return assistant.Decision{Approve: true, Version: card.Version}
	}

	// The model has no way to it, whatever it calls
	a, card := draft("Shop check")
	_, err := tools.Decide(origin.WithAssistant(r.ctx), me, a.Ref, yes(card))
	refusedAs(t, err, http.StatusForbidden, "assistant_not_allowed")
	res, none := tools.Call(origin.WithAssistant(r.ctx), me, "t", toolCall("create_agent", wants))
	assert.True(t, res.IsError)
	assert.Nil(t, none)

	// A name taken meanwhile: the draft stays for another try
	taken := r.agent(token, func(in *core.Input) { in.Name = "Shop check" })
	_, err = tools.Decide(r.ctx, me, a.Ref, yes(card))
	refusedAs(t, err, http.StatusConflict, "name_taken")
	r.ok(token, http.StatusNoContent, "DELETE", "/api/v1/tasks/"+taken.ID, nil, nil)

	// Someone else cannot save it, nor someone who may no longer make agents
	bob, bobs := r.person("bob", "user")
	_, err = tools.Decide(r.ctx, asCaller(bob, bobs), a.Ref, yes(card))
	refusedAs(t, err, http.StatusConflict, "draft_lapsed")
	vera, veras := r.person("vera", r.role("viewer", "tasks:view"))
	viewer := asCaller(vera, veras)
	assert.Empty(t, tools.Defs(r.ctx, viewer))
	_, err = tools.Decide(r.ctx, viewer, a.Ref, yes(card))
	refusedAs(t, err, http.StatusForbidden, "not_allowed")
	assert.Nil(t, tools.State(r.ctx, asCaller(bob, bobs), []string{a.Ref})[a.Ref])

	// Saved from its page, edited: the card has that agent and saves no second one
	in := card.Draft.Input()
	in.Name = "Shop, edited"
	var saved tasksAPI.TaskAnswer
	r.ok(token, http.StatusCreated, "POST", "/api/v1/tasks", in, &saved)
	_, err = tools.Decide(r.ctx, me, a.Ref, yes(card))
	refusedAs(t, err, http.StatusConflict, "draft_used")
	assert.Equal(t, saved.ID, tools.State(r.ctx, me, []string{a.Ref})[a.Ref].Details.(*tasksAPI.AgentDraftCard).Agent.ID)
	assert.Empty(t, tools.State(r.ctx, me, []string{a.Ref})[a.Ref].Details.(*tasksAPI.AgentDraftCard).Agent.RunID)
	run := r.waiting(saved.ID)
	r.exec(`UPDATE task_runs SET status = 'succeeded' WHERE id = $1`, run)
	r.waiting(saved.ID)
	assert.Equal(t, run, tools.State(r.ctx, me, []string{a.Ref})[a.Ref].Details.(*tasksAPI.AgentDraftCard).Agent.RunID, "the first one asked for, whenever the card is read")
	nobody, theirs := r.person("nobody", r.role("reads assets", "assets:view"))
	left, err := tools.Decide(r.ctx, asCaller(nobody, theirs), a.Ref, assistant.Decision{})
	require.NoError(t, err)
	assert.Equal(t, assistant.ActionState{Status: assistant.ActionDone, Result: "An agent was saved from this draft.", From: sensitivity.Origin{Kind: sensitivity.Marmot}}, *left, "whoever may not see agents is not told which")

	// Another person's agent that names this draft is not taken for it
	a, card = draft("Shop check")
	in = card.Draft.Input()
	in.Name = "Bob's own"
	r.ok(bobs, http.StatusCreated, "POST", "/api/v1/tasks", in, nil)
	r.exec(`UPDATE task_drafts SET expires_at = now() - interval '1 minute'`)
	_, err = tools.Decide(r.ctx, me, a.Ref, yes(card))
	refusedAs(t, err, http.StatusConflict, "draft_lapsed")
	assert.Empty(t, tools.State(r.ctx, me, []string{a.Ref, "agent_draft:x", "other:" + uuid.NewString()}))

	// A draft that could not be made says why, and nothing a provider said
	r.model.set(nil, errors.New("https://models.internal/v1 broke"))
	res, none = tools.Call(r.ctx, me, "t", toolCall("draft_agent", wants))
	assert.Nil(t, none)
	assert.True(t, res.IsError)
	assert.Contains(t, res.Content, "none was saved")
	assert.NotContains(t, res.Content, "models.internal")
	off := tasksAPI.NewHandler(nil, nil, nil, r.users, r.auth, &config.Config{}).AssistantTools()
	assert.Empty(t, off.Defs(r.ctx, me))
	_, err = off.Decide(r.ctx, me, a.Ref, yes(card))
	refusedAs(t, err, http.StatusNotImplemented, "disabled")
	_, err = off.Decide(r.ctx, me, a.Ref, assistant.Decision{})
	refusedAs(t, err, http.StatusNotImplemented, "disabled")
}

// The model asks what a draft leaves open while its card waits, and an answer in the chat makes a draft that replaces it.
func TestTheModelAsksWhatADraftLeavesOpen(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	r.model.set(nil, nil,
		asking(ordersDraft("Shop check"), map[string]any{"question": "Which shop?", "options": []string{"Paris", "Rome"}}, map[string]any{"question": "Who should hear of it?"}, map[string]any{"question": "In which language?"}),
		ordersDraft("Paris shop check"))
	answered := map[string]any{"description": wants["description"], "guidance": "Which shop? Paris"}
	s := r.chat(asks("draft_agent", wants), says("Which shop is it, Paris or Rome? Answer here, or save it as it is."), asks("draft_agent", answered), says("**Paris shop check** is saved."))
	turn := func(back int) llm.Turn { return r.model.Turns[len(r.model.Turns)-1-back] }

	first := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it", nil, first))
	assert.Equal(t, assistant.ActionPending, first.action.Status)
	assert.Equal(t, "Shop check", cardOf(t, first.action).Draft.Name)
	assert.Contains(t, first.text, "Which shop is it")
	require.Len(t, turn(0).Results, 1)
	heard := turn(0).Results[0]
	assert.False(t, heard.IsError)
	assert.Contains(t, heard.Content, "Which shop? Such as: Paris; Rome")
	assert.Contains(t, heard.Content, "Who should hear of it?")
	assert.NotContains(t, heard.Content, "language", "two at most")
	assert.Contains(t, heard.Content, "not saved")

	second := &sink{}
	require.NoError(t, s.Send(r.ctx, me, first.action.ConversationID, "Paris", nil, second))
	assert.Equal(t, "Paris shop check", cardOf(t, second.action).Draft.Name)
	assert.Empty(t, turn(0).Results, "it was owed nothing for the card it went on without")
	assert.Contains(t, turn(0).Text, "It was not made")
	assert.Contains(t, turn(0).Text, "Paris")
	view, err := s.View(r.ctx, me, first.action.ConversationID)
	require.NoError(t, err)
	require.Len(t, view.Actions, 2)
	assert.Equal(t, assistant.ActionDismissed, view.Actions[0].Status, "the first card is closed")
	assert.Equal(t, assistant.ActionPending, view.Actions[1].Status)
	assert.ErrorIs(t, s.DecideOn(r.ctx, me, first.action.ID, assistant.Decision{Approve: true, Version: cardOf(t, first.action).Version}, &sink{}), assistant.ErrActionClosed)

	// This draft leaves nothing open, so the model says nothing until its person decided
	assert.NotContains(t, second.text, `"role":"assistant"`)
	require.NoError(t, s.DecideOn(r.ctx, me, second.action.ID, assistant.Decision{Approve: true, Version: cardOf(t, second.action).Version}, &sink{}))
	assert.Equal(t, "Paris shop check", r.id(`SELECT name FROM tasks`))
	assert.Contains(t, turn(0).Results[0].Content, "saved the agent")
}

func TestADraftWithQuestionsIsDecidedAsItIs(t *testing.T) {
	for name, approve := range map[string]bool{"saved": true, "turned down": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			alice, token := r.person("alice", "user")
			me := asCaller(alice, token)
			r.model.set(nil, nil, asking(ordersDraft("Shop check"), map[string]any{"question": "Which shop?"}))
			s := r.chat(asks("draft_agent", wants), says("Which shop is it? Answer here, or save it as it is."), says("OK."), says("Fine."))
			out := &sink{}
			require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it", nil, out))
			done := &sink{}
			require.NoError(t, s.DecideOn(r.ctx, me, out.action.ID, assistant.Decision{Approve: approve, Version: cardOf(t, out.action).Version}, done))
			last := r.model.Turns[len(r.model.Turns)-1]
			assert.Empty(t, last.Results)
			assert.Contains(t, last.Text, `Save the agent "Shop check"`)
			assert.Contains(t, done.text, "OK.")
			if approve {
				assert.Contains(t, last.Text, "saved the agent")
				assert.Equal(t, "1", r.count("tasks"))
			} else {
				assert.Contains(t, last.Text, "declined")
				assert.Equal(t, "0", r.count("tasks"))
			}
			require.NoError(t, s.Send(r.ctx, me, out.action.ConversationID, "Thanks", nil, &sink{}))
			assert.NotContains(t, r.model.Turns[len(r.model.Turns)-1].Text, "Shop check", "it is told once")
		})
	}
}

// What a person wrote says it all, so the draft is made from their own words and the model is not asked.
func TestAStandingRequestIsDraftedFromThePersonsOwnWords(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	const wrote = "Every morning at nine, check the shop is up."
	r.model.set(nil, nil, asking(ordersDraft("Shop check"), map[string]any{"question": "Which shop is it?"}))
	var next llm.Turn
	s := r.chat(func(turn llm.Turn) *llm.Reply { next = turn; return says("The **orders** shop, then.") })

	out := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", wrote, nil, out))
	card := cardOf(t, out.action)
	assert.Equal(t, "Shop check", card.Draft.Name)
	assert.Empty(t, r.model.Turns, "the chat's model was asked nothing")
	// The words stay above the card once the agent is saved, so they have to be as true then
	assert.Contains(t, out.text, "An agent is saved only when you save it, and runs only after that.")
	assert.NotContains(t, out.text, "Nothing is saved")
	assert.NotContains(t, out.text, "first:")
	assert.Contains(t, out.text, "Which shop is it?")
	assert.Equal(t, "0", r.count("tasks"))

	require.NoError(t, s.Send(r.ctx, me, out.conv, "The orders one", nil, &sink{}))
	assert.Contains(t, next.Text, wrote, "the model has not heard it yet")
	assert.Contains(t, next.Text, "Which shop is it?")
	assert.Contains(t, next.Text, "The orders one")
}

// The card saves as one the model asked for does, and the model then hears all of it.
func TestAnAgentDraftedFromAStandingRequestIsSaved(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	r.model.set(nil, nil, ordersDraft("Shop check"))
	var told llm.Turn
	s := r.chat(func(turn llm.Turn) *llm.Reply { told = turn; return says("**Shop check** is saved.") })
	out := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", "Every morning at nine, check the shop is up.", nil, out))
	require.NoError(t, s.DecideOn(r.ctx, me, out.action.ID, assistant.Decision{Approve: true, Version: cardOf(t, out.action).Version}, out))
	assert.Equal(t, "1", r.count("tasks"))
	assert.Contains(t, told.Text, "check the shop is up")
	assert.Contains(t, told.Text, "/agents/"+cardOf(t, out.action).Agent.ID)
}

func TestAStandingRequestGoesToTheModelWhereNoAgentCanBeDrafted(t *testing.T) {
	const wrote = "Every morning at nine, check the shop is up."
	t.Run("someone who may not make agents", func(t *testing.T) {
		r := newRig(t)
		carol, token := r.person("carol", r.role("viewer", "tasks:view"))
		s := r.chat(says("You may not make agents."), says("You may not make agents."))
		out := &sink{}
		require.NoError(t, s.Send(r.ctx, asCaller(carol, token), "", wrote, nil, out))
		assert.Nil(t, out.action)
		assert.Contains(t, out.text, "You may not make agents.")
	})
	t.Run("a draft that fails", func(t *testing.T) {
		r := newRig(t)
		alice, token := r.person("alice", "user")
		r.model.set(nil, nil)
		s := r.chat(says("It could not be drafted."), says("It could not be drafted."))
		out := &sink{}
		require.NoError(t, s.Send(r.ctx, asCaller(alice, token), "", wrote, nil, out))
		assert.Nil(t, out.action)
		assert.Contains(t, out.text, "It could not be drafted.")
	})
}

// The card said both that the draft does not save and that it saves paused, and offered to save it.
func TestADraftThatWouldBeRefusedOffersNoSave(t *testing.T) {
	r := newRig(t)
	alice, token := r.person("alice", "user")
	me := asCaller(alice, token)
	r.exec(`UPDATE ingestion_schedules SET served_by_type = NULL, served_by_id = NULL`)
	r.exec(`INSERT INTO pipeline_tools (schedule_id, tools, triggers) SELECT id, '{workload_status}', '{}' FROM ingestion_schedules`)
	r.model.set(nil, nil, ordersDraft("Shop check"))
	s := r.chat(asks("draft_agent", wants))
	out := &sink{}
	require.NoError(t, s.Send(r.ctx, me, "", "The shop needs an agent that checks it", nil, out))
	require.Empty(t, cardOf(t, out.action).DoesNotSave)
	r.exec(`UPDATE task_drafts SET input = jsonb_set(input, '{writes,0,binding,approvals}', '99')`)

	view, err := s.View(r.ctx, me, out.action.ConversationID)
	require.NoError(t, err)
	card := cardOf(t, view.Actions[0])
	assert.Contains(t, card.DoesNotSave, "Approvals: must be at most ")
	assert.False(t, card.SavesPaused, "one that is refused is not saved paused either")
	assert.NotEmpty(t, card.EditURL)
	refusedAs(t, s.DecideOn(r.ctx, me, out.action.ID, assistant.Decision{Approve: true, Version: card.Version}, &sink{}), http.StatusBadRequest, "invalid")
}
