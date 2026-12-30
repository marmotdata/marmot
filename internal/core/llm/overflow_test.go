package llm

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What servers answer to a request that is too long, each in its own words, and answers that look alike and are not that.
func TestARequestThatIsTooLongIsRecognised(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"OpenAI":                    {400, `{"error":{"message":"This model's maximum context length is 128000 tokens. However, your messages resulted in 140000 tokens. Please reduce the length of the messages.","type":"invalid_request_error","param":"messages","code":"context_length_exceeded"}}`, true},
		"the code alone":            {400, `{"error":{"message":"Bad request","type":"invalid_request_error","code":"context_length_exceeded"}}`, true},
		"vLLM":                      {400, `{"error":{"message":"The decoder prompt (length 40000) is longer than the maximum model length of 32768. Make sure that max_model_len is no smaller than the number of text tokens.","type":"BadRequestError","param":null,"code":400}}`, true},
		"vLLM, older":               {400, `{"object":"error","message":"This model's maximum context length is 32768 tokens. However, you requested 40000 tokens.","type":"BadRequestError","code":400}`, true},
		"llama.cpp":                 {400, `{"error":{"code":400,"message":"request (40000 tokens) exceeds the available context size (32768 tokens), try increasing it","type":"exceed_context_size_error","n_prompt_tokens":40000,"n_ctx":32768}}`, true},
		"llama.cpp, the type alone": {400, `{"error":{"code":400,"message":"no","type":"exceed_context_size_error"}}`, true},
		"Ollama":                    {400, `{"error":"the input length exceeds the context length"}`, true},
		"a gateway to Claude":       {400, `{"error":{"message":"litellm.BadRequestError: AnthropicException - prompt is too long: 210000 tokens > 200000 maximum","type":null,"code":"400"}}`, true},
		"a gateway to Bedrock":      {400, `{"error":{"message":"BedrockException: Input is too long for requested model."}}`, true},
		"a gateway answering 500":   {500, `{"error":{"message":"upstream: {\"code\": \"context_length_exceeded\"}"}}`, true},

		"a bad request":        {400, `{"error":{"message":"messages.1: tool_use ids were found without tool_result blocks immediately after","type":"invalid_request_error"}}`, false},
		"a field too long":     {400, `{"error":{"message":"Invalid 'user': string too long. Expected a string with maximum length 64","code":"string_above_max_length"}}`, false},
		"too many a minute":    {429, `{"error":{"message":"Request too large: tokens per minute. The maximum context length is not the matter","type":"tokens"}}`, false},
		"the request repeated": {400, `{"error":{"message":"invalid message","type":"BadRequestError"},"input":"someone wrote prompt is too long"}`, false},
		"a web page":           {404, `<html>not found</html>`, false},
	} {
		t.Run(name, func(t *testing.T) {
			// A server error is tried again, so the same answer is queued for each try
			var replies []func(http.ResponseWriter)
			for range modelMaxRetries + 1 {
				replies = append(replies, statusReply(c.status, nil, c.body))
			}
			m, _ := newFakeOpenAI(t, OpenAIConfig{}, replies...)
			_, err := m.Start("s", nil).Send(context.Background(), Turn{Text: "hello"})
			require.Error(t, err)
			assert.Equal(t, c.want, errors.Is(err, ErrContextOverflow), "%v", err)
			var status *StatusError
			require.ErrorAs(t, err, &status)
			assert.Equal(t, c.status, status.StatusCode, "the server's own answer is kept")
		})
	}
}

func TestClaudeSaysARequestIsTooLong(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"the prompt":          {400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, true},
		"prompt and reply":    {400, `{"type":"error","error":{"type":"invalid_request_error","message":"input length and max_tokens exceed context limit: 199000 + 8192 > 200000"}}`, true},
		"another bad request": {400, `{"type":"error","error":{"type":"invalid_request_error","message":"messages: text content blocks must be non-empty"}}`, false},
		"too many a minute":   {429, `{"type":"error","error":{"type":"rate_limit_error","message":"prompt is too long for your rate"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			api := &fakeMessagesAPI{t: t, replies: []string{c.body}, status: []int{c.status}}
			_, err := newTestModel(t, api).Start("s", nil).Send(context.Background(), Turn{Text: "hello"})
			require.Error(t, err)
			assert.Equal(t, c.want, errors.Is(err, ErrContextOverflow), "%v", err)
		})
	}
}

// A server that fails once a stream has begun can only say so in the stream. Passed over, it read as a model that had nothing to say.
func TestAnErrorInTheMiddleOfAStreamIsAnError(t *testing.T) {
	for name, c := range map[string]struct {
		chunk    string
		overflow bool
		garbled  bool
	}{
		"too long":        {chunk: `{"error":{"message":"no","code":"context_length_exceeded"}}`, overflow: true},
		"unreadable call": {chunk: `{"error":{"message":"error parsing tool call: raw='{'","type":"api_error"}}`, garbled: true},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := newFakeOpenAI(t, OpenAIConfig{},
				streamReply(`{"choices":[{"delta":{"content":"Let me"}}]}`, c.chunk),
				streamReply(`{"choices":[{"delta":{"content":"Two."},"finish_reason":"stop"}],"error":null}`))
			chat, err := m.Chat("conv", "s", nil, nil)
			require.NoError(t, err)
			_, err = chat.SendStream(context.Background(), Turn{Text: "hello"}, nil)
			require.ErrorContains(t, err, "the reply broke off")
			assert.Equal(t, c.overflow, errors.Is(err, ErrContextOverflow))
			assert.Equal(t, c.garbled, UnreadableCall(err))

			reply, err := chat.SendStream(context.Background(), Turn{Text: "hello"}, nil)
			require.NoError(t, err, "the turn can be sent again")
			assert.Equal(t, "Two.", reply.Text)
		})
	}
}
