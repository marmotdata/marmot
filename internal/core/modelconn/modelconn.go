// Package modelconn keeps the language models an instance connects to and decides which one answers: the default for chat, the default for agents, or a model a single agent names. A connection speaks the OpenAI-compatible chat completions protocol (Ollama, vLLM, LM Studio, LiteLLM and hosted APIs that offer it) or the Anthropic Messages protocol. Its API key is stored encrypted, is never logged and is never returned. The gate (Gate) checks what is sent to a model against where the model runs and what was chosen for it.
package modelconn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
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
	// ErrNoModel is returned when nothing is connected.
	ErrNoModel = errors.New("no language model is connected")
	// ErrNoDefault is returned when several models are connected and none is chosen for the purpose.
	ErrNoDefault = errors.New("no default language model is chosen")
	// ErrNameTaken is returned when another connection has the same name.
	ErrNameTaken = errors.New("another model connection has that name")
	// ErrReadOnly is returned for a change to a connection Marmot's configuration provides.
	ErrReadOnly = errors.New("this model connection comes from Marmot's configuration and cannot be changed here")
	// ErrManaged is returned for adding, changing, deleting or trying out a connection when only Marmot's configuration may add them.
	ErrManaged = errors.New("models are managed in Marmot's configuration and cannot be added, changed or deleted here")
	// ErrNoEncryption is returned when an API key is given but the server has no encryption key to store it with.
	ErrNoEncryption = errors.New("an API key can only be stored once server.encryption_key is set")
)

// FixedDefaultError is returned for a change to a default, or to where sensitive data may go, that Marmot's configuration sets.
type FixedDefaultError struct {
	// Setting is the configuration key to change instead.
	Setting string
}

func (e *FixedDefaultError) Error() string {
	return "this is set by " + e.Setting + " in Marmot's configuration, so change it there"
}

// ValidationError says which field is wrong and why.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

func invalid(field, message string) error { return &ValidationError{Field: field, Message: message} }

// Connection is a model as the API shows it: everything but its key.
type Connection struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Protocol           Protocol `json:"protocol"`
	BaseURL            string   `json:"base_url"`
	Model              string   `json:"model"`
	ContextTokens      int      `json:"context_tokens"`
	MaxOutputTokens    int      `json:"max_output_tokens"`
	Effort             string   `json:"effort"`
	InputPricePerMTok  *float64 `json:"input_price_per_mtok,omitempty" extensions:"x-nullable"`
	OutputPricePerMTok *float64 `json:"output_price_per_mtok,omitempty" extensions:"x-nullable"`
	// CachedInputPricePerMTok is what input tokens read from the prompt cache cost. Without it they cost the input price.
	CachedInputPricePerMTok *float64          `json:"cached_input_price_per_mtok,omitempty" extensions:"x-nullable"`
	DefaultPrices           *DefaultPrices    `json:"default_prices,omitempty"`
	HasAPIKey               bool              `json:"has_api_key"`
	APIKeySource            *APIKeySource     `json:"api_key_source,omitempty"`
	WorkloadIdentity        *WorkloadIdentity `json:"workload_identity,omitempty"`
	ReadOnly                bool              `json:"read_only"`
	// Location is where the model runs, as someone declared it. It is left out when nobody has, which counts as external.
	Location Location `json:"location,omitempty" swaggertype:"string" enums:"local,private,external"`
	// PrivateData is allowed or withheld once somebody has chosen whether this model may be sent personal and confidential data and what cannot be traced, such as what tools return. It is left out when nobody has, and then the location decides. A stricter rule for the whole instance always wins.
	PrivateData PrivateData `json:"private_data,omitempty" swaggertype:"string" enums:"allowed,withheld"`
	// LocationSuggested is what the address and the model's name suggest, and LocationReason why. It is only a suggestion and decides nothing.
	LocationSuggested Location `json:"location_suggested,omitempty" swaggertype:"string" enums:"local,private,external"`
	LocationReason    string   `json:"location_reason,omitempty"`
	// LocationReasonCode is the same reason for a program, or for a translation.
	LocationReasonCode LocationReason `json:"location_reason_code,omitempty" swaggertype:"string" enums:"no_base_url,unreadable,not_your_network,hosted_behind_local,this_machine,private_network,local_name,no_domain"`
	// AgentCount is how many agents name this model. Those that follow the default are not counted.
	AgentCount int `json:"agent_count"`
	// NameConflict is set on a stored connection whose name the configuration also uses. The name then means the configuration's connection, and this one is reached by its id until it is renamed or deleted.
	NameConflict    bool       `json:"name_conflict,omitempty"`
	LastTestAt      *time.Time `json:"last_test_at,omitempty"`
	LastTestOK      *bool      `json:"last_test_ok,omitempty"`
	LastTestMessage string     `json:"last_test_message,omitempty"`
	CreatedBy       string     `json:"created_by,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`

	// keyMark changes with each key that is stored. It is the end of the encrypted key, so it says nothing of the key itself.
	keyMark string
} // @name ModelConnection

// APIKeySource is where a connection from the configuration takes its key from, never the key itself. The API shows it only to people who may manage models.
type APIKeySource struct {
	// Type is value for the configuration file itself, file or env.
	Type string `json:"type" enums:"value,file,env"`
	// Name is the file's path or the environment variable's name.
	Name string `json:"name,omitempty"`
} // @name ModelAPIKeySource

// WorkloadIdentity is what a connection signs in to Anthropic with instead of an API key, which only the configuration can set. HasAPIKey is then false. None of it is a secret, and the identity token itself is never part of it.
type WorkloadIdentity struct {
	FederationRuleID string `json:"federation_rule_id"`
	OrganizationID   string `json:"organization_id"`
	ServiceAccountID string `json:"service_account_id,omitempty"`
	WorkspaceID      string `json:"workspace_id,omitempty"`
	// IdentityTokenPath is the file the identity token is read from. The API shows it only to people who may manage models.
	IdentityTokenPath string `json:"identity_token_path,omitempty"`
} // @name ModelWorkloadIdentity

// ForViewer is c without what describes the server it runs on: where its key or identity token comes from.
func (c Connection) ForViewer() Connection {
	c.APIKeySource = nil
	if c.WorkloadIdentity != nil {
		// A copy, because every reader of the connection shares the original
		w := *c.WorkloadIdentity
		w.IdentityTokenPath = ""
		c.WorkloadIdentity = &w
	}
	return c
}

// Cost is what usage cost on this connection in US dollars. It is false unless both the input and the output price are known, since half a cost would pass for all of it.
func (c Connection) Cost(u llm.TokenUsage) (float64, bool) { return c.Prices().Cost(u) }

// suggest fills in what the connection's address and model say: where the model runs and what it costs.
func (c Connection) suggest() Connection {
	c.LocationSuggested, c.LocationReasonCode = suggestLocation(c.BaseURL, c.Model)
	c.LocationReason = locationReasons[c.LocationReasonCode]
	c.DefaultPrices = defaultPrices(c.BaseURL, c.Model, c.Location)
	return c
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
	InputPricePerMTok  *float64 `json:"input_price_per_mtok,omitempty" extensions:"x-nullable"`
	OutputPricePerMTok *float64 `json:"output_price_per_mtok,omitempty" extensions:"x-nullable"`
	// CachedInputPricePerMTok is what input tokens read from the prompt cache cost. Without it they cost the input price.
	CachedInputPricePerMTok *float64 `json:"cached_input_price_per_mtok,omitempty" extensions:"x-nullable"`
	// Location is where the model runs: local for hardware you control, private for a provider under your own contract, external for anything else. Empty means not declared, which counts as external.
	Location Location `json:"location,omitempty" swaggertype:"string" enums:"local,private,external"`
	// PrivateData says whether the model may be sent personal and confidential data and what cannot be traced: allowed or withheld, or empty to go by the location. Left out it is empty for a new connection, and a change keeps what was chosen, except that allowed ends when the base URL or protocol changes.
	PrivateData *PrivateData `json:"private_data,omitempty" extensions:"x-nullable" swaggertype:"string" enums:"allowed,withheld"`
	APIKey      *string      `json:"api_key,omitempty"`
	ClearAPIKey bool         `json:"clear_api_key,omitempty"`
} // @name ModelConnectionInput

// Defaults are the models chosen when a request names none.
type Defaults struct {
	ChatModelID  string `json:"chat_model_id"`
	TasksModelID string `json:"tasks_model_id"`
	// PlanningModelID is the model that decides on changes in an agent's run. Empty means the run's own model does.
	PlanningModelID string `json:"planning_model_id,omitempty"`
} // @name ModelDefaults

// DefaultsState is the defaults in force and where each comes from.
type DefaultsState struct {
	Defaults
	// ChatFromConfig and TasksFromConfig are set when Marmot's configuration fixes the default, so it cannot be changed here.
	ChatFromConfig  bool `json:"chat_from_config,omitempty"`
	TasksFromConfig bool `json:"tasks_from_config,omitempty"`
	// ChatRemoved and TasksRemoved are set when the chosen model is no longer connected, such as one taken out of the configuration; its id is then empty and nothing answers until another is chosen.
	ChatRemoved  bool `json:"chat_removed,omitempty"`
	TasksRemoved bool `json:"tasks_removed,omitempty"`
	// ChatInUseID and TasksInUseID are the models that answer when a request names none: the default, or without one the only model connected. Empty means nothing answers until a default is chosen.
	ChatInUseID  string `json:"chat_in_use_id,omitempty"`
	TasksInUseID string `json:"tasks_in_use_id,omitempty"`
	// PlanningFromConfig and PlanningRemoved say of the planning model what the fields above say of the others. While it is removed the run's own model decides on changes.
	PlanningFromConfig bool `json:"planning_from_config,omitempty"`
	PlanningRemoved    bool `json:"planning_removed,omitempty"`
} // @name ModelDefaultsState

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
	// ServerContextTokens is the context window the server runs the model with, when it says (Ollama and llama.cpp do).
	ServerContextTokens int `json:"server_context_tokens,omitempty"`
	// Service is the program that said it, Ollama or llama.cpp, so that a form can tell how to raise it. It is empty when the model supports no more.
	Service string `json:"service,omitempty"`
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
		if llm.RefusedHost(u.Hostname()) {
			return invalid("base_url", "this is a link-local or cloud metadata address, which Marmot does not connect to; use the address of the server the model runs on, such as localhost or one on your network")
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
	for field, p := range map[string]*float64{"input_price_per_mtok": in.InputPricePerMTok, "output_price_per_mtok": in.OutputPricePerMTok, "cached_input_price_per_mtok": in.CachedInputPricePerMTok} {
		if p != nil && (*p < 0 || *p > 100000) {
			return invalid(field, "give a price per million tokens of 0 or more")
		}
	}
	switch in.Location = Location(strings.TrimSpace(string(in.Location))); in.Location {
	case "", LocationLocal, LocationPrivate, LocationExternal:
	default:
		return invalid("location", "choose local, private or external, or leave it empty")
	}
	if in.PrivateData != nil {
		p := PrivateData(strings.TrimSpace(string(*in.PrivateData)))
		if p != "" && p != PrivateDataAllowed && p != PrivateDataWithheld {
			return invalid("private_data", "choose allowed or withheld, or leave it empty")
		}
		in.PrivateData = &p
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

// build makes the model a connection describes, with key as its API key unless it signs in with a workload identity.
func build(c Connection, key string, maxOutput int) (llm.ChatModel, error) {
	if maxOutput == 0 {
		maxOutput = c.MaxOutputTokens
	}
	switch c.Protocol {
	case ProtocolOpenAI:
		return llm.NewOpenAIModel(llm.OpenAIConfig{BaseURL: c.BaseURL, APIKey: key, Model: c.Model, MaxOutputTokens: int64(maxOutput), Effort: c.Effort, Connection: c.ID + c.keyMark})
	case ProtocolAnthropic:
		cfg := llm.AnthropicConfig{APIKey: key, Model: c.Model, BaseURL: c.BaseURL, MaxOutputTokens: int64(maxOutput), Effort: c.Effort}
		if w := c.WorkloadIdentity; w != nil {
			cfg.Federation = llm.FederationConfig{IdentityTokenFile: w.IdentityTokenPath, RuleID: w.FederationRuleID, OrganizationID: w.OrganizationID, ServiceAccountID: w.ServiceAccountID, WorkspaceID: w.WorkspaceID}
		}
		return llm.NewAnthropicModel(cfg)
	default:
		return nil, fmt.Errorf("unknown protocol %q", c.Protocol)
	}
}

// testTimeout bounds a test: a local server may have to load the model first, which takes a while on a home machine.
const testTimeout = 2 * time.Minute

// What a test sends. Nothing else is ever in it, so it may go to any model.
const (
	testSystem   = "You are checking that a connection works."
	testQuestion = "Reply with the single word OK."
)

// testModel sends one short message to a model through the gate and reports what happened, in words for the person who set the connection up. by is who asked for it, and current reads the connection as it is now.
func (s *Service) testModel(ctx context.Context, on *Resolved, by string, current func(context.Context, string) (*Connection, error)) TestResult {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	c := on.Connection
	own := sensitivity.Origin{Kind: sensitivity.Marmot}
	started := time.Now()
	var reply *llm.Reply
	n, err := s.open(ctx, Opening{Use: UseTest, Subject: Subject{UserID: by}, System: []Piece{{Text: testSystem, From: own}}}, PurposeChat, on, current)
	if err == nil {
		defer n.Close(ctx)
		reply, err = n.Send(ctx, Turn{Text: []Piece{{Text: testQuestion, From: own}}}, nil)
	}
	res := TestResult{LatencyMS: time.Since(started).Milliseconds()}
	if err != nil {
		res.Message = Explain(c, err, true)
		return res
	}
	if reply.Model == "" && reply.Text == "" {
		res.Message = Explain(c, llm.ErrNotAModelAPI, true)
		return res
	}
	res.OK = true
	res.ReportedModel = reply.Model
	res.Message = "The model answered."
	if c.BaseURL != "" {
		served, warning, unchecked := llm.ContextNote(ctx, c.BaseURL, llm.KeyFor(on.Model, c.BaseURL), c.Model, c.ContextTokens)
		res.ServerContextTokens, res.Service, res.Warning = served.Tokens, served.Service, warning
		if unchecked != "" {
			res.Message += " " + unchecked
		}
	}
	return res
}

// Explain is why a call to c's model failed and what to check, in one or two sentences for a person: the words of a connection's test, for chat and agents to use too. Only someone who manages the instance's models is told the address, what the server said and what to change. Anyone else gets the reason alone and is told to ask an administrator, so pass manages as false for text that others may read too.
func Explain(c Connection, err error, manages bool) string {
	if !manages {
		return explainPlainly(err)
	}
	lower := strings.ToLower(err.Error())
	where := c.BaseURL
	if where == "" {
		where = "the API"
	}
	var redirect *llm.RedirectError
	var signIn *llm.FederationError
	switch {
	case errors.As(err, &signIn):
		return explainSignIn(signIn)
	case errors.Is(err, llm.ErrNotThisMachine):
		return "Marmot does not connect to host.docker.internal, because it leads to a public address and not to the machine Marmot's container runs on. Use the address of the server the model runs on."
	case errors.Is(err, llm.ErrRefusedAddress):
		return fmt.Sprintf("Marmot does not connect to %s, because it leads to a link-local or cloud metadata address. Use the address of the server the model runs on, such as localhost or one on your network.", where)
	case errors.As(err, &redirect) && c.WorkloadIdentity != nil:
		return fmt.Sprintf("Anthropic's API redirects to %s, which Marmot does not follow. Check what stands between Marmot and api.anthropic.com, such as a proxy.", short(redirect.To))
	case errors.As(err, &redirect):
		return fmt.Sprintf("The server at %s redirects to %s, which Marmot does not follow so that the API key stays with the server it was given for. If the model is served there, use that address.", where, short(redirect.To))
	case errors.Is(err, context.DeadlineExceeded):
		return "The model did not answer in time. Check that the server is running and the model is loaded."
	case strings.Contains(lower, "connection refused"), strings.Contains(lower, "no such host"), strings.Contains(lower, "dial tcp"):
		return fmt.Sprintf("Marmot could not reach %s. Check the address and that the server is running and reachable from Marmot.", where)
	case errors.Is(err, llm.ErrRateLimited):
		return "The server is busy or over its rate limit. Try again later."
	case errors.Is(err, llm.ErrNotAModelAPI):
		return fmt.Sprintf("Something answered at %s, but not as a model's API does. Check the address and the protocol.", where)
	}
	var status *llm.StatusError
	if !errors.As(err, &status) {
		return "The model could not be reached: " + short(err.Error())
	}
	if c.WorkloadIdentity != nil {
		switch status.StatusCode {
		case http.StatusUnauthorized:
			return "Anthropic no longer accepts the access token it gave Marmot's workload identity. Test again in a few minutes. If it goes on, check the federation rule and its service account in the Claude Console."
		case http.StatusForbidden:
			return "Anthropic does not let Marmot's workload identity use this model. In the Claude Console, check that the federation rule's scope is workspace:inference or workspace:developer and that its workspace may use the model."
		}
	}
	switch status.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		if !c.HasAPIKey {
			return "The server refused the request, and no API key is set. Enter an API key for this server."
		}
		if lacking := missingRights(status.Message); lacking != "" {
			return lacking
		}
		return "The server refused the API key. Check the key and that it may use this model."
	case http.StatusNotFound:
		return "The server does not know this model or path. " + checkPath(c) + " Server message: " + short(status.Message)
	}
	return fmt.Sprintf("The server answered with an error (status %d). Server message: %s", status.StatusCode, short(status.Message))
}

// explainSignIn is why a sign-in with a workload identity failed, for someone who manages models. Anthropic answers every refusal with the same words and gives the reason only in the Claude Console.
func explainSignIn(err *llm.FederationError) string {
	switch code := err.StatusCode; {
	case err.File != "":
		return "Marmot could not sign in with its workload identity: the file named by identity_token_path " + err.File + "."
	case code == http.StatusOK:
		return "Something answered in place of Anthropic when Marmot signed in with its workload identity. Check what stands between Marmot and api.anthropic.com, such as a proxy."
	case code >= 300 && code < 400:
		return "Anthropic's sign-in address answered with a redirect, which Marmot does not follow so that the identity token goes to Anthropic only. Check what stands between Marmot and api.anthropic.com, such as a proxy."
	case code == http.StatusBadRequest:
		return "Anthropic could not read the workload identity's settings. Check federation_rule_id, organization_id, service_account_id and workspace_id in Marmot's configuration."
	case code == http.StatusTooManyRequests, code >= 500:
		return fmt.Sprintf("Anthropic could not check Marmot's workload identity just now (status %d). Try again later.", code)
	}
	return fmt.Sprintf("Anthropic refused Marmot's workload identity (status %d). The history on the Workload identity page of the Claude Console says why. If it says jti_reused, the identity token was used before, such as before a restart: wait until the file holds a new one.", err.StatusCode)
}

var missingScopes = regexp.MustCompile(`(?i)missing scopes: ?([a-z0-9._]+(?:, ?[a-z0-9._]+)*)`)

// missingRights is what to change about an OpenAI key that was made for some requests only, in the words of OpenAI's settings, or empty when message does not say that the key lacks rights.
func missingRights(message string) string {
	found := missingScopes.FindStringSubmatch(message)
	if found == nil {
		return ""
	}
	scopes := strings.TrimRight(found[1], ".")
	var tick []string
	if strings.Contains(scopes, "model.request") {
		tick = append(tick, "Model capabilities to Request")
	}
	if strings.Contains(scopes, "api.responses") {
		tick = append(tick, "Responses (/v1/responses) to Write")
	}
	if tick == nil {
		tick = append(tick, "what is missing")
	}
	return fmt.Sprintf("The API key lacks a right that Marmot needs (%s). In OpenAI's settings, open the project's API Keys, edit this key and set %s under Permissions, or choose All.", short(scopes), strings.Join(tick, " and "))
}

// explainPlainly is Explain for someone who may not see the model's settings: nothing in it comes from the connection or from what the server said.
func explainPlainly(err error) string {
	const ask = " Ask an administrator to check the model in Settings."
	var redirect *llm.RedirectError
	var status *llm.StatusError
	var signIn *llm.FederationError
	switch {
	case errors.As(err, &signIn):
		return "Marmot could not sign in to the model's provider." + ask
	case errors.Is(err, llm.ErrRateLimited):
		return "The model is busy or over its rate limit. Try again later."
	case errors.Is(err, llm.ErrRefusedAddress), errors.As(err, &redirect):
		return "Marmot does not connect to the address the model is set up with." + ask
	case errors.Is(err, context.DeadlineExceeded):
		return "The model did not answer in time." + ask
	case errors.Is(err, llm.ErrNotAModelAPI):
		return "Something answered at the model's address, but not as a model's API does." + ask
	case !errors.As(err, &status):
		return "Marmot could not reach the model." + ask
	case status.StatusCode == http.StatusUnauthorized, status.StatusCode == http.StatusForbidden:
		return "The model's server refused Marmot's request." + ask
	case status.StatusCode == http.StatusNotFound:
		return "The model's server does not know the model Marmot asked for." + ask
	}
	return fmt.Sprintf("The model's server answered with an error (status %d).", status.StatusCode) + ask
}

// checkPath is what to look at when the server knows no such model or path. An OpenAI-compatible base URL usually ends in /v1, and an Anthropic-compatible one never does, because the client adds it.
func checkPath(c Connection) string {
	switch {
	case c.Protocol != ProtocolAnthropic:
		return "Check the model name and that the address ends where the API starts (often /v1)."
	case c.BaseURL == "":
		return "Check the model name."
	case strings.HasSuffix(c.BaseURL, "/v1"):
		return "Remove /v1 from the end of the address, because Marmot adds it."
	}
	return "Check the model name and the address, which leaves out /v1/messages because Marmot adds it."
}

func short(s string) string {
	s = llm.Scrub(strings.Join(strings.Fields(s), " "))
	if r := []rune(s); len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return s
}
