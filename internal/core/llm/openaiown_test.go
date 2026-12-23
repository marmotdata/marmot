package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOwnOpenAI(t *testing.T) {
	for base, want := range map[string]bool{
		"https://api.openai.com/v1": true, "https://API.openai.com/v1": true, "https://eu.api.openai.com/v1": true,
		"https://notapi.openai.com.example.org/v1": false, "https://myapi.openai.com/v1": false, "http://localhost:11434/v1": false, "https://openrouter.ai/api/v1": false, "://": false,
	} {
		assert.Equal(t, want, ownOpenAI(base), base)
	}
}

func TestSuggestOpenAI(t *testing.T) {
	suggested := func(ids ...string) string {
		found := make([]OfferedModel, 0, len(ids))
		for _, id := range ids {
			found = append(found, OfferedModel{ID: id})
		}
		out := ""
		for _, m := range suggestOpenAI(found) {
			if m.Suggested {
				out += m.ID
			}
		}
		return out
	}
	assert.Equal(t, "gpt-5.6-terra", suggested("gpt-6-luna", "gpt-5.6-sol", "gpt-5.6-terra"))
	assert.Equal(t, "gpt-6-luna", suggested("gpt-5.4-mini", "gpt-6-luna"))
	assert.Empty(t, suggested("gpt-5.6-sol", "gpt-6.3-astra"), "nobody gets the dearest without having picked it")
	assert.Empty(t, suggested("gpt-5.6-terra-2026-01-01", "ft:gpt-5.6-terra:us"), "only a name the account has")
	assert.Empty(t, suggested())
	assert.Equal(t, 1_050_000, suggestOpenAI([]OfferedModel{{ID: "gpt-5.6-terra"}})[0].ContextTokens)
}

func TestModelsThatHoldNoConversation(t *testing.T) {
	for _, id := range []string{"text-embedding-3-large", "omni-moderation-latest", "whisper-1", "tts-1-hd", "gpt-4o-mini-tts", "gpt-transcribe", "gpt-image-2.6-flare", "chatgpt-image-latest", "gpt-realtime-2.1", "gpt-live-1.2", "gpt-audio-1.5", "davinci-002", "babbage-002", "gpt-3.5-turbo-instruct", "nomic-embed-text:latest", "openai/whisper-large-v3"} {
		assert.True(t, noChat.MatchString(id), id)
	}
	for _, id := range []string{"gpt-5.6-terra", "gpt-6-luna", "o3", "chat-latest", "gpt-oss:20b", "llama-3.1-8b-instruct", "qwen3:8b", "claude-x", "mistralai/mixtral-8x7b-instruct", "olive-7b", "liveness"} {
		assert.False(t, noChat.MatchString(id), id)
	}
}

func TestRequestForOpenAI(t *testing.T) {
	sent := func(base, model, effort string, tools []ToolDef) map[string]any {
		m, err := NewOpenAIModel(OpenAIConfig{BaseURL: base, Model: model, Effort: effort, MaxOutputTokens: 100})
		require.NoError(t, err)
		chat, err := m.Chat("s", "system", tools, nil)
		require.NoError(t, err)
		raw, err := json.Marshal(chat.(*openAIConversation).request(nil, false)) //nolint:forcetypeassert // Chat returns nothing else
		require.NoError(t, err)
		var body map[string]any
		require.NoError(t, json.NewDecoder(strings.NewReader(string(raw))).Decode(&body))
		return body
	}
	const own = "https://api.openai.com/v1"
	tools := []ToolDef{{Name: "find"}}

	body := sent(own, "gpt-5.6-terra", "", tools)
	assert.InDelta(t, 100, body["max_completion_tokens"], 0)
	assert.NotContains(t, body, "max_tokens")
	assert.Equal(t, "none", body["reasoning_effort"])

	assert.Equal(t, "high", sent(own, "gpt-5.6-terra", "high", tools)["reasoning_effort"], "what someone set is sent")
	assert.NotContains(t, sent(own, "gpt-5.6-terra", "", nil), "reasoning_effort")
	assert.NotContains(t, sent(own, "o3", "", tools), "reasoning_effort", "a model that may not know none")

	body = sent("http://localhost:11434/v1", "gpt-5.6-terra", "", tools)
	assert.InDelta(t, 100, body["max_tokens"], 0)
	assert.NotContains(t, body, "max_completion_tokens")
	assert.NotContains(t, body, "reasoning_effort")
}
