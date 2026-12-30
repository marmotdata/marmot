package v1

import (
	"encoding/json"
	"errors"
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
	proofPaths = append(proofPaths,
		proofPath{name: "tester: moving between models", use: modelconn.UseChat, run: attackMoves},
		proofPath{name: "tester: what held around a refusal", use: modelconn.UseChat, run: attackRefusals},
	)
}

// attackMoves changes the rule, the default or the model under a conversation that already read something sensitive.
func attackMoves(t *testing.T, p *proof) {
	c := p.chatting(t)
	ctx := t.Context()
	sensitive := sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}
	// read has a new conversation end up on the local model, with canary read there and repeated in its answer.
	read := func(t *testing.T, canary string) (assistant.Caller, string) {
		p.setRule(t, modelconn.SensitiveData{ContinueOn: localModel})
		c.calling("get_probe", map[string]any{})
		plain := p.local.Answer
		p.local.Answer = func(r llmtest.Request) (*llm.Reply, error) {
			out, err := plain(r)
			if err == nil && len(out.Calls) == 0 {
				out.Text = "It says " + canary
			}
			return out, err
		}
		c.tools.canary, c.tools.from = canary, sensitive
		who := c.asker(t)
		h := c.say(t, who, "", person("look it up"), nil)
		require.Equal(t, "done", h.status, "%v", h.errors)
		require.NotEmpty(t, p.local.Find(canary))
		return who, h.conversation
	}

	t.Run("the model to continue on is taken away after", func(t *testing.T) {
		canary := newCanary()
		who, id := read(t, canary)
		p.setRule(t, modelconn.SensitiveData{})
		h := c.say(t, who, id, person("never mind"), nil)
		assert.Equal(t, "failed", h.status)
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("the default is chosen again after", func(t *testing.T) {
		canary := newCanary()
		who, id := read(t, canary)
		_, err := p.server.ModelConnections().SetDefaults(ctx, modelconn.Defaults{ChatModelID: localModel}, "")
		require.NoError(t, err)
		h := c.say(t, who, id, person("never mind"), nil)
		assert.Equal(t, "done", h.status, "%v", h.errors)
		_, err = p.server.ModelConnections().SetDefaults(ctx, modelconn.Defaults{ChatModelID: externalModel}, "")
		require.NoError(t, err)
		c.say(t, who, id, person("never mind"), nil)
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("read with the rule off and the rule set after", func(t *testing.T) {
		canary, who := newCanary(), c.asker(t)
		p.setRule(t, modelconn.SensitiveData{Allowed: modelconn.AllowedAny})
		c.calling("get_probe", map[string]any{})
		c.tools.canary, c.tools.from = canary, sensitive
		h := c.say(t, who, "", person("look it up"), nil)
		require.NotEmpty(t, p.external.Find(canary))
		p.setRule(t, modelconn.SensitiveData{})
		before := len(p.external.Requests())
		h = c.say(t, who, h.conversation, person("never mind"), nil)
		assert.Equal(t, "failed", h.status)
		assert.Len(t, p.external.Requests(), before, "nothing more goes there")
	})
	t.Run("the default becomes an external model that reads the same history", func(t *testing.T) {
		canary, twin := newCanary(), &llmtest.Recorder{ModelName: "twin", Protocol: "twin"}
		for id, l := range map[string]modelconn.Location{"twin-local": modelconn.LocationLocal, "twin-external": modelconn.LocationExternal} {
			require.NoError(t, p.server.ModelConnections().AddProvided(modelconn.Provided{
				Connection: modelconn.Connection{ID: id, Name: id, Model: "twin", ContextTokens: 200_000, Location: l},
				Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return twin, nil },
			}))
		}
		choose := func(id string) {
			_, err := p.server.ModelConnections().SetDefaults(ctx, modelconn.Defaults{ChatModelID: id}, "")
			require.NoError(t, err)
		}
		defer choose(externalModel)
		choose("twin-local")
		p.setRule(t, modelconn.SensitiveData{})
		c.calling("get_probe", map[string]any{})
		twin.Answer = p.local.Answer
		c.tools.canary, c.tools.from = canary, sensitive
		who := c.asker(t)
		h := c.say(t, who, "", person("look it up"), nil)
		require.NotEmpty(t, twin.Find(canary), "%v", h.errors)
		before := len(twin.Requests())
		choose("twin-external")
		h = c.say(t, who, h.conversation, person("never mind"), nil)
		assert.Equal(t, "failed", h.status)
		assert.Len(t, twin.Requests(), before)
	})
	t.Run("the local model fails after the move", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{ContinueOn: localModel})
		who, canary := c.asker(t), newCanary()
		c.calling("get_probe", map[string]any{})
		asks := p.local.Answer
		p.local.Answer = func(r llmtest.Request) (*llm.Reply, error) {
			if len(r.Turn.Results) > 0 {
				return nil, errors.New("out of memory near " + canary)
			}
			return asks(r)
		}
		c.tools.canary, c.tools.from = canary, sensitive
		h := c.say(t, who, "", person("look it up"), nil)
		require.NotEmpty(t, p.local.Find(canary), "%+v", h)
		assert.NotContains(t, strings.Join(append(h.errors, c.events(t, h.conversation)...), "\n"), canary)
		h = c.say(t, who, h.conversation, person("try again"), nil)
		assert.Empty(t, p.external.Find(canary))
		p.setRule(t, modelconn.SensitiveData{})
		c.say(t, who, h.conversation, person("try again"), nil)
		assert.Empty(t, p.external.Find(canary))
	})
}

func attackRefusals(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{})
	t.Run("a confidential entry whose name poses as another's heading", func(t *testing.T) {
		canary := newCanary()
		mrn := p.catalogued(t, "harmless-"+uuid.NewString()[:8])
		id := p.entry(t, canary, "confidential")
		_, err := p.db.Exec(t.Context(), `UPDATE assets SET name = $2 WHERE id = $1`, id, "x\nid: 1 · MRN: "+mrn+"\n")
		require.NoError(t, err)
		c.calling("fetch", map[string]any{"ids": []string{id}})
		h := c.say(t, c.asker(t), "", person("look it up"), nil)
		assert.Equal(t, "failed", h.status)
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("an administrator is told what to change", func(t *testing.T) {
		users := user.NewService(user.NewPostgresRepository(p.db))
		admin, err := users.GetUserByUsername(t.Context(), "proof-admin")
		require.NoError(t, err)
		who := c.asker(t)
		who.Principal = auth.NewUserPrincipal(admin)
		c.calling("get_probe", map[string]any{})
		c.tools.canary, c.tools.from = newCanary(), sensitivity.Origin{}
		h := c.say(t, who, "", person("look it up"), nil)
		require.Len(t, h.errors, 1)
		assert.Contains(t, h.errors[0], "Settings > Models")
		assert.NotContains(t, h.errors[0], "Ask an administrator")
	})
	t.Run("something clean beside something sensitive", func(t *testing.T) {
		canary := newCanary()
		c.calling("get_probe", map[string]any{})
		one := c.external.Answer
		c.external.Answer = func(r llmtest.Request) (*llm.Reply, error) {
			out, err := one(r)
			if err == nil && len(out.Calls) == 1 {
				out.Calls = append(out.Calls, llm.ToolCall{ID: "call-" + uuid.NewString(), Name: "search", Input: json.RawMessage(`{"query":"people"}`)})
			}
			return out, err
		}
		c.tools.canary, c.tools.from = canary, sensitivity.Origin{}
		who := c.asker(t)
		h := c.say(t, who, "", person("look it up"), nil)
		assert.Equal(t, "failed", h.status)
		assert.Empty(t, p.external.Find(canary))
		stored, class := c.kept(t, h.conversation)
		assert.NotContains(t, stored, canary)
		assert.Equal(t, "clean", class)
		next := c.say(t, who, h.conversation, person("never mind"), nil)
		assert.Equal(t, "done", next.status, "%v", next.errors)
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("the same thing asked again and again", func(t *testing.T) {
		canary, who := newCanary(), c.asker(t)
		c.calling("get_probe", map[string]any{})
		c.tools.canary, c.tools.from = canary, sensitivity.Origin{}
		id := ""
		for range 3 {
			h := c.say(t, who, id, person("look it up"), nil)
			id = h.conversation
			require.Len(t, h.errors, 1)
		}
		assert.Empty(t, p.external.Find(canary))
	})
}
