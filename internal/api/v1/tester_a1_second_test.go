package v1

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func init() {
	proofPaths = append(proofPaths,
		proofPath{name: "tester: around what is left out", use: modelconn.UseChat, run: attackAroundLeftOut},
	)
}

// refusalsTold is what the people who manage models are told of until the test ends.
func refusalsTold(t *testing.T, p *proof) *[]string {
	t.Helper()
	told := &[]string{}
	models := p.server.ModelConnections()
	models.OnRefusal(func(_ context.Context, r modelconn.Refusal) {
		*told = append(*told, r.Connection.ID+" "+string(r.Reason))
	})
	t.Cleanup(func() { models.OnRefusal(nil) })
	return told
}

// attackAroundLeftOut is what a turn sent again without an address leaves behind.
func attackAroundLeftOut(t *testing.T, p *proof) {
	c := p.chatting(t)
	sensitive := sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}
	both := func(t *testing.T, canary, other string) {
		_, table := p.owned(t, canary+"@example.com")
		raw, err := json.Marshal(map[string]any{"ids": []string{table}})
		require.NoError(t, err)
		c.calling("fetch", map[string]any{"ids": []string{table}})
		one := c.external.Answer
		both := func(r llmtest.Request) (*llm.Reply, error) {
			out, err := one(r)
			if err == nil && len(out.Calls) == 1 {
				out.Calls = []llm.ToolCall{{ID: "a-" + uuid.NewString(), Name: "fetch", Input: raw}, {ID: "b-" + uuid.NewString(), Name: other, Input: json.RawMessage(`{}`)}}
			}
			return out, err
		}
		c.external.Answer, c.local.Answer = both, both
	}
	gate := func(t *testing.T, id string) (out []string) {
		for _, e := range c.events(t, id) {
			if strings.HasPrefix(e, "sensitive_") || strings.HasPrefix(e, "model_") {
				out = append(out, e)
			}
		}
		return out
	}
	for name, rule := range map[string]modelconn.SensitiveData{"nothing to continue on": {}, "a local model to continue on": {ContinueOn: localModel}} {
		t.Run("an address alone, with "+name, func(t *testing.T) {
			p.setRule(t, rule)
			canary, who := newCanary(), c.asker(t)
			_, table := p.owned(t, canary+"@example.com")
			c.calling("fetch", map[string]any{"ids": []string{table}})
			before, told := len(p.external.Requests()), refusalsTold(t, p)
			h := c.say(t, who, "", person("look it up"), nil)
			assert.Equal(t, "done", h.status, "%v", h.errors)
			assert.Empty(t, h.notices)
			assert.Empty(t, *told, "what an answer went on without was not refused")
			assert.Len(t, p.external.Requests(), before+2)
			assert.Empty(t, p.external.Find(canary))
			assert.Empty(t, gate(t, h.conversation))
			stored, class := c.kept(t, h.conversation)
			assert.NotContains(t, stored, canary)
			assert.Equal(t, "clean", class)
		})
	}
	t.Run("an agent's sensitive result read together with an address", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		agent, _ := p.ran(t, canary, "sensitive")
		_, table := p.owned(t, "ann@example.com")
		c.calling("fetch", map[string]any{"ids": []string{table, agent}})
		h := c.say(t, c.asker(t), "", person("look it up"), nil)
		assert.Equal(t, "failed", h.status)
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("an address beside something sensitive", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary, address, who := newCanary(), newCanary(), c.asker(t)
		both(t, address, "get_probe")
		c.tools.canary, c.tools.from = canary, sensitive
		told := refusalsTold(t, p)
		h := c.say(t, who, "", person("look it up"), nil)
		assert.Equal(t, []string{externalModel + " " + string(modelconn.ReasonSensitive)}, *told)
		assert.Equal(t, "failed", h.status)
		require.Len(t, h.errors, 1)
		assert.Contains(t, h.errors[0], "tagged PII")
		events := gate(t, h.conversation)
		require.Len(t, events, 1, "one refusal")
		assert.Contains(t, events[0], "sensitive_refused")
		assert.Contains(t, events[0], "tagged PII")
		c.say(t, who, h.conversation, person("never mind"), nil)
		assert.Empty(t, p.external.Find(canary))
		assert.Empty(t, p.external.Find(address))
	})
	t.Run("an address beside something sensitive, with a model to continue on", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{ContinueOn: localModel})
		canary, address, who := newCanary(), newCanary(), c.asker(t)
		both(t, address, "get_probe")
		c.tools.canary, c.tools.from = canary, sensitive
		h := c.say(t, who, "", person("look it up"), nil)
		assert.Equal(t, "done", h.status, "%v", h.errors)
		require.Len(t, h.notices, 1)
		assert.Contains(t, h.notices[0], "tagged PII")
		events := gate(t, h.conversation)
		require.Len(t, events, 2)
		assert.Contains(t, events[0], "model_switched")
		assert.Contains(t, events[0], "tagged PII")
		assert.Contains(t, events[1], "sensitive_allowed", "the local model was given it")
		assert.NotEmpty(t, p.local.Find(canary))
		assert.Empty(t, p.external.Find(canary))
		assert.Empty(t, p.external.Find(address))
	})
	t.Run("an address stored while a change waits", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		address, who := newCanary(), c.asker(t)
		both(t, address, "change_probe")
		c.tools.canary, c.tools.from = "ok", sensitivity.Origin{Kind: sensitivity.Marmot}
		h := c.say(t, who, "", person("look it up"), nil)
		require.NotEmpty(t, h.action)
		stored, _ := c.kept(t, h.conversation)
		require.Contains(t, stored, address, "it waits with its label")
		decided := &heard{conversation: h.conversation}
		require.NoError(t, c.service.Decide(t.Context(), who, h.action, true, decided))
		assert.Equal(t, "done", decided.status, "%v", decided.errors)
		next := c.say(t, who, h.conversation, person("never mind"), nil)
		assert.Equal(t, "done", next.status, "%v", next.errors)
		assert.Empty(t, p.external.Find(address))
	})
	t.Run("a conversation that read an address first and something sensitive after", func(t *testing.T) {
		canary, who := newCanary(), c.asker(t)
		p.setRule(t, modelconn.SensitiveData{Allowed: modelconn.AllowedAny})
		_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: localModel}, "")
		require.NoError(t, err)
		_, table := p.owned(t, "ann@example.com")
		c.calling("fetch", map[string]any{"ids": []string{table}})
		h := c.say(t, who, "", person("look it up"), nil)
		c.calling("get_probe", map[string]any{})
		calls := p.local.Answer
		p.local.Answer = func(r llmtest.Request) (*llm.Reply, error) {
			out, err := calls(r)
			if err == nil && len(out.Calls) == 0 {
				out.Text = "It says " + canary
			}
			return out, err
		}
		c.tools.canary, c.tools.from = canary, sensitive
		c.say(t, who, h.conversation, person("look it up"), nil)
		require.NotEmpty(t, p.local.Find(canary))
		_, err = p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: externalModel}, "")
		require.NoError(t, err)
		p.setRule(t, modelconn.SensitiveData{})
		next := c.say(t, who, h.conversation, person("never mind"), nil)
		assert.Equal(t, "failed", next.status)
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("a second thread refused after one that was read", func(t *testing.T) {
		who := c.asker(t)
		who.Via = assistant.Via{Surface: "slack"}
		c.calling("search", map[string]any{"query": "people"})
		p.setRule(t, modelconn.SensitiveData{Untraced: modelconn.UntracedAllowed})
		h := c.say(t, who, "", person("and this?"), &assistant.PageContext{Thread: &assistant.Thread{Text: "Sam: hello", Read: 1, Until: "1.1"}})
		require.Equal(t, "done", h.status, "%v", h.errors)
		p.setRule(t, modelconn.SensitiveData{})
		next := c.say(t, who, h.conversation, person("and that?"), &assistant.PageContext{Thread: &assistant.Thread{Text: "Sam: bye", Read: 1, Until: "2.2", Since: true}})
		assert.Equal(t, "failed", next.status)
		until, err := c.service.ThreadReadUntil(t.Context(), who.UserID, h.conversation)
		require.NoError(t, err)
		assert.Equal(t, "1.1", until)
	})
}
