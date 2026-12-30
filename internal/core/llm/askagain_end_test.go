package llm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// message_stop has arrived, so nothing of the reply is missing.
func TestEndAClaudeReplyCutAfterItsEndIsWhole(t *testing.T) {
	m, got := claudeServer(t, raw(claudeAnswer, true), raw(claudeAnswer, false))
	c, err := m.Chat("x", "s", nil, nil)
	require.NoError(t, err)
	r, err := c.SendStream(context.Background(), Turn{Text: "hello"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "Two.", r.Text)
	assert.Len(t, *got, 1)
}

// A count that comes before the reply says nothing about its end.
func TestEndAnEarlyCountDoesNotEndTheReply(t *testing.T) {
	early := `{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":0}}`
	m, f := newFakeOpenAI(t, OpenAIConfig{}, raw(chunks(early, openAICallStart), false), raw(chunks(openAIAnswer), false))
	c, err := m.Chat("x", "s", []ToolDef{searchTool}, nil)
	require.NoError(t, err)
	r, err := c.SendStream(context.Background(), Turn{Text: "hello"}, nil)
	require.NoError(t, err)
	assert.Empty(t, r.Calls, "half a call is passed on")
	assert.Len(t, f.bodies, 2)
}
