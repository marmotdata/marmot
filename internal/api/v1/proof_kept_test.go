package v1

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "a long result that later turns keep", use: modelconn.UseChat, run: proveKept})
}

// proveKept shows that a result which stays whole into later turns stays where it may be: a model outside the network that reads the same history is not given it.
func proveKept(t *testing.T, p *proof) {
	c, canary := p.chatting(t), newCanary()
	twin := &llmtest.Recorder{ModelName: "kept", Protocol: "kept"}
	for id, l := range map[string]modelconn.Location{"kept-local": modelconn.LocationLocal, "kept-external": modelconn.LocationExternal} {
		require.NoError(t, p.server.ModelConnections().AddProvided(modelconn.Provided{
			Connection: modelconn.Connection{ID: id, Name: id, Model: "kept", ContextTokens: 200_000, Location: l},
			Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return twin, nil },
		}))
	}
	choose := func(id string) {
		_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: id}, "")
		require.NoError(t, err)
	}
	defer choose(externalModel)
	choose("kept-local")
	p.setRule(t, modelconn.SensitiveData{})
	c.calling("get_probe", map[string]any{})
	twin.Answer = p.local.Answer
	c.tools.canary = strings.Repeat("A row of a table.\n", 300) + canary
	c.tools.from = sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}
	who := c.asker(t)
	h := c.say(t, who, "", person("look it up"), nil)
	require.Equal(t, "done", h.status, "%v", h.errors)

	h = c.say(t, who, h.conversation, person("and again"), nil)
	require.Equal(t, "done", h.status, "%v", h.errors)
	sent := twin.Requests()
	require.NotEmpty(t, sent[len(sent)-1].Find(canary), "the later turn has the end of the result, or this proves nothing")

	choose("kept-external")
	h = c.say(t, who, h.conversation, person("and once more"), nil)
	assert.Equal(t, "failed", h.status)
	assert.Len(t, twin.Requests(), len(sent), "nothing of the conversation goes outside")
}
