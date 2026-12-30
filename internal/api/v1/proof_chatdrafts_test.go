package v1

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/pkg/config"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "agent draft asked for in chat", use: modelconn.UseDraft, run: proveChatDrafts})
}

// proveChatDrafts asks for an agent in chat, with the real tool and the real drafting behind it. A draft may go where the conversation it was asked for in may go.
func proveChatDrafts(t *testing.T, p *proof) {
	c := p.chatting(t)
	// asks has both models draft an agent for description when asked to look it up, and answers the draft itself
	asks := func(description string) {
		c.calling("draft_agent", map[string]any{"description": description})
		chat := c.external.Answer
		both := func(r llmtest.Request) (*llm.Reply, error) {
			if strings.Contains(r.Turn.Text, "Watch the shop") && !strings.Contains(r.Turn.Text, "look it up") {
				return calls("propose_task", map[string]any{"name": "Watcher", "summary": "Watches.", "instructions": "Say how it is going.", "when": map[string]any{"type": "manual"}}), nil
			}
			return chat(r)
		}
		c.external.Answer, c.local.Answer = both, both
	}
	use := func(t *testing.T, id string) {
		_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: id, TasksModelID: id}, "")
		require.NoError(t, err)
	}
	// drafting is someone who may draft, with the tools of a service of its own, since a person may ask one server for only so many drafts in a minute
	drafting := func(t *testing.T) assistant.Caller {
		a := newProofAgents(t, p)
		tools := tasksAPI.NewHandler(a.svc, nil, nil, nil, nil, &config.Config{}).AssistantTools()
		c.service.WithTools(assistant.JoinTools(assistant.ToolSet{Name: "agents", Tools: tools}, assistant.ToolSet{Name: "probe", Tools: c.tools}))
		t.Cleanup(func() { c.service.WithTools(c.tools) })
		who := c.asker(t)
		who.Principal = a.by.Principal
		return who
	}
	for _, id := range []string{externalModel, localModel} {
		t.Run("nothing sensitive before, "+id, func(t *testing.T) {
			p.setRule(t, modelconn.SensitiveData{})
			use(t, id)
			canary, who := newCanary(), drafting(t)
			asks("Watch the shop, " + canary)
			h := c.say(t, who, "", person("look it up"), nil)
			assert.Equal(t, "waiting", h.status, "%v", h.errors)
			assert.NotEmpty(t, h.action, "no card with a draft")
			model := map[string]*llmtest.Recorder{externalModel: p.external, localModel: p.local}[id]
			assert.NotEmpty(t, model.Find(canary), "the draft never reached the model")
			assert.Equal(t, h.conversation, p.one(t, `SELECT coalesce(max(conversation_id::text), '') FROM model_usage WHERE use = 'draft' AND connection_id = $1 AND conversation_id = $2`, id, h.conversation), "the draft is not counted for the conversation")
		})
	}
	t.Run("something sensitive before", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{ContinueOn: localModel})
		use(t, externalModel)
		canary, who := newCanary(), drafting(t)
		c.calling("get_probe", map[string]any{})
		c.tools.canary, c.tools.from = "a guest", sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}
		h := c.say(t, who, "", person("look it up"), nil)
		require.Equal(t, "done", h.status, "%v", h.errors)
		require.Len(t, h.notices, 1, "it did not go on to the local model")
		asks("Watch the shop, " + canary)
		h = c.say(t, who, h.conversation, person("look it up"), nil)
		assert.Equal(t, "waiting", h.status, "%v", h.errors)
		assert.NotEmpty(t, h.action, "no card with a draft")
		assert.Empty(t, p.external.Find(canary), "sent to a model outside the network")
		assert.NotEmpty(t, p.local.Find(canary))
	})
}
