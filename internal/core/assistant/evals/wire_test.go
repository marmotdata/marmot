//go:build eval

package evals

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// This file is all of the evals that builds the assistant and its model. A change to how either is built is followed here, in the same commit, and nowhere else in the evals.

// connected gives every turn the one model the eval runs on.
type connected modelconn.Resolved

func (c connected) Resolve(context.Context, modelconn.Purpose, string) (*modelconn.Resolved, error) {
	return (*modelconn.Resolved)(&c), nil
}

// newAssistant is the assistant on one model, answering about the Marmot at address through api.
func newAssistant(db *pgxpool.Pool, model llm.ChatModel, api modelAPI, address string, handler http.Handler) *assistant.Service {
	svc := assistant.New(db, connected{Model: model, Connection: modelconn.Connection{ID: "eval", Name: api.Model, ContextTokens: api.Context}}, assistant.Config{BaseURL: address})
	svc.SetAPI(handler)
	return svc
}

// modelAPI is the model the environment names, and the API it is asked through.
type modelAPI struct {
	Model    string
	Protocol string
	BaseURL  string
	Context  int
}

// host is the host the model is asked at, for the record of what a run was measured on.
func (a modelAPI) host() string {
	if a.BaseURL == "" {
		return "api.anthropic.com"
	}
	u, err := url.Parse(a.BaseURL)
	if err != nil {
		return ""
	}
	return u.Host
}

// chosenAPI reads which model to ask and where.
func chosenAPI(name string, contextTokens int) (modelAPI, error) {
	a := modelAPI{Model: name, Context: contextTokens, BaseURL: os.Getenv("MARMOT_EVAL_BASE_URL")}
	def := "openai"
	if strings.HasPrefix(name, "claude") {
		def = "anthropic"
	}
	switch a.Protocol = env("MARMOT_EVAL_PROTOCOL", def); a.Protocol {
	case "openai":
		if a.BaseURL == "" {
			a.BaseURL = "http://127.0.0.1:11434/v1"
		}
	case "anthropic":
	default:
		return a, fmt.Errorf("MARMOT_EVAL_PROTOCOL is %q: it is anthropic or openai", a.Protocol)
	}
	return a, nil
}

// newModel is the model behind an API.
func newModel(a modelAPI, apiKey string) (llm.ChatModel, error) {
	if a.Protocol == "anthropic" {
		return llm.NewAnthropicModel(llm.AnthropicConfig{BaseURL: a.BaseURL, APIKey: apiKey, Model: a.Model})
	}
	return llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: a.BaseURL, APIKey: apiKey, Model: a.Model})
}
