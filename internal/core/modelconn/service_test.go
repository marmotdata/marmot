package modelconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func newService(t *testing.T, withKey bool) *Service {
	t.Helper()
	db := pgtest.TempDB(t)
	var enc *crypto.Encryptor
	if withKey {
		key, err := crypto.GenerateKey()
		require.NoError(t, err)
		enc, err = crypto.NewEncryptor(key)
		require.NoError(t, err)
	}
	return NewService(db, settings.NewPostgresStore(db), enc)
}

func str(s string) *string { return &s }

func ollamaInput(name string) Input {
	return Input{Name: name, Protocol: ProtocolOpenAI, BaseURL: "http://localhost:11434/v1/", Model: "gpt-oss:20b", ContextTokens: 32768}
}

func TestInputIsChecked(t *testing.T) {
	ok := ollamaInput("Local")
	cases := map[string]func(in *Input){
		"no name":             func(in *Input) { in.Name = " " },
		"long name":           func(in *Input) { in.Name = strings.Repeat("n", 101) },
		"unknown protocol":    func(in *Input) { in.Protocol = "gemini" },
		"openai without url":  func(in *Input) { in.BaseURL = "" },
		"not http":            func(in *Input) { in.BaseURL = "ftp://models.example.com" },
		"credentials in url":  func(in *Input) { in.BaseURL = "https://user:secret@models.example.com/v1" },
		"query in url":        func(in *Input) { in.BaseURL = "https://models.example.com/v1?key=secret" },
		"metadata address":    func(in *Input) { in.BaseURL = "http://169.254.169.254/v1" },
		"link-local address":  func(in *Input) { in.BaseURL = "http://[fe80::1]:11434/v1" },
		"no model":            func(in *Input) { in.Model = "" },
		"no context":          func(in *Input) { in.ContextTokens = 0 },
		"context below 32k":   func(in *Input) { in.ContextTokens = 16384 },
		"output over context": func(in *Input) { in.MaxOutputTokens = 40000 },
		"max effort openai":   func(in *Input) { in.Effort = "max" },
		"negative price":      func(in *Input) { p := -1.0; in.InputPricePerMTok = &p },
		"key with newline":    func(in *Input) { in.APIKey = str("sk-abc\nX-Evil: 1") },
	}
	for name, mutate := range cases {
		in := ok
		mutate(&in)
		err := normalise(&in)
		var verr *ValidationError
		assert.ErrorAs(t, err, &verr, name)
	}

	in := ok
	require.NoError(t, normalise(&in))
	assert.Equal(t, "http://localhost:11434/v1", in.BaseURL, "a trailing slash is trimmed")

	for _, u := range []string{"http://127.0.0.1:11434/v1", "http://[::1]:11434/v1", "http://192.168.1.20:11434/v1", "http://10.0.0.5/v1", "http://host.docker.internal:11434/v1"} {
		in := ok
		in.BaseURL = u
		assert.NoError(t, normalise(&in), "a model on this machine or its network: %s", u)
	}

	anthropic := Input{Name: "Claude", Protocol: ProtocolAnthropic, Model: "claude-haiku-5-5", ContextTokens: 200000, Effort: "max"}
	assert.NoError(t, normalise(&anthropic), "an Anthropic connection may use the public API and max effort")
}

func TestCreateListGetAndKeyStaysPrivate(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	price := 0.25
	in := Input{Name: "Claude", Protocol: ProtocolAnthropic, Model: "claude-haiku-5-5", ContextTokens: 200000, InputPricePerMTok: &price, APIKey: str("sk-ant-test-123")}
	c, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	assert.True(t, c.HasAPIKey)
	assert.Equal(t, 0.25, *c.InputPricePerMTok)
	assert.Nil(t, c.OutputPricePerMTok)

	raw, err := json.Marshal(c)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "sk-ant-test-123")

	var stored string
	require.NoError(t, s.db.QueryRow(ctx, `SELECT api_key_encrypted FROM model_connections WHERE id = $1`, c.ID).Scan(&stored))
	assert.NotContains(t, stored, "sk-ant-test-123", "the key is stored encrypted")
	key, err := s.key(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, "sk-ant-test-123", key)

	_, err = s.Create(ctx, ollamaInput("claude"), "admin")
	assert.ErrorIs(t, err, ErrNameTaken, "names are unique ignoring case")

	_, err = s.Create(ctx, ollamaInput("Local"), "admin")
	require.NoError(t, err)
	all, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, "Claude", all[0].Name)
	assert.False(t, all[1].HasAPIKey)

	_, err = s.Get(ctx, "not-a-uuid")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestAKeyNeedsTheEncryptionKey(t *testing.T) {
	s := newService(t, false)
	ctx := context.Background()
	in := ollamaInput("Hosted")
	in.APIKey = str("sk-123")
	_, err := s.Create(ctx, in, "admin")
	assert.ErrorIs(t, err, ErrNoEncryption)

	_, err = s.Create(ctx, ollamaInput("Local"), "admin")
	assert.NoError(t, err, "a connection without a key needs no encryption key")
}

func TestUpdateKeepsReplacesOrClearsTheKey(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	in := ollamaInput("Hosted")
	in.BaseURL = "https://models.example.com/v1"
	in.APIKey = str("sk-first")
	c, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)

	keep := in
	keep.APIKey = nil
	keep.Model = "gpt-oss:120b"
	c, err = s.Update(ctx, c.ID, keep)
	require.NoError(t, err)
	assert.True(t, c.HasAPIKey)
	assert.Equal(t, "gpt-oss:120b", c.Model)
	key, _ := s.key(ctx, c.ID)
	assert.Equal(t, "sk-first", key)

	moved := keep
	moved.BaseURL = "https://elsewhere.example.com/v1"
	_, err = s.Update(ctx, c.ID, moved)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr, "a key is never sent to a new address without being given again")
	assert.Equal(t, "api_key", verr.Field)

	moved.APIKey = str("sk-second")
	c, err = s.Update(ctx, c.ID, moved)
	require.NoError(t, err)
	key, _ = s.key(ctx, c.ID)
	assert.Equal(t, "sk-second", key)

	clear := moved
	clear.APIKey = nil
	clear.ClearAPIKey = true
	c, err = s.Update(ctx, c.ID, clear)
	require.NoError(t, err)
	assert.False(t, c.HasAPIKey)

	_, err = s.Update(ctx, "00000000-0000-0000-0000-000000000000", clear)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestDefaultsAndResolve(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()

	_, err := s.Resolve(ctx, PurposeChat, "")
	assert.ErrorIs(t, err, ErrNoModel)

	local, err := s.Create(ctx, ollamaInput("Local"), "admin")
	require.NoError(t, err)
	r, err := s.Resolve(ctx, PurposeTasks, "")
	require.NoError(t, err, "with one connection and no default, that connection answers")
	assert.Equal(t, local.ID, r.Connection.ID)
	assert.Equal(t, "gpt-oss:20b", r.Model.Name())

	claude, err := s.Create(ctx, Input{Name: "Claude", Protocol: ProtocolAnthropic, Model: "claude-haiku-5-5", ContextTokens: 200000, APIKey: str("sk-ant")}, "admin")
	require.NoError(t, err)
	r, err = s.Resolve(ctx, PurposeChat, "")
	require.NoError(t, err)
	assert.Equal(t, local.ID, r.Connection.ID, "adding a model does not change or stop the one that answers")
	_, err = s.SetDefaults(ctx, Defaults{}, "")
	require.NoError(t, err)
	_, err = s.Resolve(ctx, PurposeChat, "")
	assert.ErrorIs(t, err, ErrNoDefault, "with several connections and no default nothing is guessed")

	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: claude.ID, TasksModelID: "00000000-0000-0000-0000-000000000000"}, "")
	assert.Error(t, err)
	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: claude.ID, TasksModelID: local.ID}, "")
	require.NoError(t, err)

	r, err = s.Resolve(ctx, PurposeChat, "")
	require.NoError(t, err)
	assert.Equal(t, "Claude", r.Connection.Name)
	r, err = s.Resolve(ctx, PurposeTasks, "")
	require.NoError(t, err)
	assert.Equal(t, "Local", r.Connection.Name)
	r, err = s.Resolve(ctx, PurposeTasks, claude.ID)
	require.NoError(t, err, "a task may override its model")
	assert.Equal(t, "Claude", r.Connection.Name)

	require.NoError(t, s.Delete(ctx, claude.ID, ""))
	d, err := s.Defaults(ctx)
	require.NoError(t, err)
	assert.Equal(t, Defaults{TasksModelID: local.ID}, d, "deleting a default clears it")
	assert.ErrorIs(t, s.Delete(ctx, claude.ID, ""), ErrNotFound)
}

func TestProvidedConnectionsAreListedAndReadOnly(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	assert.Error(t, s.AddProvided(Provided{Connection: Connection{ID: "00000000-0000-0000-0000-000000000000"}, Build: func(Purpose) (llm.ChatModel, error) { return nil, nil }}))

	var purposes []Purpose
	var mu sync.Mutex
	require.NoError(t, s.AddProvided(Provided{
		Connection: Connection{ID: "config:gateway", Name: "Gateway", Protocol: ProtocolAnthropic, Model: "claude", ContextTokens: 200000},
		Build: func(p Purpose) (llm.ChatModel, error) {
			mu.Lock()
			purposes = append(purposes, p)
			mu.Unlock()
			return &llmtest.Scripted{}, nil
		},
	}))
	all, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.True(t, all[0].ReadOnly)

	r, err := s.Resolve(ctx, PurposeTasks, "")
	require.NoError(t, err)
	assert.Equal(t, "Gateway", r.Connection.Name)
	assert.Equal(t, []Purpose{PurposeTasks}, purposes, "the provider learns what the model is for")

	_, err = s.Update(ctx, "config:gateway", ollamaInput("x"))
	assert.ErrorIs(t, err, ErrReadOnly)
	assert.ErrorIs(t, s.Delete(ctx, "config:gateway", "admin"), ErrReadOnly)
}

func TestTestRecordsTheResultAndSaysWhatToFix(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()

	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			auth = r.Header.Get("Authorization")
			_, _ = io.ReadAll(r.Body)
			_, _ = io.WriteString(w, `{"model":"gpt-oss:20b","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)
		case "/api/show":
			_, _ = io.WriteString(w, `{"parameters":"num_ctx 8192","model_info":{"gptoss.context_length":131072}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	in := ollamaInput("Local")
	in.BaseURL = srv.URL + "/v1"
	in.APIKey = str("sk-local")
	c, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)

	res, err := s.Test(ctx, c.ID, "")
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.Equal(t, "gpt-oss:20b", res.ReportedModel)
	assert.Equal(t, 8192, res.ServerContextTokens)
	assert.Equal(t, "Ollama", res.Service)
	assert.Contains(t, res.Warning, "8192-token context window")
	assert.Equal(t, "Bearer sk-local", auth, "the stored key is used")

	got, err := s.Get(ctx, c.ID)
	require.NoError(t, err)
	require.NotNil(t, got.LastTestOK)
	assert.True(t, *got.LastTestOK)
	assert.Contains(t, got.LastTestMessage, "The model answered.")

	unsaved := in
	unsaved.APIKey = nil
	unsaved.Model = "missing"
	res, err = s.TestInput(ctx, unsaved, c.ID, "")
	require.NoError(t, err)
	assert.True(t, res.OK, "the fake answers any model")

	srv.Close()
	res, err = s.Test(ctx, c.ID, "")
	require.NoError(t, err)
	assert.False(t, res.OK)
	assert.Contains(t, res.Message, "could not reach")
	assert.NotContains(t, res.Message, "sk-local")
}

func TestCostAndContextCheck(t *testing.T) {
	in, out := 3.0, 15.0
	c := Connection{Name: "Claude", ContextTokens: 32768, InputPricePerMTok: &in, OutputPricePerMTok: &out}
	cost, ok := c.Cost(llm.TokenUsage{Input: 1_000_000, Output: 100_000})
	assert.True(t, ok)
	assert.InDelta(t, 4.5, cost, 1e-9)
	cached, ok := c.Cost(llm.TokenUsage{Input: 1_000_000, Output: 100_000, CacheRead: 600_000})
	assert.True(t, ok)
	assert.InDelta(t, cost, cached, 1e-9, "tokens read from the cache are part of the input and are priced once")
	free := 0.0
	cost, ok = Connection{InputPricePerMTok: &free, OutputPricePerMTok: &free}.Cost(llm.TokenUsage{Input: 5, Output: 5})
	assert.True(t, ok, "a price of 0 is a price")
	assert.Zero(t, cost)
	for _, c := range []Connection{{}, {InputPricePerMTok: &in}, {OutputPricePerMTok: &out}} {
		_, ok = c.Cost(llm.TokenUsage{Input: 5, Output: 5})
		assert.False(t, ok)
	}

	// 1M input of which 400k were written to the cache and 500k read from it: 100k + 500k at 3, 400k at 3.75
	cost, ok = c.Cost(llm.TokenUsage{Input: 1_000_000, CacheWrite: 400_000, CacheRead: 500_000})
	assert.True(t, ok)
	assert.InDelta(t, 3.3, cost, 1e-9)

	assert.NoError(t, CheckContext(c, 20000))
	err := CheckContext(c, 30000)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "32768-token context window")
}

func TestAFailedTestSaysWhichAddressToUse(t *testing.T) {
	c := Connection{BaseURL: "http://models.example.com/v1"}
	assert.Contains(t, Explain(c, fmt.Errorf("chat completions api: dial tcp: %w", llm.ErrRefusedAddress), true), "Marmot does not connect to http://models.example.com/v1, because it leads to a link-local or cloud metadata address")
	assert.Contains(t, Explain(c, fmt.Errorf("messages api: %w", &llm.RedirectError{To: "https://other.example.com"}), true), "redirects to https://other.example.com, which Marmot does not follow")
}

// Each failure a person can cause while setting a model up says what to change, and an API key the server repeats is never shown or kept.
func TestAFailedTestSaysWhatIsWrong(t *testing.T) {
	const key = "sk-secret-0123456789"
	for name, tc := range map[string]struct {
		protocol Protocol
		path     string
		key      string
		status   int
		body     string
		want     string
	}{
		"key refused":              {ProtocolAnthropic, "", key, 401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, "The server refused the API key."},
		"no key given":             {ProtocolAnthropic, "", "", 401, `{"type":"error","error":{"type":"authentication_error","message":"x-api-key header is required"}}`, "no API key is set"},
		"anthropic model":          {ProtocolAnthropic, "", key, 404, `{"type":"error","error":{"type":"not_found_error","message":"model: claude-none"},"request_id":"req_1"}`, "Check the model name and the address, which leaves out /v1/messages because Marmot adds it. Server message: model: claude-none"},
		"anthropic with v1":        {ProtocolAnthropic, "/v1", key, 404, `{"type":"error","error":{"type":"not_found_error","message":"Not found"}}`, "Remove /v1 from the end of the address"},
		"openai model":             {ProtocolOpenAI, "/v1", key, 404, `{"error":{"message":"model not found"}}`, "ends where the API starts (often /v1). Server message: model not found"},
		"anthropic repeats key":    {ProtocolAnthropic, "", key, 400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad key ` + key + `"}}`, "The server answered with an error (status 400). Server message: bad key [redacted]"},
		"openai key for less":      {ProtocolOpenAI, "/v1", key, 401, `{"error":{"message":"You have insufficient permissions for this operation. Missing scopes: api.responses.write. Check that you have the correct role in your organization."}}`, "(api.responses.write). In OpenAI's settings, open the project's API Keys, edit this key and set Responses (/v1/responses) to Write under Permissions, or choose All."},
		"openai key for less, two": {ProtocolOpenAI, "/v1", key, 403, `{"error":{"message":"Missing scopes: model.request, api.responses.write"}}`, "set Model capabilities to Request and Responses (/v1/responses) to Write under"},
		"openai repeats key":       {ProtocolOpenAI, "/v1", key, 400, `{"error":"bad key ` + key + `"}`, "The server answered with an error (status 400). Server message: bad key [redacted]"},
		"anthropic web page":       {ProtocolAnthropic, "", key, 200, `<!doctype html><p>Hello</p>`, "but not as a model's API does"},
		"openai web page":          {ProtocolOpenAI, "", key, 200, `<!doctype html><p>Hello</p>`, "but not as a model's API does"},
		"anthropic other API":      {ProtocolAnthropic, "", key, 200, `{"status":"ok"}`, "but not as a model's API does"},
		"openai other API":         {ProtocolOpenAI, "", key, 200, `{"status":"ok"}`, "but not as a model's API does"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if strings.HasPrefix(tc.body, "{") {
					w.Header().Set("Content-Type", "application/json")
				} else {
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := Connection{Protocol: tc.protocol, BaseURL: srv.URL + tc.path, Model: "m", ContextTokens: 32768, HasAPIKey: tc.key != ""}
			m, err := build(c, tc.key, testOutputTokens)
			require.NoError(t, err)
			res := NewService(nil, &memorySettings{}, nil).testModel(context.Background(), &Resolved{Model: m, Connection: c}, "", func(context.Context, string) (*Connection, error) { return &c, nil })
			assert.False(t, res.OK)
			assert.Contains(t, res.Message, tc.want)
			assert.NotContains(t, res.Message, key)

			_, err = m.Start("", nil).Send(t.Context(), llm.Turn{Text: "hi"})
			if err == nil {
				// The test itself tells this one from an answer
				err = llm.ErrNotAModelAPI
			}
			plain := Explain(c, err, false)
			assert.Contains(t, plain, "Ask an administrator")
			for _, theirs := range []string{srv.URL, key, "base URL", "Check the address", "that the address ends", "end of the address", "name and the address", "API key", "Server message"} {
				assert.NotContains(t, plain, theirs)
			}
		})
	}
}

// What someone who may not see the model's settings reads never names its address, whatever went wrong.
func TestExplainKeepsTheConnectionFromOthers(t *testing.T) {
	c := Connection{BaseURL: "http://192.0.2.7:11434/v1"}
	for name, err := range map[string]error{
		"refused address": fmt.Errorf("dial tcp: %w", llm.ErrRefusedAddress),
		"redirect":        &llm.RedirectError{To: "https://other.example.com"},
		"timeout":         context.DeadlineExceeded,
		"unreachable":     errors.New("Post \"http://192.0.2.7:11434/v1/chat/completions\": dial tcp 192.0.2.7:11434: connect: connection refused"),
		"busy":            &llm.RateLimitError{StatusCode: 429, Err: errors.New("429 from http://192.0.2.7:11434/v1")},
	} {
		plain := Explain(c, err, false)
		assert.NotRegexp(t, `192\.0\.2\.7|example\.com|http`, plain, name)
		assert.NotEmpty(t, plain, name)
	}
}

// The cost of a call follows the usage each API documents, with every input token counted once and those written to the cache at the higher price.
func TestCostOfDocumentedUsage(t *testing.T) {
	for name, tc := range map[string]struct {
		protocol Protocol
		body     string
		want     llm.TokenUsage
		cost     float64
	}{
		// The usage in Anthropic's prompt caching guide, with all of its writes in the 5-minute cache, the only one Marmot asks for. Its input_tokens leaves out what the cache read and wrote. 2048 + 1800 at 4, 248 at 5, 503 at 20.
		"anthropic": {
			protocol: ProtocolAnthropic,
			body:     `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-6","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":2048,"cache_read_input_tokens":1800,"cache_creation_input_tokens":248,"output_tokens":503,"cache_creation":{"ephemeral_5m_input_tokens":248,"ephemeral_1h_input_tokens":0}}}`,
			want:     llm.TokenUsage{Input: 4096, Output: 503, CacheRead: 1800, CacheWrite: 248},
			cost:     (3848*4 + 248*5 + 503*20) / 1e6,
		},
		// The counts in OpenAI's prompt caching guide under the names chat completions gives them. Its prompt_tokens already includes both. 1000 + 4000 at 4, 7000 at 5, 100 at 20.
		"openai": {
			protocol: ProtocolOpenAI,
			body:     `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-5.6","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12000,"completion_tokens":100,"total_tokens":12100,"prompt_tokens_details":{"cached_tokens":4000,"cache_write_tokens":7000,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":64,"audio_tokens":0}}}`,
			want:     llm.TokenUsage{Input: 12000, Output: 100, CacheRead: 4000, CacheWrite: 7000},
			cost:     (5000*4 + 7000*5 + 100*20) / 1e6,
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			in, out := 4.0, 20.0
			c := Connection{Protocol: tc.protocol, BaseURL: srv.URL, Model: "m", InputPricePerMTok: &in, OutputPricePerMTok: &out}
			m, err := build(c, "sk-test", 0)
			require.NoError(t, err)
			reply, err := m.Start("s", nil).Send(context.Background(), llm.Turn{Text: "hi"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, reply.Usage)
			cost, ok := c.Cost(reply.Usage)
			assert.True(t, ok)
			assert.InDelta(t, tc.cost, cost, 1e-12)
		})
	}
}

// A test compares the size entered with the one the server runs the model at, and says so when it cannot.
func TestTestChecksTheServersContextWindow(t *testing.T) {
	s := newService(t, true)
	ps := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/chat/completions":
			_, _ = io.WriteString(w, `{"model":"local","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)
		case r.URL.Path == "/api/ps" && ps != "":
			_, _ = io.WriteString(w, ps)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	in := ollamaInput("Window")
	in.BaseURL, in.Model = srv.URL+"/v1", "granite:3b"

	res, err := s.TestInput(context.Background(), in, "", "")
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.Empty(t, res.Warning, "not knowing is no fault of the connection")
	assert.Contains(t, res.Message, "could not check")

	ps = `{"models":[{"name":"granite:3b","model":"granite:3b","context_length":4096}]}`
	res, err = s.TestInput(context.Background(), in, "", "")
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.Equal(t, 4096, res.ServerContextTokens)
	assert.Contains(t, res.Warning, "4096-token context window")
	assert.Equal(t, "The model answered.", res.Message)
}
