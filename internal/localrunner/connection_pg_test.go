//go:build linux

package localrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// asGitHub builds the fake plugin to stand in for the GitHub plugin, with a read_file that says the token it was given in every way that could show it.
var asGitHub = sync.OnceValue(func() error {
	if _, err := buildPlugin(); err != nil {
		return err
	}
	path := filepath.Join(pluginDir, "marmot-plugin-github")
	cmd := exec.Command("go", "build", "-ldflags", "-X main.id=github", "-o", path, ".") //nolint:gosec // G204: the test's own directory
	cmd.Dir = "../plugin/testdata/faketools"
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building the fake GitHub plugin: %v\n%s", err, out)
	}
	plugin.LoadBinary(path)
	return nil
})

// fakeConnections gives each call a token of its own, in the short form and the long one by turns, and notes when each ends.
type fakeConnections struct {
	mu      sync.Mutex
	calls   []githubconnect.ToolCall
	given   []string
	revoked []string
	// refuse is what a call is told in place of a token, and mint runs before one is given.
	refuse error
	mint   func()
	// less is what a call has to do without, and problems what is in the way of what is on.
	less     *githubconnect.Error
	problems []githubconnect.ToolProblem
}

func (c *fakeConnections) CheckTool(context.Context, map[string]any, githubconnect.ToolCall) (*githubconnect.Error, error) {
	return c.less, c.refuse
}

func (c *fakeConnections) ToolProblems(context.Context, map[string]any, githubconnect.ToolsNow) []githubconnect.ToolProblem {
	return c.problems
}

func (c *fakeConnections) ToolToken(_ context.Context, _ map[string]any, call githubconnect.ToolCall) (*githubconnect.ToolToken, error) {
	if c.mint != nil {
		c.mint()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refuse != nil {
		return nil, c.refuse
	}
	unique := strings.ReplaceAll(uuid.NewString(), "-", "")
	token := "ghs_" + unique + "aB3d"
	if len(c.given)%2 == 1 {
		token = "ghs_4242_eyJ" + unique + strings.Repeat("aB3dE", 60) + ".eyJ" + strings.Repeat("Zx9_-", 20) + ".sig" + strings.Repeat("kQ7", 25)
	}
	c.calls, c.given = append(c.calls, call), append(c.given, token)
	return &githubconnect.ToolToken{
		Token: githubconnect.Token{Value: token, ExpiresAt: time.Now().Add(time.Hour), AppSlug: "marmot-acme"},
		Revoke: func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.revoked = append(c.revoked, token)
		},
	}, nil
}

func (c *fakeConnections) ToolRepositories(context.Context, map[string]any) ([]githubconnect.ToolRepository, error) {
	return nil, nil
}

func (c *fakeConnections) now() (given, revoked []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.given), slices.Clone(c.revoked)
}

// connected is a pipeline that signs in through a connection, with read_file on and one private repository chosen, and the file where its plugin writes the tokens it is given.
func (r *rig) connected(runner *Runner) (*runs.Schedule, string) {
	r.t.Helper()
	file := r.state + "-tokens"
	s, err := r.schedules.CreateSchedule(r.ctx, "gh", "github", r.sealed(map[string]any{"state_file": r.state, "token_file": file, "hold_file": r.state + "-hold", "owner": "acme", "connection": "mga1.first-grant.bWFj"}), "", true, false, false, nil)
	require.NoError(r.t, err)
	_, err = runner.Tools().Save(r.ctx, s.ID, pipelinetools.Selection{Tools: []string{"read_file"}, PrivateRepos: []int64{10}}, nil)
	require.NoError(r.t, err)
	runner.sup.poke()
	return s, file
}

// sealed encrypts a GitHub pipeline's settings as a save does.
func (r *rig) sealed(config map[string]any) map[string]any {
	r.t.Helper()
	require.NoError(r.t, runs.EncryptScheduleConfig(&runs.Schedule{PluginID: "github", Config: config}, r.encryptor))
	return config
}

func (r *rig) readFile(ctx context.Context, runner *Runner, s *runs.Schedule, path string) (*pluginsdk.ToolResult, error) {
	entry, err := plugin.GetRegistry().Get("github")
	if err != nil {
		return nil, err
	}
	binding, err := runner.Binding(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	for {
		result, _, err := runner.Hub().ExecuteTool(ctx, pluginserve.ToolCall{
			Source: s.Name, ID: uuid.NewString(), ManifestDigest: pluginsdk.ManifestDigest(entry.Meta.Tools), Binding: binding,
			Request: pluginsdk.ToolRequest{Tool: "read_file", Params: map[string]any{"repo": "a", "path": path}, Identity: "user:alice", Origin: "chat_turn:1"},
		})
		if notConnected(err) && ctx.Err() == nil {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		return result, err
	}
}

func TestAConnectionsTokenEndsWithItsCallAndShowsNowhere(t *testing.T) {
	require.NoError(t, asGitHub())
	t.Setenv("GOTRACEBACK", "crash")
	logs := captureLogs(t)
	r := newRig(t)
	gh := &fakeConnections{}
	r.connections = gh
	runner := r.server("one", time.Millisecond)
	s, file := r.connected(runner)
	r.healthy(runner)
	read := func(path string) (*pluginsdk.ToolResult, error) {
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		defer cancel()
		return r.readFile(ctx, runner, s, path)
	}

	var said []string
	// Twice each, for the two forms a token has
	for range 2 {
		got, err := read("file")
		require.NoError(t, err)
		assert.Equal(t, "read with [redacted]", got.Summary)
		_, err = read("error")
		require.ErrorContains(t, err, "401 for Bearer [redacted]")
		said = append(said, err.Error())
		_, err = read("http")
		require.NoError(t, err)
		_, err = read("cut")
		require.NoError(t, err)
		_, err = read("panic")
		require.Error(t, err)
		said = append(said, err.Error())
	}
	got, err := read("limits")
	require.NoError(t, err)
	assert.Equal(t, "core [0 0], traceback false", got.Summary, "a plugin that crashes leaves nothing behind")

	require.Eventually(t, func() bool { given, revoked := gh.now(); return len(given) == 11 && len(revoked) == 11 }, 10*time.Second, 20*time.Millisecond)
	given, revoked := gh.now()
	assert.ElementsMatch(t, given, revoked)
	assert.ElementsMatch(t, given, tokensIn(t, file), "each call has its own")
	for _, call := range gh.calls {
		assert.Equal(t, githubconnect.ToolCall{Pipeline: "gh", Tool: "read_file", Repo: "a", Chosen: []int64{10}}, call)
	}
	require.Eventually(t, func() bool {
		text := logs.String()
		return strings.Contains(text, "no way to read with [redacted]") && strings.Contains(text, "[redacted]") && strings.Contains(text, "cut xxx")
	}, 10*time.Second, 50*time.Millisecond, "the plugin's own words are in the server's log")
	audit, err := os.ReadFile(filepath.Join(runner.auditDir(), runner.auditFile))
	require.NoError(t, err)
	text := logs.String() + string(audit) + strings.Join(said, "")
	assert.NotContains(t, text, "first-grant")
	for _, token := range given {
		for at := 0; at+16 <= len(token); at += 16 {
			assert.NotContains(t, text, token[at:at+16], "piece %d of a token", at)
		}
	}
}

func TestACallThatIsRefusedOrGoneLeavesNoToken(t *testing.T) {
	t.Parallel()
	require.NoError(t, asGitHub())
	r := newRig(t)
	gh := &fakeConnections{}
	r.connections = gh
	runner := r.server("one", time.Millisecond)
	s, file := r.connected(runner)
	r.healthy(runner)

	gh.refuse = &githubconnect.Error{Op: "tool token", Status: 403, Reason: githubconnect.ReasonNotChosen, Message: "nobody chose a for tools", Person: "Ana"}
	_, err := r.readFile(r.ctx, runner, s, "file")
	require.ErrorContains(t, err, "nobody chose a for tools")
	assert.NotContains(t, err.Error(), "Ana")
	require.NoFileExists(t, file, "the plugin is not called without one")
	_, why := runner.MayConnect(r.ctx, s.ID, "read_file", map[string]any{"repo": "a"})
	var reason *pipelinetools.Why
	require.ErrorAs(t, why, &reason)
	assert.Equal(t, pipelinetools.CauseConnection, reason.Cause)
	refused := pluginserve.NoConnection(err)
	require.NotNil(t, refused, "the reason comes back beside the words")
	assert.Equal(t, githubconnect.ReasonNotChosen, refused.Reason)

	gh.refuse = &githubconnect.Error{Reason: githubconnect.ReasonLimited, Message: "too many", RetryAfter: 90 * time.Second}
	_, err = r.readFile(r.ctx, runner, s, "file")
	refused = pluginserve.NoConnection(err)
	require.NotNil(t, refused)
	assert.Equal(t, githubconnect.ReasonLimited, refused.Reason)
	assert.Equal(t, 90*time.Second, refused.RetryAfter)

	gh.refuse, gh.less = nil, &githubconnect.Error{Reason: githubconnect.ReasonAppLacks, Missing: []string{"checks"}}
	less, err := runner.MayConnect(r.ctx, s.ID, "read_file", map[string]any{"repo": "a"})
	require.NoError(t, err)
	assert.Equal(t, `This leaves out checks, which the GitHub App of pipeline "gh" may not read. An administrator can allow it on GitHub, from Settings > Integrations.`, less.Error())
	gh.less = nil

	// Whoever asked goes away while the plugin is at it.
	hold := r.state + "-hold"
	require.NoError(t, os.WriteFile(hold, nil, 0o600))
	t.Cleanup(func() { _ = os.Remove(hold) })
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() { _, err := r.readFile(ctx, runner, s, "hold"); done <- err }()
	require.Eventually(t, func() bool { _, err := os.Stat(hold + ".reached"); return err == nil }, 10*time.Second, 10*time.Millisecond)
	_, revoked := gh.now()
	require.Empty(t, revoked, "not before it ends")
	cancel()
	require.Error(t, <-done)
	require.Eventually(t, func() bool { _, revoked := gh.now(); return len(revoked) == 1 }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, os.Remove(hold))

	// And while its token is made.
	ctx, cancel = context.WithCancel(r.ctx)
	ended := make(chan struct{})
	gh.mint = func() { cancel(); <-ended }
	go func() { _, err := r.readFile(ctx, runner, s, "file"); done <- err }()
	require.Error(t, <-done)
	close(ended)
	require.Eventually(t, func() bool { given, revoked := gh.now(); return len(given) == 2 && len(revoked) == 2 }, 5*time.Second, 10*time.Millisecond, "one that comes too late is ended at once")
	assert.Len(t, tokensIn(t, file), 1, "and no plugin has it")
}

func TestTheChildIsToldOfAConnectionAndNotItsGrant(t *testing.T) {
	t.Parallel()
	require.NoError(t, asGitHub())
	r := newRig(t)
	const grant = "mga1.first-grant.bWFj"
	s, err := r.schedules.CreateSchedule(r.ctx, "gh", "github", r.sealed(map[string]any{"state_file": r.state, "owner": "acme", "connection": grant}), "", true, false, false, nil)
	require.NoError(t, err)
	runner := New(Options{Schedules: r.schedules, Encryptor: r.encryptor, DB: r.db, Dir: t.TempDir()})

	p, err := runner.pipelineFor(s, &pipelinetools.Settings{Tools: []string{"read_file"}})
	require.NoError(t, err)
	told, err := json.Marshal(p)
	require.NoError(t, err)
	assert.NotContains(t, string(told), "first-grant")
	assert.True(t, githubconnect.UsesConnection("github", p.Config), "so that it asks for a token")
	assert.NotContains(t, p.Config, "token")

	first, err := runner.Binding(r.ctx, s.ID)
	require.NoError(t, err)
	same, err := runner.Binding(r.ctx, s.ID)
	require.NoError(t, err)
	assert.True(t, first.Equal(same))
	_, err = r.schedules.UpdateSchedule(r.ctx, s.ID, "gh", "github", r.sealed(map[string]any{"state_file": r.state, "owner": "acme", "connection": "mga1.second-grant.bWFj"}), "", true, false, false)
	require.NoError(t, err)
	second, err := runner.Binding(r.ctx, s.ID)
	require.NoError(t, err)
	assert.False(t, first.Equal(second), "connected again, what was planned before no longer holds")
}

// The Tools tab asks for the repositories and then for the problems with one and the same schedule, whose secrets are stored encrypted.
func TestTheProblemsAreFoundAfterTheRepositories(t *testing.T) {
	require.NoError(t, asGitHub())
	r := newRig(t)
	connections := &fakeConnections{problems: []githubconnect.ToolProblem{{Error: &githubconnect.Error{Reason: githubconnect.ReasonConnectAgain}}}}
	runner := New(Options{Schedules: r.schedules, Encryptor: r.encryptor, DB: r.db, Dir: t.TempDir(), Connections: connections})
	s, _ := r.connected(runner)
	schedule, err := r.schedules.GetSchedule(r.ctx, s.ID)
	require.NoError(t, err)
	stored := maps.Clone(schedule.Config)

	for range 2 {
		_, err = runner.Repositories(r.ctx, schedule)
		require.NoError(t, err)
		require.Len(t, runner.ConnectionProblems(r.ctx, schedule, &pipelinetools.Settings{Tools: []string{"read_file"}}, nil), 1)
	}
	require.Equal(t, stored, schedule.Config, "the schedule keeps its secrets as they are stored")
}

func TestAGitHubTokenIsKeptOutOfTheLogForItsHour(t *testing.T) {
	var m mintedTokens
	now := time.Now()
	m.now = func() time.Time { return now }
	plain := "ghs_" + strings.Repeat("aB3", 12)
	const long = "ghs_4242_eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiI0MjQyIn0.c2lnbmF0dXJl"
	m.addUntil(plain, now.Add(time.Hour))
	m.addUntil(long, now.Add(time.Hour))
	for _, after := range []time.Duration{0, 30 * time.Minute, 59 * time.Minute} {
		at := now
		now = now.Add(after)
		assert.Equal(t, "a [redacted] b [redacted]", m.clean("a "+plain+" b "+long), after)
		assert.Equal(t, "Bearer [redacted]...", m.clean("Bearer "+long[:len(long)-4]+"..."), after)
		now = at
	}
	now = now.Add(time.Hour)
	assert.Contains(t, m.clean(plain), "ghs_", "one that no longer works is not kept")
}
