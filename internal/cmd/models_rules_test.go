package cmd

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	marmot "github.com/marmotdata/marmot/sdk/go"
)

const hostedID = "11111111-1111-1111-1111-111111111111"

func addLocal(more ...string) []string {
	return slices.Concat([]string{"add", "--name", "Mine", "--base-url", "http://localhost:11434/v1", "--model", "qwen3", "--context-tokens", "32768"}, more)
}

func onATerminal(t *testing.T, is bool) {
	t.Helper()
	was := canAskLocation
	canAskLocation = func() bool { return is }
	t.Cleanup(func() { canAskLocation = was })
}

func TestModelsAddNeverTakesASuggestedLocationForGranted(t *testing.T) {
	onATerminal(t, false)
	s := newModelServer(t)
	out, err := runModels(t, "", addLocal()...)
	require.NoError(t, err)
	assert.Contains(t, out, "Marmot suggests local, because the address is this machine.")
	assert.NotContains(t, s.sent(http.MethodPost, "/models").body, "location", "nobody was there to confirm it")

	s = newModelServer(t)
	_, err = runModels(t, "", addLocal("--location", "private", "--cached-input-price", "0.1", "--test")...)
	require.NoError(t, err)
	for _, path := range []string{"/models", "/models/test"} {
		body := s.sent(http.MethodPost, path).body
		assert.Equal(t, "private", body["location"], path)
		assert.InDelta(t, 0.1, body["cached_input_price_per_mtok"], 1e-9, path)
	}
	assert.Nil(t, s.sent(http.MethodPost, "/models/suggest-location"))

	_, err = runModels(t, "", addLocal("--location", "here")...)
	assert.Equal(t, ExitUsage, ExitCode(err))
}

func TestModelsAddAsksWhereTheModelRuns(t *testing.T) {
	onATerminal(t, true)
	for typed, want := range map[string]string{"\n": "local", "nowhere\nPrivate\n": "private", "external": "external"} {
		s := newModelServer(t)
		_, err := runModels(t, typed, addLocal()...)
		require.NoError(t, err)
		assert.Equal(t, want, s.sent(http.MethodPost, "/models").body["location"], typed)
	}
	s := newModelServer(t)
	_, err := runModels(t, "", addLocal()...)
	assert.Equal(t, ExitCancelled, ExitCode(err))
	assert.Nil(t, s.sent(http.MethodPost, "/models"))
	got, err := askLocation(strings.NewReader("\n"), io.Discard, &marmot.ModelLocationSuggestion{})
	require.NoError(t, err)
	assert.Equal(t, "external", got, "with no suggestion")
}

func TestModelsEditKeepsALocationOnlyWhereTheModelStays(t *testing.T) {
	onATerminal(t, false)
	edit := func(suggested string, args ...string) map[string]any {
		t.Helper()
		s := newModelServer(t)
		m := s.models[1].(map[string]any)
		m["location"], m["location_suggested"], m["cached_input_price_per_mtok"] = "local", suggested, 0.5
		_, err := runModels(t, "", append([]string{"edit", "Hosted"}, args...)...)
		require.NoError(t, err)
		return s.sent(http.MethodPut, "/models/"+hostedID).body
	}
	body := edit("local", "--effort", "high")
	assert.Equal(t, "local", body["location"])
	assert.InDelta(t, 0.5, body["cached_input_price_per_mtok"], 1e-9)
	assert.Equal(t, "local", edit("local", "--model", "qwen3")["location"], "the same address and the same suggestion")
	assert.NotContains(t, edit("external", "--model", "qwen3"), "location", "the name suggests another place")
	assert.NotContains(t, edit("local", "--base-url", "https://elsewhere.example.com"), "location", "it moved")
	assert.Equal(t, "private", edit("local", "--base-url", "https://elsewhere.example.com", "--location", "private")["location"])
}

func TestModelsUsage(t *testing.T) {
	s := newModelServer(t)
	out, err := runModels(t, "", "usage")
	require.NoError(t, err)
	assert.Contains(t, out, "No model was used in 2026-12.")

	s.usage = map[string]any{
		"month": "2026-12", "total": map[string]any{"calls": 4, "input_tokens": 1000, "output_tokens": 100, "cost_usd": 1.5, "unpriced_tokens": 700, "cost_status": "unknown"},
		"connections": []any{
			map[string]any{"connection_id": hostedID, "name": "Hosted", "connected": true, "calls": 2, "input_tokens": 300, "output_tokens": 50, "cost_usd": 1.5, "cost_status": "actual"},
			map[string]any{"connection_id": "gone", "name": "Older", "calls": 1, "input_tokens": 650, "output_tokens": 50, "unpriced_tokens": 700, "cost_status": "unknown"},
			map[string]any{"connection_id": "", "calls": 1},
		},
		"uses":         []any{map[string]any{"use": "chat", "calls": 4}},
		"agents":       []any{map[string]any{"task_id": "t1", "name": "Watch orders", "calls": 1, "cost_usd": 0.001}},
		"other_agents": map[string]any{"calls": 2, "unpriced_tokens": 5},
	}
	out, err = runModels(t, "", "usage")
	require.NoError(t, err)
	assert.Regexp(t, `Older \(no longer connected\) .*unknown`, out)
	assert.Contains(t, out, "Tests before saving")
	assert.Regexp(t, `Total in 2026-12 .*\$1\.50 plus 700 tokens on models with no price`, out)
	assert.Regexp(t, `Watch orders .*under \$0\.01`, out)
	assert.Regexp(t, `Other agents .*unknown`, out)

	out, err = runModels(t, "", "list")
	require.NoError(t, err)
	assert.Regexp(t, `Hosted .*not declared .*350 .*\$1\.50`, out)
	assert.Regexp(t, `Local GPU .*0 .*none`, out)

	s.usage = nil
	out, err = runModels(t, "", "list")
	require.NoError(t, err, "the list does not depend on it")
	assert.Contains(t, out, "could not be read")
	assert.Regexp(t, `Hosted .*unknown .*unknown`, out)

	_, err = runModels(t, "", "usage", "--month", "December")
	assert.Equal(t, ExitUsage, ExitCode(err))
}

func TestModelsSensitiveData(t *testing.T) {
	const path = "/models/sensitive-data"
	s := newModelServer(t)
	out, err := runModels(t, "", "sensitive-data", "show")
	require.NoError(t, err)
	assert.Regexp(t, `local and private models .*not set`, out)
	assert.Contains(t, out, "stop and say why")

	s.rule["allowed"], s.rule["continue_on"] = "local", hostedID
	out, err = runModels(t, "", "sensitive-data", "set", "--untraced", "allowed")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"allowed": "local", "untraced": "allowed", "continue_on": hostedID}, s.sent(http.MethodPut, path).body, "the rest stays")
	assert.Contains(t, out, "Hosted")

	s.requests = nil
	_, err = runModels(t, "", "sensitive-data", "set", "--continue-on", "local gpu", "--allowed", "any")
	require.NoError(t, err)
	assert.Equal(t, "config:local-gpu", s.sent(http.MethodPut, path).body["continue_on"])

	s.requests = nil
	_, err = runModels(t, "", "sensitive-data", "set", "--continue-on", "")
	require.NoError(t, err)
	assert.NotContains(t, s.sent(http.MethodPut, path).body, "continue_on")

	for _, args := range [][]string{{}, {"--allowed", "all"}, {"--untraced", "no"}} {
		_, err = runModels(t, "", append([]string{"sensitive-data", "set"}, args...)...)
		assert.Equal(t, ExitUsage, ExitCode(err), args)
	}
}

func TestModelsPlanningDefault(t *testing.T) {
	s := newModelServer(t)
	out, err := runModels(t, "", "defaults", "show")
	require.NoError(t, err)
	assert.Regexp(t, `planning .*the run's own model`, out)
	_, err = runModels(t, "", "defaults", "set", "--planning", "Hosted")
	require.NoError(t, err)
	assert.Equal(t, hostedID, s.sent(http.MethodPut, "/models/defaults").body["planning_model_id"])
	s.requests = nil
	_, err = runModels(t, "", "defaults", "set", "--planning", "")
	require.NoError(t, err)
	body := s.sent(http.MethodPut, "/models/defaults").body
	assert.Contains(t, body, "planning_model_id", "none is sent, and not left out")
	assert.Empty(t, body["planning_model_id"])
}

func TestModelsSayWhetherAModelMayHavePrivateData(t *testing.T) {
	onATerminal(t, false)
	s := newModelServer(t)
	_, err := runModels(t, "", addLocal("--location", "external")...)
	require.NoError(t, err)
	assert.NotContains(t, s.sent(http.MethodPost, "/models").body, "private_data", "nobody said, so the location decides as before")

	for _, may := range []string{"allowed", "withheld"} {
		s = newModelServer(t)
		_, err = runModels(t, "", addLocal("--location", "external", "--private-data", may, "--test")...)
		require.NoError(t, err)
		assert.Equal(t, may, s.sent(http.MethodPost, "/models").body["private_data"])
		assert.Equal(t, may, s.sent(http.MethodPost, "/models/test").body["private_data"])
	}
	_, err = runModels(t, "", addLocal("--private-data", "some")...)
	assert.Equal(t, ExitUsage, ExitCode(err))
}
