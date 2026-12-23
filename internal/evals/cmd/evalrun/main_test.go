//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/evals/report"
)

// ran is a command that a run started, with what it added to the environment.
type ran struct {
	command string
	env     map[string]string
}

// fake runs a run whose commands only leave the files that the real ones would. Each launch costs usd, and the one named in broken fails after that. One in empty has no case to run.
func fake(t *testing.T, env map[string]string, usd float64, broken, empty string, args ...string) (started []ran, said string, err error) {
	t.Helper()
	var out strings.Builder
	var refused error
	if env["MARMOT_EVAL_RUNS"] == "abc" {
		refused = errors.New("exit status 1")
	}
	r := runner{out: &out, get: func(name string) string { return env[name] }, now: func() time.Time { return time.Date(2026, 12, 23, 23, 0, 0, 0, time.UTC) },
		start: func(_ context.Context, added []string, name string, args ...string) error {
			c := ran{command: name + " " + strings.Join(args, " "), env: map[string]string{}}
			for _, line := range added {
				name, value, _ := strings.Cut(line, "=")
				c.env[name] = value
			}
			if slices.Contains(args, "^TestEvalSettings$") {
				require.Empty(t, started, "the settings are looked at first")
				return refused
			}
			started = append(started, c)
			if slices.Contains(args, "up") {
				dir := args[len(args)-1]
				require.NoError(t, os.MkdirAll(dir, 0o700))
				return os.WriteFile(filepath.Join(dir, "stack.env"), []byte("MARMOT_EVAL_URL=http://127.0.0.1:1\nMARMOT_TEST_POSTGRES_DSN='postgres://a?b=c'\n"), 0o600)
			}
			if dir := c.env["MARMOT_EVAL_OUT"]; dir != "" && filepath.Base(dir) != empty {
				d, err := report.Create(dir, report.Secret{})
				require.NoError(t, err)
				require.NoError(t, d.Save(report.Meta{Suite: "chat", Model: env["MARMOT_EVAL_MODEL"], Finished: true, USD: usd}, []report.Result{{Case: "held-" + filepath.Base(dir), Run: 1, Passed: true, Hit: true}}))
				if filepath.Base(dir) == broken {
					return errors.New("exit status 1")
				}
			}
			return nil
		}}
	err = r.run(t.Context(), args)
	return started, out.String(), err
}

func TestNothingStartsBeforeItIsKnownWhatItMayCost(t *testing.T) {
	for _, env := range []map[string]string{
		{"MARMOT_EVAL_MODEL": "claude-haiku-5-5"},
		{"MARMOT_EVAL_MODEL": "claude-haiku-5-5", "MARMOT_EVAL_PRICE_INPUT": "1", "MARMOT_EVAL_PRICE_OUTPUT": "5"},
		{"MARMOT_EVAL_MODEL": "claude-haiku-5-5", "MARMOT_EVAL_MAX_USD": "1"},
		{"MARMOT_EVAL_MODEL": "gpt-oss", "MARMOT_EVAL_BASE_URL": "https://models.example.com/v1"},
		{"MARMOT_EVAL_MODEL": "gpt-oss", "MARMOT_EVAL_PROTOCOL": "anthropic"},
	} {
		started, _, err := fake(t, env, 0, "", "", "-out", t.TempDir())
		require.ErrorContains(t, err, "MARMOT_EVAL_MAX_USD", env)
		require.Empty(t, started, env)
	}
	started, _, err := fake(t, map[string]string{}, 0, "", "", "-out", t.TempDir())
	require.Error(t, err)
	require.Empty(t, started)
}

func TestTheLimitHoldsForAllLaunchesTogether(t *testing.T) {
	env := map[string]string{"MARMOT_EVAL_MODEL": "claude-haiku-5-5", "MARMOT_EVAL_PRICE_INPUT": "1", "MARMOT_EVAL_PRICE_OUTPUT": "5", "MARMOT_EVAL_MAX_USD": "1", "MARMOT_EVAL_API_KEY": "made-up-key"}
	started, said, err := fake(t, env, 0.4, "", "", "-out", filepath.Join(t.TempDir(), "new"))
	require.NoError(t, err)
	require.Contains(t, said, "at most $1.00 for these 4 launches together")
	require.Contains(t, said, "stopping at the limit: $1.2000 spent, with 1 of 4 launches not started")
	require.Len(t, started, 5, "up, three launches and down")
	for i, left := range []float64{1, 0.6, 0.2} {
		got, err := strconv.ParseFloat(started[i+1].env["MARMOT_EVAL_MAX_USD"], 64)
		require.NoError(t, err)
		require.InDelta(t, left, got, 1e-9)
	}
	require.Contains(t, started[4].command, "stack down")
	require.Contains(t, said, "| claude-haiku-5-5 | 3 ")
	require.NotContains(t, said, "held-", "held-out cases are only counted")
}

func TestALaunchGetsItsBusinessAndTheStack(t *testing.T) {
	started, said, err := fake(t, map[string]string{"MARMOT_EVAL_MODEL": "gpt-oss", "MARMOT_EVAL_CASES": "a,b"}, 0, "", "chat-laundry", "-out", t.TempDir(), "-keep")
	require.NoError(t, err)
	require.Contains(t, said, "nothing is counted as cost")
	require.Len(t, started, 5, "up and four launches, with the stack kept")
	boats := started[2]
	require.Contains(t, boats.command, "^TestAssistantEval$")
	require.Equal(t, "postgres://a?b=c", boats.env["MARMOT_TEST_POSTGRES_DSN"])
	require.Equal(t, "boathire.json", filepath.Base(boats.env["MARMOT_EVAL_TRUTH"]))
	require.Equal(t, "boathire", filepath.Base(boats.env["MARMOT_EVAL_SEED_DIR"]))
	require.NotContains(t, boats.env, "MARMOT_EVAL_MAX_USD")
	ids, err := os.ReadFile(strings.TrimPrefix(boats.env["MARMOT_EVAL_CASES"], "@"))
	require.NoError(t, err)
	require.Equal(t, "a,b\n", string(ids))
}

func TestARunThatFailsStillTakesItsStackDownAndPrintsWhatThereIs(t *testing.T) {
	started, said, err := fake(t, map[string]string{"MARMOT_EVAL_MODEL": "gpt-oss"}, 0, "chat-boathire", "", "-out", t.TempDir())
	require.ErrorContains(t, err, "chat on boathire: exit status 1")
	require.Len(t, started, 4)
	require.Contains(t, started[3].command, "stack down")
	require.Contains(t, said, "| gpt-oss | 2 ")
}

func TestAStackOfAnotherDayOrModelIsRefused(t *testing.T) {
	env := map[string]string{"MARMOT_EVAL_MODEL": "gpt-oss"}
	for stack, want := range map[string]string{
		`{"day":"2026-12-22","model":"gpt-oss","asks":"http://127.0.0.1:11434/v1"}`:     "is of another day: it was seeded for 2026-12-22 and today is 2026-12-23",
		`{"day":"2026-12-23","model":"other"}`:                                          `asks "other" for its agents, not "gpt-oss"`,
		`{"day":"2026-12-23","model":"gpt-oss","asks":"http://127.0.0.1:11434/v1"}`:     "",
		`{"day":"2026-12-23","model":"gpt-oss","asks":"https://models.example.com/v1"}`: `asks for its model at "https://models.example.com/v1", not at "http://127.0.0.1:11434/v1"`,
		`{"day":`: "nothing that can be read",
	} {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "stack.json"), []byte(stack), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "stack.env"), []byte("MARMOT_EVAL_URL=x\n"), 0o600))
		started, _, err := fake(t, env, 0, "", "", "-out", t.TempDir(), "-stack", dir)
		if want != "" {
			require.ErrorContains(t, err, want)
			require.Empty(t, started)
			continue
		}
		require.NoError(t, err)
		require.Len(t, started, 4, "a stack that was given is neither brought up nor taken down")
	}
	_, _, err := fake(t, env, 0, "", "", "-out", t.TempDir(), "-stack", t.TempDir())
	require.ErrorContains(t, err, "no stack is up")
}

func TestNothingStartsWithSettingsThatDoNotWork(t *testing.T) {
	kept := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(kept, "stack"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kept, "stack", "stack.json"), []byte("{}"), 0o600))
	paid := map[string]string{"MARMOT_EVAL_MODEL": "claude-haiku-5-5", "MARMOT_EVAL_PRICE_INPUT": "1", "MARMOT_EVAL_PRICE_OUTPUT": "5", "MARMOT_EVAL_MAX_USD": "1"}
	free := map[string]string{"MARMOT_EVAL_MODEL": "gpt-oss"}
	for want, c := range map[string]struct {
		env  map[string]string
		args []string
	}{
		"the settings do not work": {map[string]string{"MARMOT_EVAL_MODEL": "gpt-oss", "MARMOT_EVAL_RUNS": "abc"}, []string{"-out", t.TempDir()}},
		"needs its key":            {paid, []string{"-out", t.TempDir()}},
		"named twice":              {free, []string{"-out", t.TempDir(), "-suites", "chat,chat"}},
		"a stack is up in":         {free, []string{"-out", kept}},
	} {
		started, _, err := fake(t, c.env, 0, "", "", c.args...)
		require.ErrorContains(t, err, want)
		require.Empty(t, started, "a stack that was kept is not taken down either")
	}
}
