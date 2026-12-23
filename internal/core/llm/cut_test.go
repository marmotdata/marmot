package llm

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Ollama drops the oldest messages of a request that is longer than the model's window and says nothing: 31,348 tokens counted of about 87,000 sent, on gpt-oss with a window of 32,768. The count is the only sign of it.
func TestAReplyToAShortenedRequestSaysSo(t *testing.T) {
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	// 35,000 characters are about 10,000 tokens
	long := strings.Repeat("invented ", 35_000/9)
	reply := func(counted int) func(stream bool) string {
		return func(stream bool) string {
			usage := fmt.Sprintf(`"usage":{"prompt_tokens":%d,"completion_tokens":2}`, counted)
			if stream {
				return `{"choices":[{"delta":{"content":"Yes."},"finish_reason":"stop"}],` + usage + `}`
			}
			return `{"choices":[{"message":{"content":"Yes."},"finish_reason":"stop"}],` + usage + `}`
		}
	}
	ask := func(t *testing.T, m ChatModel, text string, tools []ToolDef, stream bool) *Reply {
		t.Helper()
		c, err := m.Chat("c", "s", tools, nil)
		require.NoError(t, err)
		var r *Reply
		if stream {
			r, err = c.SendStream(context.Background(), Turn{Text: text}, nil)
		} else {
			r, err = c.Send(context.Background(), Turn{Text: text})
		}
		require.NoError(t, err)
		return r
	}

	m, _ := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(reply(4096)(false)), streamReply(reply(4096)(true)))
	assert.InDelta(t, 10_000, ask(t, m, long, nil, false).CutFrom, 100)
	assert.InDelta(t, 10_000, ask(t, m, long, nil, true).CutFrom, 100)
	assert.Equal(t, 1, strings.Count(logged.String(), "\n"), "a connection is told of once: %s", logged.String())
	assert.Contains(t, logged.String(), `"counted":4096`)

	other, _ := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(reply(4096)(false)))
	ask(t, other, long, nil, false)
	assert.Equal(t, 2, strings.Count(logged.String(), "\n"), "another connection is told of too")

	schemas := []ToolDef{{Name: "search", Schema: map[string]any{"query": map[string]any{"type": "string", "enum": strings.Fields(long)}}}}
	for name, c := range map[string]struct {
		counted int
		text    string
		tools   []ToolDef
	}{
		"counted in full":                     {10_000, long, nil},
		"a tokeniser that counts fewer":       {7_300, long, nil},
		"no count":                            {0, long, nil},
		"too short to be cut":                 {40, "hello", nil},
		"tools a template writes far shorter": {5_500, "hello", schemas},
		"text of more bytes than letters":     {2_500, strings.Repeat("маяк ", 1_600), nil},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(reply(c.counted)(false)))
			assert.Zero(t, ask(t, m, c.text, c.tools, false).CutFrom)
		})
	}
}
