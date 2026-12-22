// Package modelconn keeps the language models an instance connects to and decides which one answers: the default for chat, the default for agents, or a model a single agent names. A connection speaks the OpenAI-compatible chat completions protocol (Ollama, vLLM, LM Studio, LiteLLM and hosted APIs that offer it) or the Anthropic Messages protocol. Its API key is stored encrypted, is never logged and is never returned. Routing between models, sensitivity rules and fallback are out of scope: a request gets exactly the model it resolves to.
package modelconn

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Protocol is how Marmot talks to a model.
type Protocol string // @name ModelProtocol

const (
	// ProtocolOpenAI is the OpenAI-compatible chat completions API.
	ProtocolOpenAI Protocol = "openai"
	// ProtocolAnthropic is the Anthropic Messages API.
	ProtocolAnthropic Protocol = "anthropic"
)

// Purpose is the kind of work a model is chosen for.
type Purpose string

const (
	// PurposeChat is a person's conversation with the assistant.
	PurposeChat Purpose = "chat"
	// PurposeTasks is an agent's run, which nobody watches as it happens.
	PurposeTasks Purpose = "tasks"
)

// SettingsKey is the instance_settings key that holds Defaults.
const SettingsKey = "models.defaults"

const (
	maxNameLength  = 100
	maxModelLength = 200
	maxURLLength   = 2048
	maxKeyLength   = 4096
	// maxContextTokens is far above any model's window and only catches a mistyped number.
	maxContextTokens = 10_000_000
)

var (
	// ErrNotFound is returned for a connection that does not exist.
	ErrNotFound = errors.New("model connection not found")
	// ErrNoModel is returned when nothing is connected, or a purpose has no default and more than one connection could serve it.
	ErrNoModel = errors.New("no language model is connected")
	// ErrNameTaken is returned when another connection has the same name.
	ErrNameTaken = errors.New("another model connection has that name")
	// ErrReadOnly is returned for a change to a connection Marmot's configuration provides.
	ErrReadOnly = errors.New("this model connection comes from Marmot's configuration and cannot be changed here")
	// ErrNoEncryption is returned when an API key is given but the server has no encryption key to store it with.
	ErrNoEncryption = errors.New("an API key can only be stored once server.encryption_key is set")
)

// ValidationError says which field is wrong and why.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

func invalid(field, message string) error { return &ValidationError{Field: field, Message: message} }

// Connection is a model as the API shows it: everything but its key.
type Connection struct {
	ID                 string     `json:"id"`
	Name               string     `json:"name"`
	Protocol           Protocol   `json:"protocol"`
	BaseURL            string     `json:"base_url"`
	Model              string     `json:"model"`
	ContextTokens      int        `json:"context_tokens"`
	MaxOutputTokens    int        `json:"max_output_tokens"`
	Effort             string     `json:"effort"`
	InputPricePerMTok  *float64   `json:"input_price_per_mtok,omitempty"`
	OutputPricePerMTok *float64   `json:"output_price_per_mtok,omitempty"`
	HasAPIKey          bool       `json:"has_api_key"`
	ReadOnly           bool       `json:"read_only"`
	LastTestAt         *time.Time `json:"last_test_at,omitempty"`
	LastTestOK         *bool      `json:"last_test_ok,omitempty"`
	LastTestMessage    string     `json:"last_test_message,omitempty"`
	CreatedBy          string     `json:"created_by,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
} // @name ModelConnection

// Cost is what usage cost on this connection in US dollars, and false when the connection has no prices.
func (c Connection) Cost(u llm.TokenUsage) (float64, bool) {
	if c.InputPricePerMTok == nil && c.OutputPricePerMTok == nil {
		return 0, false
	}
	var cost float64
	if c.InputPricePerMTok != nil {
		cost += float64(u.Input) / 1e6 * *c.InputPricePerMTok
	}
	if c.OutputPricePerMTok != nil {
		cost += float64(u.Output) / 1e6 * *c.OutputPricePerMTok
	}
	return cost, true
}

// Input creates or changes a connection. On a change, a nil APIKey keeps the stored key and ClearAPIKey removes it.
type Input struct {
	Name               string   `json:"name"`
	Protocol           Protocol `json:"protocol"`
	BaseURL            string   `json:"base_url"`
	Model              string   `json:"model"`
	ContextTokens      int      `json:"context_tokens"`
	MaxOutputTokens    int      `json:"max_output_tokens"`
	Effort             string   `json:"effort"`
	InputPricePerMTok  *float64 `json:"input_price_per_mtok,omitempty"`
	OutputPricePerMTok *float64 `json:"output_price_per_mtok,omitempty"`
	APIKey             *string  `json:"api_key,omitempty"`
	ClearAPIKey        bool     `json:"clear_api_key,omitempty"`
} // @name ModelConnectionInput

// Defaults are the models chosen when a request names none.
type Defaults struct {
	ChatModelID  string `json:"chat_model_id"`
	TasksModelID string `json:"tasks_model_id"`
} // @name ModelDefaults

// Provided is a connection Marmot's configuration or a distribution supplies rather than a person: it is listed and can be chosen, but not changed or removed here. Build makes its model for a purpose, so a provider can treat agents' runs differently from chat.
type Provided struct {
	Connection Connection
	Build      func(purpose Purpose) (llm.ChatModel, error)
}

// Resolved is the model a request is answered by, with the connection it came from, so the answer can say which model gave it.
type Resolved struct {
	Model      llm.ChatModel
	Connection Connection
}

// TestResult is what a test of a connection found.
type TestResult struct {
	OK bool `json:"ok"`
	// Message says what failed and what to do, or what was learned.
	Message string `json:"message"`
	// ReportedModel is the model the server says answered, which a gateway may route differently from the one asked for.
	ReportedModel string `json:"reported_model,omitempty"`
	LatencyMS     int64  `json:"latency_ms"`
	// ServerContextTokens is the context window the server runs the model with, when it says (Ollama does).
	ServerContextTokens int `json:"server_context_tokens,omitempty"`
	// Warning is set when the connection works but is set up in a way that will cause trouble.
	Warning string `json:"warning,omitempty"`
} // @name ModelTestResult

// normalise trims in and checks every field, filling the defaults an empty field means.
func normalise(in *Input) error {
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	in.Model = strings.TrimSpace(in.Model)
	in.Effort = strings.TrimSpace(in.Effort)
	switch {
	case in.Name == "":
		return invalid("name", "give the connection a name")
	case len([]rune(in.Name)) > maxNameLength:
		return invalid("name", fmt.Sprintf("use at most %d characters", maxNameLength))
	}
	switch in.Protocol {
	case ProtocolOpenAI, ProtocolAnthropic:
	default:
		return invalid("protocol", "choose openai or anthropic")
	}
	if in.BaseURL == "" && in.Protocol == ProtocolOpenAI {
		return invalid("base_url", "give the API's base URL, such as http://localhost:11434/v1 for Ollama")
	}
	if in.BaseURL != "" {
		if len(in.BaseURL) > maxURLLength {
			return invalid("base_url", "the URL is too long")
		}
		u, err := url.Parse(in.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return invalid("base_url", "use an http:// or https:// URL")
		}
		if u.User != nil {
			return invalid("base_url", "put credentials in the API key field, not in the URL")
		}
		if u.RawQuery != "" || u.Fragment != "" {
			return invalid("base_url", "leave out the query string and fragment")
		}
	}
	switch {
	case in.Model == "":
		return invalid("model", "give the model's name as the server knows it")
	case len(in.Model) > maxModelLength:
		return invalid("model", fmt.Sprintf("use at most %d characters", maxModelLength))
	}
	switch {
	case in.ContextTokens <= 0:
		return invalid("context_tokens", "give the model's context window in tokens")
	case in.ContextTokens < llm.MinContextTokens:
		return invalid("context_tokens", fmt.Sprintf("Marmot needs a context window of at least %d tokens: below that, the assistant's tools and history no longer fit", llm.MinContextTokens))
	case in.ContextTokens > maxContextTokens:
		return invalid("context_tokens", "that is larger than any model's window")
	}
	if in.MaxOutputTokens < 0 || in.MaxOutputTokens >= in.ContextTokens {
		return invalid("max_output_tokens", "leave it at 0 for the default, or give a number smaller than the context window")
	}
	if err := checkEffort(in.Protocol, in.Effort); err != nil {
		return err
	}
	for field, p := range map[string]*float64{"input_price_per_mtok": in.InputPricePerMTok, "output_price_per_mtok": in.OutputPricePerMTok} {
		if p != nil && (*p < 0 || *p > 100000) {
			return invalid(field, "give a price per million tokens of 0 or more")
		}
	}
	if in.APIKey != nil {
		k := strings.TrimSpace(*in.APIKey)
		if len(k) > maxKeyLength || strings.ContainsAny(k, "\r\n") {
			return invalid("api_key", "that does not look like an API key")
		}
		in.APIKey = &k
	}
	return nil
}

func checkEffort(p Protocol, effort string) error {
	allowed := []string{"", "low", "medium", "high"}
	if p == ProtocolAnthropic {
		allowed = append(allowed, "xhigh", "max")
	}
	for _, a := range allowed {
		if effort == a {
			return nil
		}
	}
	return invalid("effort", "choose "+strings.Join(allowed[1:], ", ")+" or leave it empty")
}

// build makes the model a connection describes, with key as its API key.
func build(c Connection, key string, maxOutput int) (llm.ChatModel, error) {
	if maxOutput == 0 {
		maxOutput = c.MaxOutputTokens
	}
	switch c.Protocol {
	case ProtocolOpenAI:
		return llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: c.BaseURL, APIKey: key, Model: c.Model, MaxOutputTokens: int64(maxOutput), Effort: c.Effort})
	case ProtocolAnthropic:
		return llm.NewAnthropicModel(llm.AnthropicConfig{APIKey: key, Model: c.Model, BaseURL: c.BaseURL, MaxOutputTokens: int64(maxOutput), Effort: c.Effort})
	default:
		return nil, fmt.Errorf("unknown protocol %q", c.Protocol)
	}
}

// testTimeout bounds a test: a local server may have to load the model first, which takes a while on a home machine.
const testTimeout = 2 * time.Minute

// testModel sends one short message to m and reports what happened, in words for the person who set the connection up.
func testModel(ctx context.Context, c Connection, m llm.ChatModel) TestResult {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	started := time.Now()
	reply, err := m.Start("You are checking that a connection works.", nil).Send(ctx, llm.Turn{Text: "Reply with the single word OK."})
	res := TestResult{LatencyMS: time.Since(started).Milliseconds()}
	if err != nil {
		res.Message = explain(c, err)
		return res
	}
	res.OK = true
	res.ReportedModel = reply.Model
	res.Message = "The model answered."
	if c.Protocol == ProtocolOpenAI {
		if cl, err := llm.DiscoverContextLength(ctx, c.BaseURL, c.Model); err == nil && cl.Tokens > 0 {
			res.ServerContextTokens = cl.Tokens
			if cl.Tokens < c.ContextTokens {
				res.Warning = fmt.Sprintf("The server runs this model with a %d-token context window, smaller than the %d set here, so long conversations will be cut off. Raise the server's context length (num_ctx in Ollama) or lower the number here.", cl.Tokens, c.ContextTokens)
			}
		}
	}
	return res
}

// explain turns a failed test into what to check.
func explain(c Connection, err error) string {
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "The model did not answer within 2 minutes. Check that the server is running and the model is loaded."
	case strings.Contains(lower, "connection refused"), strings.Contains(lower, "no such host"), strings.Contains(lower, "dial tcp"):
		where := c.BaseURL
		if where == "" {
			where = "the API"
		}
		return fmt.Sprintf("Marmot could not reach %s. Check the base URL and that the server is running and reachable from Marmot.", where)
	case strings.Contains(msg, "status 401"), strings.Contains(msg, "status 403"):
		return "The server refused the API key. Check the key and that it may use this model."
	case strings.Contains(msg, "status 404"):
		return "The server does not know this model or path. Check the model name and that the base URL ends where the API starts (often /v1). Server message: " + short(msg)
	case errors.Is(err, llm.ErrRateLimited):
		return "The server is busy or over its rate limit. Try again later."
	}
	return "The model could not be reached: " + short(msg)
}

func short(s string) string {
	s = llm.Scrub(strings.Join(strings.Fields(s), " "))
	if r := []rune(s); len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return s
}
