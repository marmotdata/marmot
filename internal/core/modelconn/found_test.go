package modelconn

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestFoundLooksOnlyWhenThereIsSomethingToOffer(t *testing.T) {
	db := pgtest.TempDB(t)
	looked := 0
	fresh := func(cfg config.ModelsConfig) *Service {
		s := NewService(db, settings.NewPostgresStore(db), nil)
		s.look = func(context.Context) []llm.FoundModel {
			looked++
			return []llm.FoundModel{
				{Service: "Ollama", BaseURL: "http://127.0.0.1:11434/v1", Model: "gpt-oss:20b", ContextTokens: 65536, Here: true},
				{Service: "LM Studio", BaseURL: "http://127.0.0.1:1234/v1", Model: "qwen", ContextTokens: 4096},
			}
		}
		c, err := FromConfig(cfg)
		require.NoError(t, err)
		require.NoError(t, s.UseConfig(t.Context(), c))
		return s
	}
	found := func(s *Service) []FoundModel {
		got, err := s.Found(t.Context())
		require.NoError(t, err)
		require.NotNil(t, got.Models)
		assert.Contains(t, []string{"http://localhost:11434/v1", "http://host.docker.internal:11434/v1"}, got.OllamaAddress)
		return got.Models
	}

	on := config.ModelsConfig{FindLocal: true}
	s := fresh(on)
	assert.Equal(t, []FoundModel{
		{Service: "Ollama", BaseURL: "http://127.0.0.1:11434/v1", Model: "gpt-oss:20b", ContextTokens: 65536, Here: true},
		{Service: "LM Studio", BaseURL: "http://127.0.0.1:1234/v1", Model: "qwen", ContextTokens: 4096, TooSmall: true},
	}, found(s))
	assert.Equal(t, 1, looked)

	looked = 0
	assert.Empty(t, found(NewService(db, settings.NewPostgresStore(db), nil)), "off until the server turns it on")
	assert.Empty(t, found(fresh(config.ModelsConfig{})), "turned off")
	managed := on
	managed.Managed = true
	assert.Empty(t, found(fresh(managed)), "managed by the configuration")
	provided := on
	provided.ModelConfig = config.ModelConfig{Name: "Gateway", Protocol: "openai", BaseURL: "https://models.example.com/v1", Model: "m", ContextTokens: 65536}
	assert.Empty(t, found(fresh(provided)), "one in the configuration")
	_, err := s.Create(t.Context(), Input{Name: "Mine", Protocol: ProtocolOpenAI, BaseURL: "http://localhost:9/v1", Model: "m", ContextTokens: 65536}, "")
	require.NoError(t, err)
	assert.Empty(t, found(s), "one is connected")
	assert.Zero(t, looked)
}
