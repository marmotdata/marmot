//go:build eval

package evals

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	tasksAPI "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelconn/modelconntest"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/evals/spend"
)

// This file is all of the evals that builds the assistant and its model. A change to how either is built is followed here, in the same commit, and nowhere else in the evals.

// connected gives every turn the one model the eval runs on.
type connected modelconn.Resolved

func (c connected) Resolve(context.Context, modelconn.Purpose, string) (*modelconn.Resolved, error) {
	return (*modelconn.Resolved)(&c), nil
}

// Open gives the model everything, since what the evals ask about is made up.
func (c connected) Open(_ context.Context, o modelconn.Opening) (modelconn.Session, error) {
	return modelconntest.Open((*modelconn.Resolved)(&c), o)
}

func (c connected) MayHave(context.Context, string, sensitivity.Held) bool { return true }

// newAssistant is the assistant on one model, answering about the Marmot at address through api.
func newAssistant(db *pgxpool.Pool, model llm.ChatModel, api modelAPI, address string, handler http.Handler) *assistant.Service {
	svc := assistant.New(db, connected{Model: model, Connection: modelconn.Connection{ID: "eval", Name: api.Model, ContextTokens: api.Context}}, assistant.Config{BaseURL: address})
	svc.SetAPI(handler)
	return svc.WithTools(assistant.JoinTools(assistant.ToolSet{Name: "agents", Tools: agentDrafts{tasksAPI.NewHandler(&tasks.Service{}, nil, nil, nil, nil, nil).AssistantTools()}}))
}

// agentDrafts offers the tool that drafts an agent as the product does, by the same name and description and to the same messages, and answers it with a card that waits and holds no draft: whether an agent is offered is the assistant's doing, and how good a draft is has a suite of its own.
type agentDrafts struct{ assistant.ExtraTools }

// mayDraft is the caller as someone who may manage agents, which is all the product asks before it offers the tool.
func mayDraft(c assistant.Caller) assistant.Caller {
	c.Principal = auth.NewUserPrincipal(&user.User{Roles: []user.Role{{Name: "admin"}}})
	return c
}

func (a agentDrafts) Defs(ctx context.Context, c assistant.Caller) []llm.ToolDef {
	return a.ExtraTools.Defs(ctx, mayDraft(c))
}

func (a agentDrafts) Meant(ctx context.Context, c assistant.Caller, text string) (llm.ToolCall, bool) {
	return a.ExtraTools.(assistant.Meaner).Meant(ctx, mayDraft(c), text)
}

func (a agentDrafts) Call(_ context.Context, _ assistant.Caller, _ string, call llm.ToolCall) (modelconn.Result, *assistant.Action) {
	return modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID}}, &assistant.Action{
		Ref: "agent_draft:" + uuid.NewString(), Body: call.Input, Summary: "Save an agent", Display: &assistant.Display{Title: "Save the agent", Verb: "Save agent"}, ExpiresAt: time.Now().Add(time.Hour), Say: "Here is a draft of an agent that does this. An agent is saved only when you save it, and runs only after that.",
	}
}

func (agentDrafts) State(context.Context, assistant.Caller, []string) map[string]*assistant.ActionState {
	return nil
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
	a := modelAPI{Model: name, Context: contextTokens}
	a.Protocol, a.BaseURL = spend.Address(os.Getenv)
	if a.Protocol != "openai" && a.Protocol != "anthropic" {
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

func TestTheAssistantIsGivenTheToolThatDraftsAnAgent(t *testing.T) {
	tools := agentDrafts{tasksAPI.NewHandler(&tasks.Service{}, nil, nil, nil, nil, nil).AssistantTools()}
	defs := tools.Defs(t.Context(), assistant.Caller{})
	require.Len(t, defs, 1)
	require.Equal(t, offersAgent, defs[0].Name)
	_, meant := tools.Meant(t.Context(), assistant.Caller{}, "Every Monday at 9, tell me which repairs are late")
	require.True(t, meant)
	_, meant = tools.Meant(t.Context(), assistant.Caller{}, "Which repairs are late?")
	require.False(t, meant)
}
