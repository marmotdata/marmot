package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deepSeekAPI answers as DeepSeek's guide to its thinking mode says: a request with tools is refused while thinking is on and a reply in it lacks its reasoning.
type deepSeekAPI struct {
	t       *testing.T
	replies []string
	bodies  []map[string]any
}

func (d *deepSeekAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	assert.Equal(d.t, "api.deepseek.com", r.URL.Host)
	var body map[string]any
	require.NoError(d.t, json.NewDecoder(r.Body).Decode(&body))
	d.bodies = append(d.bodies, body)
	answer := func(status int, kind, s string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(s)), Request: r}, nil
	}
	thinks := body["thinking"] == nil
	for _, raw := range body["messages"].([]any) {
		m := raw.(map[string]any)
		if text, _ := m["reasoning_content"].(string); m["role"] == "assistant" && body["tools"] != nil && thinks && text == "" {
			return answer(http.StatusBadRequest, "application/json", `{"error":{"message":"The reasoning_content in the thinking mode must be passed back to the API.","type":"invalid_request_error"}}`)
		}
	}
	require.NotEmpty(d.t, d.replies)
	message := d.replies[0]
	d.replies = d.replies[1:]
	if !thinks {
		var m map[string]any
		require.NoError(d.t, json.Unmarshal([]byte(message), &m))
		delete(m, "reasoning_content")
		message = asJSON(d.t, m)
	}
	const usage = `"usage":{"prompt_tokens":10,"completion_tokens":5}`
	if body["stream"] == true {
		return answer(http.StatusOK, "text/event-stream", `data: {"choices":[{"index":0,"delta":`+message+`}]}`+"\n\n"+`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],`+usage+"}\n\ndata: [DONE]\n\n")
	}
	return answer(http.StatusOK, "application/json", `{"choices":[{"message":`+message+`,"finish_reason":"stop"}],`+usage+`}`)
}

func newDeepSeek(t *testing.T, replies ...string) (ChatModel, *deepSeekAPI) {
	t.Helper()
	api := &deepSeekAPI{t: t, replies: replies}
	m, err := NewOpenAIModel(OpenAIConfig{BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-flash", HTTPClient: &http.Client{Transport: api}})
	require.NoError(t, err)
	return m, api
}

const (
	deepSeekCall  = `{"content":"","reasoning_content":"I should search.","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"search","arguments":"{}"}}]}`
	deepSeekSays  = `{"content":"Two.","reasoning_content":"It says two."}`
	deepSeekAgain = `{"content":"Yes.","reasoning_content":"I said two."}`
)

func TestDeepSeekIsGivenAllItThought(t *testing.T) {
	for _, stream := range []bool{false, true} {
		m, api := newDeepSeek(t, deepSeekCall, deepSeekSays, deepSeekAgain)
		var history json.RawMessage
		for _, turn := range []Turn{{Text: "How many?"}, result("a"), {Text: "Sure?"}} {
			// Each turn opens the conversation anew, as chat does
			c, err := m.Chat("c", "s", []ToolDef{searchTool}, history)
			require.NoError(t, err)
			var reply *Reply
			if stream {
				reply, err = c.SendStream(context.Background(), turn, func(s string) { assert.NotContains(t, s, "I ") })
			} else {
				reply, err = c.Send(context.Background(), turn)
			}
			require.NoError(t, err)
			assert.NotContains(t, asJSON(t, reply), "should search")
			history, err = c.History()
			require.NoError(t, err)
		}
		sent := asJSON(t, api.bodies[2])
		assert.Contains(t, sent, `"reasoning_content":"I should search."`)
		assert.Contains(t, sent, `"reasoning_content":"It says two."`)
		assert.NotContains(t, sent, `"thinking"`)

		other, f := newFakeOpenAI(t, OpenAIConfig{}, jsonReply(`{"choices":[{"message":{"content":"Yes."},"finish_reason":"stop"}]}`))
		c, err := other.Chat("c", "s", []ToolDef{searchTool}, history)
		require.NoError(t, err)
		_, err = c.Send(context.Background(), Turn{Text: "Really?"})
		require.NoError(t, err)
		assert.NotContains(t, asJSON(t, f.bodies[0]), "reasoning", "no other model is sent it")
		after, err := c.History()
		require.NoError(t, err)
		assert.NotContains(t, string(after), "reasoning")
	}
}

func TestDeepSeekGoesOnWithoutThinkingFromWhatAnotherModelSaid(t *testing.T) {
	m, api := newDeepSeek(t, deepSeekSays, deepSeekAgain)
	c, err := m.Chat("c", "s", []ToolDef{searchTool}, json.RawMessage(`{"protocol":"openai-chat","messages":[{"role":"user","content":"Hi"},{"role":"assistant","content":"Hello."}]}`))
	require.NoError(t, err)
	for _, text := range []string{"How many?", "Sure?"} {
		_, err = c.Send(context.Background(), Turn{Text: text})
		require.NoError(t, err)
	}
	for _, body := range api.bodies {
		assert.Equal(t, map[string]any{"type": "disabled"}, body["thinking"])
	}
}

func TestOnlyDeepSeeksOwnAddressIsDeepSeek(t *testing.T) {
	for base, want := range map[string]bool{
		"https://api.deepseek.com": true, "https://API.deepseek.com/v1": true, "https://api.deepseek.com/beta": true,
		"https://deepseek.com/v1": false, "https://api.deepseek.com.example.com/v1": false, "https://example.com/api.deepseek.com": false, "http://[fe80::1%25api.deepseek.com]/v1": false,
	} {
		assert.Equal(t, want, ownDeepSeek(base), base)
	}
}
