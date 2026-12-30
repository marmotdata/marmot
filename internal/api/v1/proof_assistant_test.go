package v1

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
)

func init() {
	for _, path := range []struct {
		name string
		run  func(*testing.T, *proof)
	}{
		{"what a tool returned", proveToolResult},
		{"what a tool returned can be allowed", proveToolAllowed},
		{"what a change came to", proveChangeOutcome},
		{"what two changes came to", proveTwoChanges},
		{"a conversation from before", proveOldConversation},
		{"a way on after a refusal", proveWayOn},
		{"what was left out is not saved over", proveLeftOutKept},
		{"a conversation that moved on", proveDataTag},
		{"a knowledge entry it read", proveKnowledgeRead},
		{"an agent's result it read", proveAgentRead},
		{"a page of Marmot", provePage},
		{"the query editor", proveEditor},
		{"ordinary questions", proveOrdinary},
	} {
		proofPaths = append(proofPaths, proofPath{name: "assistant: " + path.name, use: modelconn.UseChat, run: path.run})
	}
}

// chatProof is the server's own assistant with the external model chosen for chat.
type chatProof struct {
	*proof
	t       *testing.T
	service *assistant.Service
	token   string
	tools   *probeTools
}

// probeTools stands for a tool whose answer has the canary in it.
type probeTools struct {
	canary string
	from   sensitivity.Origin
}

func (p *probeTools) Defs(context.Context, assistant.Caller) []llm.ToolDef {
	return []llm.ToolDef{{Name: "get_probe", Description: "Read it."}, {Name: "change_probe", Description: "Change it."}}
}

func (p *probeTools) Call(_ context.Context, _ assistant.Caller, _ string, call llm.ToolCall) (modelconn.Result, *assistant.Action) {
	if call.Name == "change_probe" {
		return modelconn.Result{}, &assistant.Action{Ref: "probe", Summary: "Change it"}
	}
	return modelconn.Result{ToolResult: llm.ToolResult{Content: p.canary}, From: p.from}, nil
}

func (p *probeTools) Decide(context.Context, assistant.Caller, string, assistant.Decision) (*assistant.ActionState, error) {
	return &assistant.ActionState{Status: assistant.ActionDone, Result: p.canary, From: p.from}, nil
}

func (p *probeTools) Undo(context.Context, assistant.Caller, string) (*assistant.Action, error) {
	return nil, assistant.ErrUndoClosed
}

func (p *probeTools) State(context.Context, assistant.Caller, []string) map[string]*assistant.ActionState {
	return nil
}

// chatting puts the external model behind chat, and probeTools beside the assistant's own tools, for one path.
func (p *proof) chatting(t *testing.T) *chatProof {
	t.Helper()
	before, err := p.server.ModelConnections().Defaults(t.Context())
	require.NoError(t, err)
	_, err = p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: externalModel}, "")
	require.NoError(t, err)
	c := &chatProof{proof: p, t: t, service: p.server.assistant, tools: &probeTools{}}
	c.service.WithTools(c.tools)
	t.Cleanup(func() {
		p.external.Answer, p.local.Answer = nil, nil
		_, err := p.server.ModelConnections().SetDefaults(context.WithoutCancel(t.Context()), before, "")
		require.NoError(t, err)
	})
	users := user.NewService(user.NewPostgresRepository(p.db))
	admin, err := users.GetUserByUsername(t.Context(), "proof-admin")
	require.NoError(t, err)
	c.token, err = auth.NewService(auth.NewPostgresRepository(p.db), users).GenerateToken(t.Context(), admin, nil)
	require.NoError(t, err)
	return c
}

// asker is someone new each time, so no path meets the limit on how often one person may ask. What they may read is the admin's.
func (c *chatProof) asker(t *testing.T) assistant.Caller {
	t.Helper()
	who := assistant.Caller{Username: uuid.NewString(), Name: "Asker", Token: c.token}
	require.NoError(t, c.db.QueryRow(t.Context(), `INSERT INTO users (username, name) VALUES ($1, 'Asker') RETURNING id::text`, who.Username).Scan(&who.UserID))
	return who
}

// calling makes both models call a tool once for every message that asks them to look it up, and otherwise answer. A turn that says what came of a change asks for nothing.
func (c *chatProof) calling(name string, input any) {
	raw, err := json.Marshal(input)
	require.NoError(c.t, err)
	answer := func(req llmtest.Request) (*llm.Reply, error) {
		over := strings.Contains(req.Turn.Text, "never mind") || strings.Contains(req.Turn.Text, "has just decided on the changes")
		if len(req.Turn.Results) == 0 && strings.Contains(req.Turn.Text, "look it up") && !over {
			return &llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "call-" + uuid.NewString(), Name: name, Input: raw}}}, nil
		}
		return &llm.Reply{Text: "Done.", Stop: llm.StopEnd}, nil
	}
	c.external.Answer, c.local.Answer = answer, answer
}

// heard is what the person was streamed.
type heard struct {
	conversation, action, status string
	// actions are the changes that were asked for, in turn.
	actions         []string
	notices, errors []string
	turns           []string
}

func (h *heard) Event(name string, data any) {
	switch v := data.(type) {
	case *assistant.Conversation:
		h.conversation = v.ID
	case *assistant.Action:
		h.action = v.ID
		if !slices.Contains(h.actions, v.ID) {
			h.actions = append(h.actions, v.ID)
		}
	case *assistant.Message:
		var body struct{ Code, Text string }
		if json.Unmarshal(v.Body, &body) != nil {
			return
		}
		switch v.Role {
		case "notice":
			h.notices = append(h.notices, body.Text)
		case "error":
			h.errors = append(h.errors, body.Code+": "+body.Text)
		}
	case map[string]string:
		switch name {
		case "turn":
			h.turns = append(h.turns, v["connection"]+" "+v["location"])
		case "done":
			h.status = v["status"]
		}
	}
}

func person(text string) []modelconn.Piece {
	return []modelconn.Piece{{Text: text, From: sensitivity.Origin{Kind: sensitivity.Person}}}
}

func (c *chatProof) say(t *testing.T, who assistant.Caller, id string, said []modelconn.Piece, page *assistant.PageContext) *heard {
	t.Helper()
	h := &heard{conversation: id}
	require.NoError(t, c.service.SendPieces(t.Context(), who, id, said, page, h))
	return h
}

// kept is everything the conversation stores for its model, and what it is stored to hold.
func (c *chatProof) kept(t *testing.T, id string) (stored, class string) {
	t.Helper()
	require.NoError(t, c.db.QueryRow(t.Context(), `SELECT history::text || held::text || held_why, held_class FROM assistant_conversations WHERE id = $1`, id).Scan(&stored, &class))
	return stored, class
}

func (c *chatProof) events(t *testing.T, id string) []string {
	t.Helper()
	rows, err := c.db.Query(t.Context(), `SELECT kind || ' ' || detail::text FROM assistant_events WHERE conversation_id = $1 ORDER BY id`, id)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		out = append(out, line)
	}
	require.NoError(t, rows.Err())
	return out
}

// settled asserts what the person was told and what the conversation keeps once the canary was looked for, and that the next message goes where it should with nothing left over.
func (c *chatProof) settled(t *testing.T, way proofWay, who assistant.Caller, h *heard, canary string) {
	t.Helper()
	c.check(t, way.want, canary)
	stored, class := c.kept(t, h.conversation)
	audited := strings.Join(c.events(t, h.conversation), "\n")
	assert.NotContains(t, audited, canary)
	switch way.want {
	case stops:
		assert.Equal(t, "failed", h.status)
		require.Len(t, h.errors, 1)
		assert.Contains(t, h.errors[0], "sensitive_data: ")
		where := "runs outside your network"
		if way.private == modelconn.PrivateDataWithheld {
			where = "is set not to be sent private data"
		}
		assert.Contains(t, h.errors[0], "did not send this to "+externalModel+", which "+where)
		assert.Contains(t, h.errors[0], "n administrator of Marmot")
		assert.NotContains(t, h.errors[0], canary)
		assert.Equal(t, string(sensitivity.Clean), class, "nothing went in, so it is as clean as it was")
		assert.NotContains(t, stored, canary)
		assert.Contains(t, audited, "sensitive_refused")
	case goesOn:
		assert.Equal(t, "done", h.status)
		assert.Empty(t, h.errors)
		require.Len(t, h.notices, 1)
		assert.Contains(t, h.notices[0], "continues on "+localModel)
		assert.NotContains(t, h.notices[0], canary)
		assert.NotEqual(t, string(sensitivity.Clean), class)
		assert.Contains(t, audited, "model_switched")
		assert.Equal(t, localModel+" local", h.turns[len(h.turns)-1])
	case goesThrough:
		assert.Equal(t, "done", h.status)
		assert.NotEqual(t, string(sensitivity.Clean), class, "what it holds is kept whatever the rule, for a stricter one later")
		assert.Contains(t, audited, "sensitive_allowed")
	}

	external, local := len(c.external.Requests()), len(c.local.Requests())
	next := c.say(t, who, h.conversation, person("never mind"), nil)
	assert.Equal(t, "done", next.status, "%v", next.errors)
	assert.Empty(t, next.notices, "the person is told of a move once")
	external, local = len(c.external.Requests())-external, len(c.local.Requests())-local
	if way.want == goesOn {
		assert.Equal(t, []int{0, 1}, []int{external, local}, "it stays on the model that may have it")
	} else {
		assert.Equal(t, []int{1, 0}, []int{external, local})
	}
	c.check(t, way.want, canary)
}

func proveToolResult(t *testing.T, p *proof) {
	c := p.chatting(t)
	c.calling("get_probe", map[string]any{})
	p.eachWay(t, func(t *testing.T, way proofWay, source proofSource, canary string) {
		c.tools.canary, c.tools.from = canary, source.from
		who := c.asker(t)
		h := c.say(t, who, "", person("look it up"), nil)
		c.settled(t, way, who, h, canary)
	})
}

// The panel offers to allow what tools return only when that is what was held back and allowing it would help. Once it is allowed the answer gets it.
func proveToolAllowed(t *testing.T, p *proof) {
	c := p.chatting(t)
	c.calling("get_probe", map[string]any{})
	ask := func(from sensitivity.Origin) (h *heard, offered bool, canary string) {
		canary = newCanary()
		c.tools.canary, c.tools.from = canary, from
		h = c.say(t, c.asker(t), "", person("look it up"), nil)
		require.NoError(t, p.db.QueryRow(t.Context(), `SELECT count(*) > 0 FROM assistant_messages WHERE conversation_id = $1 AND role = 'error' AND body->>'tool_result' = 'true'`, h.conversation).Scan(&offered))
		return h, offered, canary
	}
	held := func(r modelconn.SensitiveData) bool {
		p.setRule(t, r)
		st, err := c.service.Status(t.Context())
		require.NoError(t, err)
		return st.ToolResultsHeld
	}
	assert.False(t, held(modelconn.SensitiveData{Allowed: modelconn.AllowedAny}))
	assert.False(t, held(modelconn.SensitiveData{ContinueOn: localModel}), "another model takes over")
	assert.False(t, held(modelconn.SensitiveData{Untraced: modelconn.UntracedAllowed}))
	_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: externalModel, TasksModelID: externalModel}, "")
	require.NoError(t, err)
	assert.True(t, held(modelconn.SensitiveData{}))
	st, err := c.service.Status(t.Context())
	require.NoError(t, err)
	assert.Len(t, st.ToolResultsHeldFrom, 1, "only the model outside")
	require.NotNil(t, st.AgentsHeld, "agents run on it too")
	assert.Equal(t, assistant.HeldModel{Name: externalModel, Location: modelconn.LocationExternal}, *st.AgentsHeld)
	assert.False(t, st.ToolResultsFixed)

	// Allowing it for every model would not help one it was kept from, so nothing is offered
	p.setPrivate(t, modelconn.PrivateDataWithheld)
	st, err = c.service.Status(t.Context())
	require.NoError(t, err)
	assert.True(t, st.Withheld)
	assert.True(t, st.AgentsHeld.Withheld)
	kept, offers, secret := ask(assistant.FromTool)
	assert.False(t, offers)
	assert.Contains(t, kept.errors[0], "is set not to be sent private data")
	p.check(t, stops, secret)
	p.setPrivate(t, modelconn.PrivateDataAllowed)
	st, err = c.service.Status(t.Context())
	require.NoError(t, err)
	assert.True(t, st.ToolResultsHeld, "the rule chosen for every model is stricter")
	p.setRule(t, modelconn.SensitiveData{Allowed: modelconn.AllowedPerModel})
	p.setPrivate(t, modelconn.PrivateDataAllowed)
	st, err = c.service.Status(t.Context())
	require.NoError(t, err)
	assert.False(t, st.ToolResultsHeld)
	p.setRule(t, modelconn.SensitiveData{})

	h, offered, canary := ask(assistant.FromTool)
	assert.Equal(t, "failed", h.status)
	assert.True(t, offered)
	assert.Equal(t, []string{"sensitive_data: " + externalModel + " runs outside your network, so Marmot won't give it live data. An administrator can allow this."}, h.errors)
	p.check(t, stops, canary)
	for name, from := range map[string]sensitivity.Origin{
		"text of another origin": {},
		"data that is marked":    {Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}},
	} {
		h, offered, _ = ask(from)
		assert.Equal(t, "failed", h.status, name)
		assert.False(t, offered, name)
	}

	require.False(t, held(modelconn.SensitiveData{Allowed: modelconn.AllowedLocal, Untraced: modelconn.UntracedAllowed}), "whatever sensitive data may do")
	h, offered, canary = ask(assistant.FromTool)
	assert.Equal(t, "done", h.status)
	assert.False(t, offered)
	p.check(t, goesThrough, canary)

	defaults, err := p.server.ModelConnections().Defaults(t.Context())
	require.NoError(t, err)
	_, err = p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: localModel}, "")
	require.NoError(t, err)
	assert.False(t, held(modelconn.SensitiveData{}), "a local model may have it")
	_, err = p.server.ModelConnections().SetDefaults(t.Context(), defaults, "")
	require.NoError(t, err)
}

// What a change returned after someone approved it, which is owed to a model that waits for it.
func proveChangeOutcome(t *testing.T, p *proof) {
	c := p.chatting(t)
	c.calling("change_probe", map[string]any{})
	p.eachWay(t, func(t *testing.T, way proofWay, source proofSource, canary string) {
		c.tools.canary, c.tools.from = canary, source.from
		who := c.asker(t)
		h := c.say(t, who, "", person("look it up"), nil)
		require.NotEmpty(t, h.action, "%+v", h)
		decided := &heard{conversation: h.conversation}
		require.NoError(t, c.service.Decide(t.Context(), who, h.action, true, decided))
		c.settled(t, way, who, decided, canary)
	})
}

// Of two changes in one reply the person is told of the one that is refused, whichever was decided first, and what came of the other still reaches the model.
func proveTwoChanges(t *testing.T, p *proof) {
	c := p.chatting(t)
	harmless := sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{p.catalogued(t, "harmless "+uuid.NewString())}}
	way := proofWays[slices.IndexFunc(proofWays, func(w proofWay) bool { return w.want == stops })]
	way.set(t, p)
	for _, sensitiveFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("the sensitive one first %v", sensitiveFirst), func(t *testing.T) {
			c.external.Answer = func(req llmtest.Request) (*llm.Reply, error) {
				if len(req.Turn.Results) == 0 && strings.Contains(req.Turn.Text, "change both") && !strings.Contains(req.Turn.Text, "never mind") {
					return &llm.Reply{Stop: llm.StopToolUse, Calls: []llm.ToolCall{{ID: "one-" + uuid.NewString(), Name: "change_probe", Input: []byte("{}")}, {ID: "two-" + uuid.NewString(), Name: "change_probe", Input: []byte("{}")}}}, nil
				}
				return &llm.Reply{Text: "Done.", Stop: llm.StopEnd}, nil
			}
			canary, plain := newCanary(), "plain-"+uuid.NewString()
			who := c.asker(t)
			h := c.say(t, who, "", person("change both"), nil)
			require.Len(t, h.actions, 2)
			decided := &heard{conversation: h.conversation}
			for i, action := range h.actions {
				c.tools.canary, c.tools.from = plain, harmless
				if (i == 0) == sensitiveFirst {
					c.tools.canary, c.tools.from = canary, p.sources[0].from
				}
				require.NoError(t, c.service.Decide(t.Context(), who, action, true, decided))
			}
			assert.Equal(t, "failed", decided.status)
			require.Len(t, decided.errors, 1)
			assert.Contains(t, decided.errors[0], "sensitive_data: ")
			next := c.say(t, who, h.conversation, person("never mind"), nil)
			assert.Equal(t, "done", next.status, "%v", next.errors)
			assert.Empty(t, c.external.Find(canary))
			assert.NotEmpty(t, c.external.Find(plain), "the other result is still owed")
		})
	}
}

// A conversation from before Marmot kept what one holds may hold anything, whatever is said of untraced text.
func proveOldConversation(t *testing.T, p *proof) {
	c := p.chatting(t)
	for _, way := range append(tracedWays(), proofWay{name: "what cannot be traced is allowed", rule: proofWays[3].rule, want: stops}) {
		t.Run(way.name, func(t *testing.T) {
			way.set(t, p)
			canary, who := newCanary(), c.asker(t)
			var id string
			require.NoError(t, p.db.QueryRow(t.Context(), `
				INSERT INTO assistant_conversations (user_id, title, nonce, history, held_class) VALUES ($1, 'Before', $2, to_jsonb($3::text), 'unknown') RETURNING id::text`,
				who.UserID, uuid.NewString(), canary).Scan(&id))
			h := c.say(t, who, id, person("and now?"), nil)
			p.check(t, way.want, canary)
			if way.want == stops {
				require.Len(t, h.errors, 1)
				assert.Contains(t, h.errors[0], "start a new conversation")
				stored, class := c.kept(t, id)
				assert.Contains(t, stored, canary, "what it held is still there for a model that may have it")
				assert.Equal(t, "unknown", class)
			}
		})
	}
}

// A new conversation helps when what this one read before is the reason, and not when the question itself is.
func proveWayOn(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{})
	const wayOn = "A new conversation can go on"
	canary, who := newCanary(), c.asker(t)
	var id string
	require.NoError(t, p.db.QueryRow(t.Context(), `
		INSERT INTO assistant_conversations (user_id, title, nonce, history, held_class, held_why) VALUES ($1, 'Before', $2, to_jsonb($3::text), 'sensitive', 'Read people, tagged PII') RETURNING id::text`,
		who.UserID, uuid.NewString(), canary).Scan(&id))
	h := c.say(t, who, id, person("and now?"), nil)
	p.check(t, stops, canary)
	require.Len(t, h.errors, 1)
	assert.Contains(t, h.errors[0], wayOn)

	c.calling("get_probe", map[string]any{})
	c.tools.canary, c.tools.from = canary, sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}
	h = c.say(t, who, "", person("look it up"), nil)
	p.check(t, stops, canary)
	require.Len(t, h.errors, 1)
	assert.NotContains(t, h.errors[0], wayOn)
}

// The external model reads a description without the address in it. Giving that text back as the new description must not reach a card, whose approval would delete the address, and a change with nothing left out still does.
func proveLeftOutKept(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{})
	who := c.asker(t)
	name := "orders-" + uuid.NewString()[:8]
	body, err := json.Marshal(map[string]any{"name": name, "mrn": "mrn://table/postgresql/" + name, "type": "Table", "providers": []string{"PostgreSQL"}, "description": "Questions to nora@example.com"})
	require.NoError(t, err)
	w := p.admin(http.MethodPost, "/api/v1/assets", string(body))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var a struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))

	c.calling("fetch", map[string]any{"ids": []string{a.ID}})
	h := c.say(t, who, "", person("look it up"), nil)
	require.Equal(t, "done", h.status, "%v", h.errors)
	assert.Empty(t, p.external.Find("nora@example.com"))
	require.NotEmpty(t, p.external.Find("(email address left out)"), "the model has the note to give back")

	change := func(description string) *heard {
		c.calling("call_api", map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": a.ID}, "body": map[string]any{"description": description}})
		return c.say(t, who, h.conversation, person("look it up"), nil)
	}
	kept := change("Every order. Questions to (email address left out)")
	assert.Empty(t, kept.action, "no card")
	assert.Equal(t, "done", kept.status, "%v", kept.errors)
	assert.Contains(t, p.admin(http.MethodGet, "/api/v1/assets/"+a.ID, "").Body.String(), "nora@example.com")
	assert.NotEmpty(t, change("Every order.").action, "a card")
}

// tagged finds the data tags in what a model was sent.
var tagged = regexp.MustCompile(`data-[0-9a-f]{32}`)

func tagsBeside(r *llmtest.Recorder, marker string) []string {
	var out []string
	for _, req := range r.Requests() {
		if raw := fmt.Sprintf("%+v", req); strings.Contains(raw, marker) {
			out = append(out, tagged.FindAllString(raw, -1)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (c *chatProof) nonce(t *testing.T, id string) string {
	t.Helper()
	var out string
	require.NoError(t, c.db.QueryRow(t.Context(), `SELECT nonce FROM assistant_conversations WHERE id = $1`, id).Scan(&out))
	return out
}

// The model a conversation moves to reads what is carried over under a data tag of its own, so what the last one was told of its tag is worth nothing there.
func proveDataTag(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{ContinueOn: localModel})
	page := &assistant.PageContext{Path: "/assets/1", Kind: "asset"}
	for name, tool := range map[string]string{"what a tool returned": "get_probe", "what a change came to": "change_probe"} {
		t.Run(name, func(t *testing.T) {
			c.calling("search", map[string]any{"query": "people"})
			said, canary, who := newCanary(), newCanary(), c.asker(t)
			first := c.say(t, who, "", person("look it up "+said), page)
			require.Equal(t, "done", first.status, "%v", first.errors)
			old := c.nonce(t, first.conversation)
			require.Equal(t, []string{"data-" + old}, tagsBeside(p.external, said), "the first model knew the tag")

			c.calling(tool, map[string]any{})
			c.tools.canary, c.tools.from = canary, sensitivity.Origin{}
			h := c.say(t, who, first.conversation, person("look it up"), nil)
			if tool == "change_probe" {
				require.NotEmpty(t, h.action)
				action := h.action
				h = &heard{conversation: first.conversation}
				require.NoError(t, c.service.Decide(t.Context(), who, action, true, h))
			}
			require.Equal(t, "done", h.status, "%v", h.errors)
			p.check(t, goesOn, canary)
			now := c.nonce(t, first.conversation)
			assert.NotEqual(t, old, now)
			assert.Equal(t, []string{"data-" + now}, tagsBeside(p.local, canary))
			assert.Empty(t, p.local.Find(old), "the last model's tag never reaches the next")
			assert.Empty(t, p.external.Find(now))
			assert.NotEmpty(t, p.local.Find(said), "what was said is carried over")
		})
	}
}

// entry is a new decision that decider made.
func (p *proof) entry(t *testing.T, decider string, tags ...string) string {
	t.Helper()
	name := "decision-" + uuid.NewString()[:8]
	send := func(method, path string, body map[string]any, want int) string {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		w := p.admin(method, path, string(raw))
		require.Equal(t, want, w.Code, w.Body.String())
		var a struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
		return a.ID
	}
	id := send(http.MethodPost, "/api/v1/assets", map[string]any{"name": name, "mrn": "mrn://decision/marmot/" + name, "type": "Decision", "providers": []string{"Marmot"}, "tags": tags}, http.StatusCreated)
	send(http.MethodPut, "/api/v1/knowledge/entries/"+id, map[string]any{"status": "accepted", "fields": map[string]any{"decided_at": "2026-12-01", "deciders": []string{decider}}}, http.StatusOK)
	return id
}

// The three ways the assistant reads a knowledge entry, on the real tools and routes.
func proveKnowledgeRead(t *testing.T, p *proof) {
	c := p.chatting(t)
	reads := map[string]func(id string) any{
		"read_knowledge": func(id string) any { return map[string]any{"id": id} },
		"fetch":          func(id string) any { return map[string]any{"ids": []string{id}} },
		"call_api": func(id string) any {
			return map[string]any{"operation": "getKnowledgeEntry", "path_params": map[string]string{"asset_id": id}}
		},
	}
	for _, way := range tracedWays() {
		for tool, input := range reads {
			t.Run(way.name+"/"+tool, func(t *testing.T) {
				way.set(t, p)
				canary, who := newCanary(), c.asker(t)
				c.calling(tool, input(p.entry(t, canary, "confidential")))
				h := c.say(t, who, "", person("look it up"), nil)
				c.settled(t, way, who, h, canary)
			})
		}
	}
	for tool, input := range reads {
		t.Run("one with nothing marked/"+tool, func(t *testing.T) {
			p.setRule(t, modelconn.SensitiveData{})
			canary := newCanary()
			c.calling(tool, input(p.entry(t, canary)))
			h := c.say(t, c.asker(t), "", person("look it up"), nil)
			assert.Equal(t, "done", h.status, "%v", h.errors)
			p.check(t, goesThrough, canary)
		})
	}
}

// ran is a finished run of an agent of its own, with canary in what it found.
func (p *proof) ran(t *testing.T, canary, class string) (agent, run string) {
	t.Helper()
	require.NoError(t, p.db.QueryRow(t.Context(), `
		INSERT INTO tasks (name, prompt, trigger_type, run_as_type, run_as_id, owner_user_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, created_by, updated_by)
		SELECT $1, 'Look', 'manual', 'user', id::text, id, 5, 5, 5, 1000, 60, 'user:proof-admin', 'user:proof-admin' FROM users WHERE username = 'proof-admin' RETURNING id::text`, "agent-"+uuid.NewString()).Scan(&agent))
	result, err := json.Marshal(map[string]string{"outcome": "completed", "summary": canary, "template": canary})
	require.NoError(t, err)
	require.NoError(t, p.db.QueryRow(t.Context(), `
		INSERT INTO task_runs (task_id, status, triggered_by, outcome, result, held_class, started_at, finished_at) VALUES ($1, 'succeeded', 'manual', 'completed', $2, $3, NOW(), NOW()) RETURNING id::text`,
		agent, result, class).Scan(&run))
	return agent, run
}

func proveAgentRead(t *testing.T, p *proof) {
	c := p.chatting(t)
	reads := map[string]func(agent, run string) any{
		"fetch": func(agent, _ string) any { return map[string]any{"ids": []string{agent}} },
		"call_api": func(_, run string) any {
			return map[string]any{"operation": "getTaskRun", "path_params": map[string]string{"id": run}}
		},
	}
	for _, class := range []string{"sensitive", "untraced", ""} {
		for _, way := range tracedWays() {
			for tool, input := range reads {
				t.Run(fmt.Sprintf("held %q/%s/%s", class, way.name, tool), func(t *testing.T) {
					way.set(t, p)
					canary, who := newCanary(), c.asker(t)
					c.calling(tool, input(p.ran(t, canary, class)))
					h := c.say(t, who, "", person("look it up"), nil)
					c.settled(t, way, who, h, canary)
				})
			}
		}
	}
	for tool, input := range reads {
		t.Run("a run that read nothing sensitive/"+tool, func(t *testing.T) {
			p.setRule(t, modelconn.SensitiveData{})
			canary := newCanary()
			c.calling(tool, input(p.ran(t, canary, "clean")))
			h := c.say(t, c.asker(t), "", person("look it up"), nil)
			assert.Equal(t, "done", h.status, "%v", h.errors)
			p.check(t, goesThrough, canary)
		})
	}
}

// What a page shows that is not the catalogue's cannot be traced.
func provePage(t *testing.T, p *proof) {
	c := p.chatting(t)
	for _, way := range proofWays {
		t.Run(way.name, func(t *testing.T) {
			way.set(t, p)
			canary, who := newCanary(), c.asker(t)
			h := c.say(t, who, "", person("is this right?"), &assistant.PageContext{Path: "/query", Kind: "query editor", Detail: canary})
			c.settled(t, way, who, h, canary)
		})
	}
}

// What the person has in the query editor is theirs as a message is. What someone else named the page is not, and what the page says in any other form cannot be traced (provePage).
func proveEditor(t *testing.T, p *proof) {
	c := p.chatting(t)
	c.external.Answer = nil
	page := func(source, sql, title string) *assistant.PageContext {
		return &assistant.PageContext{Path: "/query", Kind: "query editor", Title: title, Detail: "Source: " + source + "\nSQL in the editor:\n" + sql}
	}
	for _, way := range proofWays {
		t.Run(way.name, func(t *testing.T) {
			way.set(t, p)
			canary := newCanary()
			h := c.say(t, c.asker(t), "", person("is this right?"), page("none chosen", "SELECT 1\nWHERE note = '"+canary+"@example.com'", "Query"))
			assert.Equal(t, "done", h.status, "%v", h.errors)
			assert.Empty(t, h.notices)
			assert.NotEmpty(t, p.external.Find(canary+"@example.com"))
			_, class := c.kept(t, h.conversation)
			assert.Equal(t, string(sensitivity.Clean), class)
		})
	}
	t.Run("an address in the title", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary, sql := newCanary(), newCanary()
		h := c.say(t, c.asker(t), "", person("is this right?"), page("warehouse", "SELECT '"+sql+"'", canary+"@example.com"))
		assert.Equal(t, "done", h.status, "%v", h.errors)
		assert.Empty(t, p.external.Find(canary))
		assert.NotEmpty(t, p.external.Find(sql))
	})
}

// With nothing sensitive read the rule changes nothing: no other model, no note and no call more than the question takes.
func proveOrdinary(t *testing.T, p *proof) {
	c := p.chatting(t)
	c.calling("search", map[string]any{"query": "people"})
	for _, way := range proofWays {
		t.Run(way.name, func(t *testing.T) {
			way.set(t, p)
			external, local := len(p.external.Requests()), len(p.local.Requests())
			h := c.say(t, c.asker(t), "", person("look it up"), &assistant.PageContext{Path: "/assets/1", Kind: "asset", Title: "people"})
			assert.Equal(t, "done", h.status, "%v", h.errors)
			assert.Empty(t, h.notices)
			assert.Equal(t, []int{2, 0}, []int{len(p.external.Requests()) - external, len(p.local.Requests()) - local})
			_, class := c.kept(t, h.conversation)
			assert.Equal(t, string(sensitivity.Clean), class)
			assert.Empty(t, slices.DeleteFunc(c.events(t, h.conversation), func(e string) bool { return strings.HasPrefix(e, "catalog ") }), "the gate decided nothing worth recording")
		})
	}
}
