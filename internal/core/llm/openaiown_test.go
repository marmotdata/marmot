package llm

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOwnOpenAI(t *testing.T) {
	for base, want := range map[string]bool{
		"https://api.openai.com/v1": true, "https://API.openai.com/v1": true, "https://eu.api.openai.com/v1": true,
		"https://notapi.openai.com.example.org/v1": false, "https://myapi.openai.com/v1": false, "http://localhost:11434/v1": false, "https://openrouter.ai/api/v1": false, "://": false, "http://[::1%25x.api.openai.com]/v1": false, "https://api.openai.com.example.org/v1": false,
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
	assert.Equal(t, "gpt-6.1-terra", suggested("gpt-6.2-sol", "gpt-5.6-terra", "gpt-6-luna", "gpt-6.1-terra"))
	assert.Equal(t, "gpt-5.6-terra", suggested("gpt-6-luna", "gpt-5.6-sol", "gpt-5.6-terra"))
	assert.Equal(t, "gpt-6-luna", suggested("gpt-5.4-mini", "gpt-6-luna"))
	assert.Empty(t, suggested("gpt-6.2-sol", "gpt-5.6-sol", "gpt-6.3-astra"), "nobody gets the dearest without having picked it")
	assert.Empty(t, suggested("gpt-5.6-terra-2026-01-01", "ft:gpt-5.6-terra:us"), "only a name the account has")
	assert.Empty(t, suggested())
	assert.Equal(t, 1_050_000, suggestOpenAI([]OfferedModel{{ID: "gpt-5.6-terra"}})[0].ContextTokens)
}

func TestModelsThatHoldNoConversation(t *testing.T) {
	for _, id := range []string{"text-embedding-3-large", "omni-moderation-latest", "whisper-1", "tts-1-hd", "gpt-4o-mini-tts", "gpt-transcribe", "gpt-image-2.6-flare", "chatgpt-image-latest", "gpt-realtime-2.1", "gpt-live-1.2", "gpt-audio-1.5", "davinci-002", "babbage-002", "gpt-3.5-turbo-instruct", "nomic-embed-text:latest", "openai/whisper-large-v3", "mistral-ocr-latest", "imagen-4.0-generate", "models/veo-3.1", "grok-imagine-video"} {
		assert.True(t, noChat.MatchString(id), id)
	}
	for _, id := range []string{"gpt-5.6-terra", "gpt-6-luna", "o3", "chat-latest", "gpt-oss:20b", "llama-3.1-8b-instruct", "qwen3:8b", "claude-x", "mistralai/mixtral-8x7b-instruct", "olive-7b", "liveness"} {
		assert.False(t, noChat.MatchString(id), id)
	}
}
