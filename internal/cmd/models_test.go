package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fakeModelKey = "sk-not-a-real-key-51cc"

type modelRequest struct {
	method, path string
	body         map[string]any
}

// modelServer answers the models API with one stored and one configured model and records what it is sent.
type modelServer struct {
	requests []modelRequest
	testOK   bool
	models   []any
	usage    any
	rule     map[string]any
}

func newModelServer(t *testing.T) *modelServer {
	t.Helper()
	s := &modelServer{testOK: true}
	stored := map[string]any{"id": "11111111-1111-1111-1111-111111111111", "name": "Hosted", "protocol": "openai", "base_url": "https://models.example.com/v1", "model": "gpt-oss:120b", "context_tokens": 131072, "input_price_per_mtok": 0, "has_api_key": true, "last_test_at": "2026-12-01T10:00:00Z", "last_test_ok": true}
	configured := map[string]any{"id": "config:local-gpu", "name": "Local GPU", "protocol": "openai", "base_url": "http://localhost:11434/v1", "model": "gpt-oss:20b", "context_tokens": 32768, "read_only": true, "has_api_key": true, "api_key_source": map[string]any{"type": "env", "name": "LOCAL_MODEL_KEY"}}
	s.models = []any{configured, stored}
	s.usage = map[string]any{"month": "2026-12", "total": map[string]any{"calls": 0}, "connections": []any{}, "uses": []any{}, "agents": []any{}}
	s.rule = map[string]any{"allowed": "local_private", "untraced": "sensitive", "continue_on": "", "chosen": false}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := modelRequest{method: r.Method, path: strings.TrimPrefix(r.URL.Path, "/api/v1")}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &req.body)
		s.requests = append(s.requests, req)
		status, answer := http.StatusOK, any(nil)
		switch {
		case req.method == http.MethodGet && req.path == "/models":
			answer = map[string]any{"models": s.models}
		case req.path == "/models/suggest-location":
			answer = map[string]any{"location_suggested": "local", "location_reason": "the address is this machine", "location_reason_code": "this_machine"}
		case req.path == "/models/usage":
			answer = s.usage
			if s.usage == nil {
				status, answer = http.StatusInternalServerError, map[string]any{"error": "Failed"}
			}
		case req.path == "/models/sensitive-data":
			answer = s.rule
			if req.method == http.MethodPut {
				answer = req.body
			}
		case strings.HasSuffix(req.path, "/test"):
			answer = map[string]any{"ok": s.testOK, "message": "The server refused the API key.", "latency_ms": 12}
			if s.testOK {
				answer = map[string]any{"ok": true, "message": "The model answered.", "latency_ms": 12, "warning": "The window is small."}
			}
		case req.path == "/models/defaults":
			answer = map[string]any{"chat_model_id": "config:local-gpu", "chat_from_config": true, "chat_in_use_id": "config:local-gpu", "tasks_model_id": "", "tasks_removed": true}
			if req.method == http.MethodPut {
				answer = req.body
			}
		case req.method == http.MethodPost:
			status, answer = http.StatusCreated, stored
		case req.method == http.MethodDelete:
			status = http.StatusNoContent
		default:
			answer = stored
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if answer != nil {
			_ = json.NewEncoder(w).Encode(answer)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	previous := viper.GetString("host")
	viper.Set("host", srv.URL)
	viper.Set("api_key", "test")
	t.Cleanup(func() { viper.Set("host", previous); viper.Set("api_key", "") })
	return s
}

func (s *modelServer) sent(method, path string) *modelRequest {
	for i := range s.requests {
		if s.requests[i].method == method && s.requests[i].path == path {
			return &s.requests[i]
		}
	}
	return nil
}

func resetFlags(c *cobra.Command) {
	c.Flags().VisitAll(func(f *pflag.Flag) {
		_ = f.Value.Set(f.DefValue)
		f.Changed = false
	})
	for _, sub := range c.Commands() {
		resetFlags(sub)
	}
}

// runModels runs marmot models with args and returns everything it printed, checking that neither the arguments nor the output hold the key.
func runModels(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	assert.False(t, slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, fakeModelKey) }), "the key is never an argument")
	resetFlags(modelsCmd)
	t.Cleanup(func() { resetFlags(modelsCmd) })

	r, w, err := os.Pipe()
	require.NoError(t, err)
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	var printed bytes.Buffer
	done := make(chan struct{})
	go func() { _, _ = io.Copy(&printed, r); close(done) }()

	markUsageErrors(rootCmd)
	rootCmd.SetIn(strings.NewReader(stdin))
	rootCmd.SetArgs(append([]string{"models"}, args...))
	err = rootCmd.Execute()

	os.Stdout, os.Stderr = stdout, stderr
	rootCmd.SetIn(nil)
	rootCmd.SetArgs(nil)
	_ = w.Close()
	<-done
	out := printed.String()
	if err != nil {
		out += err.Error()
	}
	assert.NotContains(t, out, fakeModelKey)
	return out, err
}

func TestModelsListAndGet(t *testing.T) {
	s := newModelServer(t)
	out, err := runModels(t, "", "list")
	require.NoError(t, err)
	assert.Regexp(t, `config:local-gpu .*Local GPU .*configuration .*not tested`, out)
	assert.Regexp(t, `Hosted .*marmot .*passed`, out)
	assert.NotContains(t, out, "No model answers for chat")
	assert.Contains(t, out, "marmot models defaults set --agents <name>")

	for _, ref := range []string{"hosted", "11111111-1111-1111-1111-111111111111"} {
		out, err = runModels(t, "", "get", ref)
		require.NoError(t, err, ref)
		assert.Contains(t, out, "https://models.example.com/v1")
		assert.Contains(t, out, "set (never shown)")
	}
	out, err = runModels(t, "", "get", "local gpu")
	require.NoError(t, err)
	assert.Contains(t, out, "from the environment variable LOCAL_MODEL_KEY")
	s.models = append(s.models, map[string]any{"id": "config:claude", "name": "Claude", "protocol": "anthropic", "base_url": "", "model": "claude-opus-5-6", "context_tokens": 200000, "read_only": true, "has_api_key": false, "workload_identity": map[string]any{"federation_rule_id": "fdrl_01abc", "organization_id": "9b43825e-0000-0000-0000-000000000000"}})
	out, err = runModels(t, "", "get", "claude")
	require.NoError(t, err)
	assert.Contains(t, out, "a workload identity, without an API key")
	assert.Contains(t, out, "fdrl_01abc")
	assert.NotContains(t, out, "Workspace", "what is not set is left out")
	out, err = runModels(t, "", "get", "nope")
	assert.Equal(t, ExitNotFound, ExitCode(err))
	assert.Contains(t, out, "marmot models list")

	viper.Set("output", "json")
	t.Cleanup(func() { viper.Set("output", "table") })
	out, err = runModels(t, "", "get", "Hosted")
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "Hosted", got["name"])
	assert.Nil(t, s.sent(http.MethodPost, "/models"))
}

func TestModelsAddTakesTheKeyFromStdinOrAVariable(t *testing.T) {
	base := []string{"add", "--name", "Hosted", "--base-url", "https://models.example.com/v1", "--model", "gpt-oss:120b", "--context-tokens", "131072", "--output-price", "0"}
	t.Setenv("HOSTED_MODEL_KEY", fakeModelKey)
	for name, c := range map[string]struct {
		stdin string
		args  []string
		key   any
	}{
		"stdin":    {fakeModelKey + "\n", []string{"--key-stdin"}, fakeModelKey},
		"variable": {"", []string{"--key-env", "HOSTED_MODEL_KEY"}, fakeModelKey},
		"none":     {"", nil, nil},
	} {
		s := newModelServer(t)
		_, err := runModels(t, c.stdin, append(slices.Clone(base), c.args...)...)
		require.NoError(t, err, name)
		sent := s.sent(http.MethodPost, "/models")
		require.NotNil(t, sent, name)
		assert.Equal(t, c.key, sent.body["api_key"], name)
		assert.Equal(t, "openai", sent.body["protocol"], name)
		assert.Equal(t, 0.0, sent.body["output_price_per_mtok"], "a price of 0 is a price")
		assert.NotContains(t, sent.body, "input_price_per_mtok")
	}
}

func TestModelsAddRefusesUnusableInput(t *testing.T) {
	s := newModelServer(t)
	base := []string{"add", "--name", "Hosted", "--model", "m", "--context-tokens", "32768"}
	for want, args := range map[string][]string{
		"--name is required":        {"add"},
		"--key-env is not set":      append(slices.Clone(base), "--key-env", "MARMOT_TEST_NO_SUCH_VARIABLE"),
		"held no API key":           append(slices.Clone(base), "--key-stdin"),
		"--key-prompt needs a term": append(slices.Clone(base), "--key-prompt"),
		"use it with --test":        append(slices.Clone(base), "--force"),
		"openai or anthropic":       append(slices.Clone(base), "--protocol", "gemini"),
		"none of the others can be": append(slices.Clone(base), "--key-stdin", "--key-env", "X"),
	} {
		out, err := runModels(t, "", args...)
		assert.Error(t, err, want)
		assert.Contains(t, out, want)
	}
	assert.Empty(t, s.requests)
	for _, name := range []string{"key", "model-key"} {
		assert.Nil(t, modelsAddCmd.Flags().Lookup(name), "no flag takes the key as its value")
	}
}

func TestModelsAddTestsBeforeSaving(t *testing.T) {
	args := []string{"add", "--name", "Hosted", "--base-url", "https://models.example.com/v1", "--model", "m", "--context-tokens", "32768", "--key-stdin", "--test"}
	s := newModelServer(t)
	out, err := runModels(t, fakeModelKey, args...)
	require.NoError(t, err)
	assert.Contains(t, out, "The model answered.")
	assert.Contains(t, out, "Warning: The window is small.")
	require.NotNil(t, s.sent(http.MethodPost, "/models/test"))
	assert.Equal(t, fakeModelKey, s.sent(http.MethodPost, "/models/test").body["api_key"])
	assert.NotNil(t, s.sent(http.MethodPost, "/models"))

	s = newModelServer(t)
	s.testOK = false
	out, err = runModels(t, fakeModelKey, args...)
	assert.Equal(t, ExitError, ExitCode(err))
	assert.Contains(t, out, "The server refused the API key.")
	assert.Contains(t, out, "--force")
	assert.Nil(t, s.sent(http.MethodPost, "/models"), "nothing is saved")

	out, err = runModels(t, fakeModelKey, append(args, "--force")...)
	require.NoError(t, err)
	assert.Contains(t, out, "The server refused the API key.")
	assert.NotNil(t, s.sent(http.MethodPost, "/models"))
}

func TestModelsEditChangesOnlyWhatIsGiven(t *testing.T) {
	const path = "/models/11111111-1111-1111-1111-111111111111"
	s := newModelServer(t)
	_, err := runModels(t, "", "edit", "HOSTED", "--effort", "high")
	require.NoError(t, err)
	sent := s.sent(http.MethodPut, path)
	require.NotNil(t, sent)
	assert.Equal(t, map[string]any{"name": "Hosted", "protocol": "openai", "base_url": "https://models.example.com/v1", "model": "gpt-oss:120b", "context_tokens": 131072.0, "effort": "high", "input_price_per_mtok": 0.0}, sent.body, "the stored key is kept by leaving it out")

	s = newModelServer(t)
	_, err = runModels(t, fakeModelKey, "edit", "Hosted", "--key-stdin")
	require.NoError(t, err)
	assert.Equal(t, fakeModelKey, s.sent(http.MethodPut, path).body["api_key"])

	s = newModelServer(t)
	_, err = runModels(t, "", "edit", "Hosted", "--clear-key")
	require.NoError(t, err)
	assert.Equal(t, true, s.sent(http.MethodPut, path).body["clear_api_key"])
}

func TestModelsTestAndDelete(t *testing.T) {
	s := newModelServer(t)
	out, err := runModels(t, "", "test", "local gpu")
	require.NoError(t, err)
	assert.Contains(t, out, "The model answered. (12 ms)")
	assert.NotNil(t, s.sent(http.MethodPost, "/models/config:local-gpu/test"))
	s.testOK = false
	out, err = runModels(t, "", "test", "Hosted")
	assert.Equal(t, ExitError, ExitCode(err))
	assert.Contains(t, out, "The server refused the API key.")

	_, err = runModels(t, "", "delete", "Hosted", "--yes")
	require.NoError(t, err)
	assert.NotNil(t, s.sent(http.MethodDelete, "/models/11111111-1111-1111-1111-111111111111"))

	for _, args := range [][]string{{"delete", "Local GPU", "--yes"}, {"edit", "Local GPU", "--effort", "low"}} {
		out, err = runModels(t, "", args...)
		assert.Equal(t, ExitInvalid, ExitCode(err))
		assert.Contains(t, out, "configuration file or environment variables")
	}
	assert.Nil(t, s.sent(http.MethodDelete, "/models/config:local-gpu"))
}

func TestModelsDefaults(t *testing.T) {
	s := newModelServer(t)
	out, err := runModels(t, "", "defaults", "show")
	require.NoError(t, err)
	assert.Regexp(t, `chat .*Local GPU .*configuration`, out)
	assert.Contains(t, out, "no longer connected")

	_, err = runModels(t, "", "defaults", "set", "--agents", "hosted")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"chat_model_id": "config:local-gpu", "tasks_model_id": "11111111-1111-1111-1111-111111111111"}, s.sent(http.MethodPut, "/models/defaults").body)

	_, err = runModels(t, "", "defaults", "set")
	assert.Equal(t, ExitUsage, ExitCode(err))
}

// A name that the configuration and a stored model share means the configuration's, as everywhere else.
func TestModelsASharedNameMeansTheConfigurations(t *testing.T) {
	s := newModelServer(t)
	s.models = append(s.models, map[string]any{"id": "22222222-2222-2222-2222-222222222222", "name": "local gpu", "protocol": "openai", "model": "older", "name_conflict": true})
	out, err := runModels(t, "", "get", "local gpu")
	require.NoError(t, err)
	assert.Contains(t, out, "config:local-gpu")
	out, err = runModels(t, "", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "rename or delete it")
	out, err = runModels(t, "", "get", "22222222-2222-2222-2222-222222222222")
	require.NoError(t, err)
	assert.Contains(t, out, "older")
	assert.Contains(t, out, "rename or delete it")
}
