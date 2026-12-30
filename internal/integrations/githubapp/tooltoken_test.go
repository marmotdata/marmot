package githubapp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
)

// toolGitHub is a GitHub whose every token is another, and which knows its repositories by name, who may read them and which tokens were revoked.
type toolGitHub struct {
	*fakeGitHub
	// repos are the repositories GitHub shows to any token of the App, by owner/name in lower case: those installed, and public ones.
	repos map[string]ghRepo
	// people are the logins GitHub knows, and access what each may do in a repository, by login and name.
	people    map[string]int64
	access    map[string]string
	asked     int
	lookups   []string
	revoked   chan string
	revokeErr error
	// answer changes what a mint answers.
	answer func(*InstallationToken)
	// during runs while a mint is under way.
	during             func()
	repoErr, personErr error
	// dead are tokens GitHub no longer takes.
	dead map[string]bool
}

func (g *toolGitHub) mint(ctx context.Context, installation int64, ids []int64, perms map[string]string) (*InstallationToken, error) {
	for right := range perms {
		if g.inst.Permissions[right] == "" {
			return nil, &apiError{Status: http.StatusUnprocessableEntity, Op: "mint"}
		}
	}
	tok, err := g.fakeGitHub.mint(ctx, installation, ids, maps.Clone(perms))
	if err != nil {
		return nil, err
	}
	if g.during != nil {
		g.during()
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.New("github mint: request failed")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	tok.Token = fmt.Sprintf("ghs_4242_eyJ.mint%d.sig", len(g.mints))
	tok.Permissions = maps.Clone(perms)
	for _, r := range g.repos {
		if slices.Contains(ids, r.ID) {
			tok.Repositories = append(tok.Repositories, r)
		}
	}
	if g.answer != nil && len(perms) > 1 {
		g.answer(tok)
	}
	return tok, nil
}

func (g *toolGitHub) repository(_ context.Context, token, owner, name string) (*ghRepo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lookups = append(g.lookups, token)
	if g.dead[token] {
		return nil, &apiError{Status: http.StatusUnauthorized, Op: "read repository"}
	}
	if g.repoErr != nil {
		return nil, g.repoErr
	}
	r, ok := g.repos[strings.ToLower(owner+"/"+name)]
	if !ok {
		// GitHub answers an old name with a redirect, which the client refuses to follow, and one it does not show with 404.
		return nil, &apiError{Status: http.StatusNotFound, Op: "read repository"}
	}
	return &r, nil
}

func (g *toolGitHub) repositories(_ context.Context, token string) ([]ghRepo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lookups = append(g.lookups, token)
	return slices.Collect(maps.Values(g.repos)), nil
}

func (g *toolGitHub) collaborator(_ context.Context, token, owner, name, login string) (*collaborator, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lookups = append(g.lookups, token)
	g.asked++
	if g.personErr != nil {
		return nil, g.personErr
	}
	id, ok := g.people[login]
	if !ok {
		return nil, &apiError{Status: http.StatusNotFound, Op: "read collaborator"}
	}
	return &collaborator{Permission: g.access[login+" "+strings.ToLower(owner+"/"+name)], User: account{ID: id, Login: login}}, nil
}

func (g *toolGitHub) revoke(_ context.Context, token string) error {
	g.revoked <- token
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.revokeErr
}

// ended waits for n tries to end a token.
func (g *toolGitHub) ended(t *testing.T, n int) (out []string) {
	t.Helper()
	for range n {
		select {
		case token := <-g.revoked:
			out = append(out, token)
		case <-time.After(5 * time.Second):
			require.Fail(t, "a token was not ended")
		}
	}
	time.Sleep(20 * time.Millisecond)
	require.Empty(t, g.revoked, "ended more often than it should be")
	return out
}

// toolMints are the tokens minted to be handed out, without those made to look a name up.
func (g *toolGitHub) toolMints() []mintCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []mintCall
	for _, m := range g.mints {
		if len(m.perms) != 1 || m.perms["metadata"] != "read" {
			out = append(out, m)
		}
	}
	return out
}

var holdsEveryRead = map[string]string{
	"metadata": "read", "contents": "read", "issues": "read", "pull_requests": "read", "checks": "read", "statuses": "read", "actions": "read",
}

// toolApp is an App with the private acme/a and the public acme/b connected by Alice, acme/c installed and not connected, and a public repository of someone else.
func toolApp(t *testing.T, holds map[string]string, write ...int64) (*Service, *toolGitHub, string) {
	t.Helper()
	inst := &installationInfo{ID: 77, HTMLURL: "https://github.com/organizations/acme/settings/installations/77", Permissions: holds}
	inst.Account.Login, inst.Account.Type = "acme", "Organization"
	gh := &toolGitHub{
		fakeGitHub: &fakeGitHub{inst: inst},
		repos: map[string]ghRepo{
			"acme/a": {ID: 10, FullName: "acme/a", Private: true}, "acme/b": {ID: 11, FullName: "acme/b"}, "acme/c": {ID: 12, FullName: "acme/c", Private: true},
			"octo/a": {ID: 90, FullName: "octo/a"},
		},
		people:  map[string]int64{"alice-gh": 501, "bob-gh": 502},
		access:  map[string]string{"alice-gh acme/a": "read", "bob-gh acme/a": "admin"},
		revoked: make(chan string, 100),
	}
	s := newTestService(t, gh.fakeGitHub)
	s.tools.waits = []time.Duration{0, 0, 0}
	s.newClient = func(*record, *secrets) (gitHub, error) { return gh, nil }
	setUpApp(t, s, 4242)
	return s, gh, signed(t, s, Grant{Write: write, PersonID: 501, Person: "alice-gh"})
}

func signed(t *testing.T, s *Service, g Grant) string {
	t.Helper()
	g.AppID, g.Installation, g.Account, g.Read = 4242, 77, "acme", []int64{10, 11}
	grant, err := s.keys.signGrant(g)
	require.NoError(t, err)
	return grant
}

// toolCall is a call with acme/a chosen for tools.
func toolCall(tool, repo string) githubconnect.ToolCall {
	return githubconnect.ToolCall{Pipeline: "gh", Tool: tool, Owner: "acme", Repo: repo, Chosen: []int64{10}}
}

func refusedFor(t *testing.T, err error, want githubconnect.Reason) *githubconnect.Error {
	t.Helper()
	var refused *githubconnect.Error
	require.ErrorAs(t, err, &refused)
	require.Equal(t, want, refused.Reason, refused.Message)
	assert.NotContains(t, err.Error(), "ghs_")
	assert.NotContains(t, err.Error(), "alice", "who connected is for those who manage pipelines")
	return refused
}

func TestAToolsTokenIsForOneRepositoryAndWhatItReads(t *testing.T) {
	meta := func(more ...string) map[string]string {
		out := map[string]string{"metadata": "read"}
		for _, p := range more {
			out[p] = "read"
		}
		return out
	}
	for tool, want := range map[string]map[string]string{
		"read_file":          meta("contents"),
		"list_files":         meta("contents"),
		"list_pull_requests": meta("pull_requests"),
		"read_pull_request":  meta("pull_requests", "checks", "statuses"),
		"list_workflow_runs": meta("actions"),
		"get_workflow_run":   meta("actions"),
	} {
		t.Run(tool, func(t *testing.T) {
			// A connection that may write gives a read no more.
			s, gh, grant := toolApp(t, map[string]string{"metadata": "read", "contents": "write", "issues": "write", "pull_requests": "write", "checks": "read", "statuses": "read", "actions": "write"}, 10)
			tok, err := s.ToolToken(context.Background(), grant, toolCall(tool, "a"))
			require.NoError(t, err)
			assert.Equal(t, []mintCall{{77, []int64{10}, want}}, gh.toolMints())
			assert.Equal(t, "marmot-acme", tok.AppSlug)
			for _, looked := range gh.lookups {
				assert.NotEqual(t, looked, tok.Value, "the token that looks names up is not handed out")
			}
		})
	}
}

func TestEachCallHasATokenThatEndsWithIt(t *testing.T) {
	ctx := context.Background()
	s, gh, grant := toolApp(t, holdsEveryRead)
	discovery, err := s.Token(ctx, grant, false)
	require.NoError(t, err)
	first, err := s.ToolToken(ctx, grant, toolCall("read_file", "a"))
	require.NoError(t, err)
	second, err := s.ToolToken(ctx, grant, toolCall("read_file", "a"))
	require.NoError(t, err)
	assert.NotEqual(t, first.Value, second.Value)

	first.Revoke()
	first.Revoke()
	assert.Equal(t, []string{first.Value}, gh.ended(t, 1), "only its own, and once")
	gh.mu.Lock()
	gh.revokeErr = errors.New("github revoke: request failed")
	gh.mu.Unlock()
	second.Revoke()
	assert.Equal(t, []string{second.Value, second.Value, second.Value}, gh.ended(t, 3))

	again, err := s.Token(ctx, grant, false)
	require.NoError(t, err)
	assert.Equal(t, discovery.Value, again.Value, "discovery keeps its token")
	assert.Equal(t, mintCall{77, []int64{10, 11}, readPermissions}, gh.mints[0])
}

func TestNoTokenForARepositoryThatIsNotConnected(t *testing.T) {
	for name, call := range map[string]githubconnect.ToolCall{
		"installed and not connected": toolCall("read_file", "c"),
		"of someone else, and public": {Tool: "read_file", Owner: "octo", Repo: "a", Chosen: []int64{10, 90}},
		"renamed or not there":        toolCall("read_file", "old-name"),
		"none":                        toolCall("read_file", ""),
		"no owner":                    {Tool: "read_file", Repo: "a"},
		"a path":                      toolCall("read_file", "../octo/a"),
	} {
		t.Run(name, func(t *testing.T) {
			s, gh, grant := toolApp(t, holdsEveryRead)
			_, err := s.ToolToken(context.Background(), grant, call)
			var refused *githubconnect.Error
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, http.StatusForbidden, refused.Status)
			assert.Empty(t, gh.toolMints())
			assert.NotContains(t, err.Error(), "ghs_")
			assert.NotContains(t, err.Error(), grant)
		})
	}
	t.Run("a connected one in another case is the same one", func(t *testing.T) {
		s, gh, grant := toolApp(t, holdsEveryRead)
		_, err := s.ToolToken(context.Background(), grant, githubconnect.ToolCall{Tool: "read_file", Owner: "Acme", Repo: "A", Chosen: []int64{10}})
		require.NoError(t, err)
		assert.Equal(t, []int64{10}, gh.toolMints()[0].repos)
	})
	t.Run("a name that now belongs to another repository", func(t *testing.T) {
		s, gh, grant := toolApp(t, holdsEveryRead)
		_, err := s.ToolToken(context.Background(), grant, toolCall("read_file", "a"))
		require.NoError(t, err)
		gh.repos["acme/a"] = ghRepo{ID: 12, FullName: "acme/a"}
		s.now = func() time.Time { return time.Now().Add(time.Hour) }
		_, err = s.ToolToken(context.Background(), grant, toolCall("read_file", "a"))
		require.Error(t, err)
		assert.Len(t, gh.toolMints(), 1)
	})
}

func TestNoTokenForAConnectionThatIsNotGood(t *testing.T) {
	s, gh, grant := toolApp(t, holdsEveryRead)
	for name, bad := range map[string]string{"none": "", "changed": grant + "x", "masked": "********", "another provider's": "mgg1.x.y"} {
		_, err := s.ToolToken(context.Background(), bad, toolCall("read_file", "a"))
		var refused *githubconnect.Error
		require.ErrorAs(t, err, &refused, name)
		assert.Equal(t, http.StatusForbidden, refused.Status, name)
	}
	setUpApp(t, s, 5555)
	_, err := s.ToolToken(context.Background(), grant, toolCall("read_file", "a"))
	require.ErrorContains(t, err, "no longer set up")
	assert.Empty(t, gh.mints)
}

func second[A, B any](_ A, b B) B { return b }

func TestAToolSaysWhichRightTheAppLacks(t *testing.T) {
	ctx := context.Background()
	s, gh, grant := toolApp(t, maps.Clone(readPermissions))
	gh.info = &appInfo{ID: 4242, Permissions: readPermissions}
	_, err := s.ToolToken(ctx, grant, toolCall("read_file", "a"))
	require.NoError(t, err, "what today's App holds is enough for files")
	minted := len(gh.toolMints())
	runs := toolCall("get_workflow_run", "a")
	_, err = s.ToolToken(ctx, grant, runs)
	refused := refusedFor(t, err, githubconnect.ReasonAppLacks)
	assert.Equal(t, []string{"actions"}, refused.Missing)
	assert.Len(t, gh.toolMints(), minted)

	// The App asks for it now, and acme has not said yes.
	gh.info = &appInfo{ID: 4242, Permissions: appPermissions}
	_, err = s.ToolToken(ctx, grant, runs)
	assert.Equal(t, "acme", refusedFor(t, err, githubconnect.ReasonNotAccepted).Account)
	gh.inst.Permissions = appPermissions
	_, err = s.ToolToken(ctx, grant, runs)
	require.NoError(t, err, "at once when it has")
}

// An App made before tools had a connection reads a pull request, and says what it leaves out.
func TestAPullRequestIsReadWithoutWhatTheAppMayNotRead(t *testing.T) {
	ctx := context.Background()
	pr := toolCall("read_pull_request", "a")
	for name, tc := range map[string]struct {
		holds, asks map[string]string
		less        []string
		reason      githubconnect.Reason
	}{
		"an App made by the last release": {readPermissions, readPermissions, []string{"checks", "statuses"}, githubconnect.ReasonAppLacks},
		"one that asks for more since":    {readPermissions, appPermissions, []string{"checks", "statuses"}, githubconnect.ReasonNotAccepted},
		"one with half of it":             {map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read", "checks": "read"}, readPermissions, []string{"statuses"}, githubconnect.ReasonAppLacks},
		"one with all of it":              {holdsEveryRead, holdsEveryRead, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, gh, grant := toolApp(t, maps.Clone(tc.holds))
			gh.info = &appInfo{ID: 4242, Permissions: tc.asks}
			less, err := s.CheckTool(ctx, grant, pr)
			require.NoError(t, err)
			if tc.less == nil {
				assert.Nil(t, less)
			} else {
				require.NotNil(t, less)
				assert.Equal(t, tc.less, less.Missing)
				assert.Equal(t, tc.reason, less.Reason)
			}
			_, err = s.ToolToken(ctx, grant, pr)
			require.NoError(t, err)
			want := map[string]string{"metadata": "read", "pull_requests": "read", "checks": "read", "statuses": "read"}
			for _, right := range tc.less {
				delete(want, right)
			}
			mints := gh.toolMints()
			assert.Equal(t, want, mints[len(mints)-1].perms, "the token asks for what the App holds and nothing else")
		})
	}
	s, gh, grant := toolApp(t, map[string]string{"metadata": "read", "contents": "read"})
	gh.info = &appInfo{ID: 4242, Permissions: readPermissions}
	_, err := s.ToolToken(ctx, grant, pr)
	assert.Equal(t, []string{"pull_requests"}, refusedFor(t, err, githubconnect.ReasonNotAccepted).Missing)
}

func TestGitHubThatDoesNotAnswerIsSaidSo(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		err    error
		reason githubconnect.Reason
		wait   time.Duration
	}{
		"down":        {&apiError{Status: http.StatusBadGateway, Op: "x"}, githubconnect.ReasonNoAnswer, 0},
		"unreachable": {errors.New("dial tcp: refused"), githubconnect.ReasonNoAnswer, 0},
		"a limit":     {&apiError{Status: http.StatusForbidden, Op: "x", Limited: true, Wait: 90 * time.Second}, githubconnect.ReasonLimited, 90 * time.Second},
	} {
		for at, set := range map[string]func(*toolGitHub, error){
			"mint":       func(g *toolGitHub, err error) { g.mintErr = err },
			"repository": func(g *toolGitHub, err error) { g.repoErr = err },
			"person":     func(g *toolGitHub, err error) { g.personErr = err },
		} {
			t.Run(name+" at "+at, func(t *testing.T) {
				s, gh, grant := toolApp(t, holdsEveryRead)
				set(gh, tc.err)
				_, err := s.ToolToken(ctx, grant, toolCall("read_file", "a"))
				refused := refusedFor(t, err, tc.reason)
				assert.Equal(t, tc.wait, refused.RetryAfter)
				assert.NotContains(t, refused.Message, "token")
			})
		}
	}
}

// GitHub ends every token of an App that is uninstalled, so the one that looks names up is refused before anybody asks for another.
func TestAnUninstalledAppIsSaidSoAlsoWhileALookupTokenIsKept(t *testing.T) {
	ctx := context.Background()
	s, gh, grant := toolApp(t, holdsEveryRead)
	read := toolCall("read_file", "a")
	require.NoError(t, second(s.CheckTool(ctx, grant, read)))
	s.tools.clear()
	gh.repoErr, gh.personErr = &apiError{Status: http.StatusUnauthorized, Op: "x"}, &apiError{Status: http.StatusUnauthorized, Op: "x"}
	gh.mintErr = &apiError{Status: http.StatusNotFound, Op: "mint"}
	for range 2 {
		_, err := s.ToolToken(ctx, grant, read)
		_ = refusedFor(t, err, githubconnect.ReasonConnectAgain)
	}

	s, gh, grant = toolApp(t, holdsEveryRead)
	require.NoError(t, second(s.CheckTool(ctx, grant, read)))
	s.tools.clear()
	gh.dead = map[string]bool{gh.lookups[0]: true}
	require.NoError(t, second(s.CheckTool(ctx, grant, read)), "one that only ended is made anew")
}

func TestWhatIsInTheWayOfTheReadsThatAreOnIsSaidBeforeAnybodyAsks(t *testing.T) {
	ctx := context.Background()
	s, gh, grant := toolApp(t, maps.Clone(readPermissions))
	gh.info = &appInfo{ID: 4242, Permissions: readPermissions}
	on := githubconnect.ToolsNow{Tools: []string{"read_file"}, Chosen: []githubconnect.ToolRepository{{ID: 10, Name: "acme/a", Private: true}}}
	assert.Empty(t, s.ToolProblems(ctx, grant, on))
	assert.Empty(t, s.ToolProblems(ctx, grant, githubconnect.ToolsNow{Chosen: on.Chosen}), "nothing is on")

	on.Tools = []string{"read_file", "read_pull_request", "get_workflow_run"}
	problems := s.ToolProblems(ctx, grant, on)
	require.Len(t, problems, 1)
	assert.Equal(t, []string{"actions", "checks", "statuses"}, problems[0].Missing)

	gh.access["alice-gh acme/a"] = "none"
	s.tools.clear()
	on.Tools = []string{"read_file"}
	problems = s.ToolProblems(ctx, grant, on)
	require.Len(t, problems, 1)
	assert.Equal(t, githubconnect.ReasonPersonLost, problems[0].Reason)
	assert.Equal(t, "a", problems[0].Repo)
	assert.Empty(t, gh.toolMints(), "asking makes no token for a tool")
}

var (
	toolConstant = regexp.MustCompile(`(?m)^\s*(tool[A-Z]\w*)\s*=\s*"([a-z_]+)"`)
	toolSpec     = regexp.MustCompile(`(?s)Name:\s+(tool[A-Z]\w*),.*?Reversibility:\s+pluginsdk\.(Reversibility\w+)`)
)

// The plugin is a module of its own, so its source is read rather than imported.
func TestEveryReadToolOfThePluginGetsATokenAndNoOther(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "plugins", "github", "github", "*.go"))
	require.NoError(t, err)
	names, reads := map[string]string{}, map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f) //nolint:gosec // G304: this repository's own files
		require.NoError(t, err)
		for _, m := range toolConstant.FindAllStringSubmatch(string(raw), -1) {
			names[m[1]] = m[2]
		}
		for _, m := range toolSpec.FindAllStringSubmatch(string(raw), -1) {
			reads[m[1]] = m[2] == "ReversibilityReadOnly"
		}
	}
	require.Len(t, reads, len(names), "every tool's spec is read")
	require.Greater(t, len(names), 20)
	for constant, tool := range names {
		s, gh, grant := toolApp(t, holdsEveryRead, 10)
		_, err := s.ToolToken(context.Background(), grant, toolCall(tool, "a"))
		if reads[constant] {
			assert.NoError(t, err, tool)
			continue
		}
		var refused *githubconnect.Error
		if assert.ErrorAs(t, err, &refused, tool) {
			assert.Equal(t, http.StatusForbidden, refused.Status, tool)
		}
		assert.Empty(t, gh.mints, tool)
	}
	s, gh, grant := toolApp(t, holdsEveryRead)
	_, err = s.ToolToken(context.Background(), grant, toolCall("delete_everything", "a"))
	require.Error(t, err)
	assert.Empty(t, gh.mints, "one nobody knows")
}

func TestAPrivateRepositoryIsReadOnlyWhileWhoConnectedItCan(t *testing.T) {
	ctx := context.Background()
	read := toolCall("read_file", "a")
	t.Run("asked again after five minutes", func(t *testing.T) {
		s, gh, grant := toolApp(t, holdsEveryRead)
		now := time.Now()
		s.now = func() time.Time { return now }
		for range 2 {
			_, err := s.ToolToken(ctx, grant, read)
			require.NoError(t, err)
		}
		assert.Equal(t, 1, gh.asked)
		gh.access = nil
		now = now.Add(4 * time.Minute)
		_, err := s.ToolToken(ctx, grant, read)
		require.NoError(t, err)
		now = now.Add(time.Minute)
		_, err = s.ToolToken(ctx, grant, read)
		assert.Equal(t, "alice-gh", refusedFor(t, err, githubconnect.ReasonPersonLost).Person)
		_, err = s.ToolToken(ctx, grant, toolCall("read_file", "b"))
		require.NoError(t, err, "anyone reads a public one")
		_, err = s.Token(ctx, grant, false)
		require.NoError(t, err, "discovery goes on")
		gh.access = map[string]string{"alice-gh acme/a": "write"}
		_, err = s.ToolToken(ctx, grant, read)
		require.NoError(t, err, "a no is not kept")
	})
	for name, change := range map[string]func(*toolGitHub){
		"no access":                  func(g *toolGitHub) { g.access["alice-gh acme/a"] = "none" },
		"a word nobody knows":        func(g *toolGitHub) { g.access["alice-gh acme/a"] = "owner" },
		"a login someone else has":   func(g *toolGitHub) { g.people["alice-gh"] = 777 },
		"an account that is no more": func(g *toolGitHub) { delete(g.people, "alice-gh") },
	} {
		t.Run(name, func(t *testing.T) {
			s, gh, grant := toolApp(t, holdsEveryRead)
			change(gh)
			_, err := s.ToolToken(ctx, grant, read)
			_ = refusedFor(t, err, githubconnect.ReasonPersonLost)
			assert.Empty(t, gh.toolMints())
		})
	}
	t.Run("no answer is not a yes", func(t *testing.T) {
		s, gh, grant := toolApp(t, holdsEveryRead)
		gh.personErr = &apiError{Status: http.StatusBadGateway, Op: "read collaborator"}
		_, err := s.ToolToken(ctx, grant, read)
		_ = refusedFor(t, err, githubconnect.ReasonNoAnswer)
		gh.personErr = &apiError{Status: http.StatusForbidden, Op: "read collaborator", Limited: true}
		_, err = s.ToolToken(ctx, grant, read)
		_ = refusedFor(t, err, githubconnect.ReasonLimited)
		assert.Empty(t, gh.toolMints())
	})
}

func TestAConnectionThatNamesNobodyServesRunsOnly(t *testing.T) {
	s, gh, _ := toolApp(t, holdsEveryRead)
	old := signed(t, s, Grant{})
	assert.NotContains(t, old, "pid")
	_, err := s.Token(context.Background(), old, false)
	require.NoError(t, err)
	for _, repo := range []string{"a", "b"} {
		_, err = s.ToolToken(context.Background(), old, toolCall("read_file", repo))
		_ = refusedFor(t, err, githubconnect.ReasonConnectAgain)
	}
	_, err = s.ToolRepositories(context.Background(), old)
	_ = refusedFor(t, err, githubconnect.ReasonConnectAgain)
	assert.Len(t, gh.mints, 1)
}

func TestAPrivateRepositoryIsReadOnlyWhenChosen(t *testing.T) {
	ctx := context.Background()
	s, gh, grant := toolApp(t, holdsEveryRead)
	for _, chosen := range [][]int64{nil, {11}, {12}} {
		call := toolCall("read_file", "a")
		call.Chosen = chosen
		_, err := s.CheckTool(ctx, grant, call)
		_ = refusedFor(t, err, githubconnect.ReasonNotChosen)
		_, err = s.ToolToken(ctx, grant, call)
		refused := refusedFor(t, err, githubconnect.ReasonNotChosen)
		_, err = s.ToolToken(ctx, grant, toolCall("read_file", "missing"))
		assert.Equal(t, refusedFor(t, err, githubconnect.ReasonNotConnected).Message, refused.Message, "whoever asked is not told that it is there")
	}
	public := toolCall("read_file", "b")
	public.Chosen = nil
	require.NoError(t, second(s.CheckTool(ctx, grant, public)))
	assert.Empty(t, gh.toolMints(), "checking mints none")

	// It was public when it was looked up and is private by the time of the mint.
	gh.repos["acme/b"] = ghRepo{ID: 11, FullName: "acme/b", Private: true}
	_, err := s.ToolToken(ctx, grant, public)
	_ = refusedFor(t, err, "")
	gh.ended(t, 1)
	_, err = s.ToolToken(ctx, grant, public)
	_ = refusedFor(t, err, githubconnect.ReasonNotChosen)

	list, err := s.ToolRepositories(ctx, grant)
	require.NoError(t, err)
	assert.Equal(t, []githubconnect.ToolRepository{{ID: 10, Name: "acme/a", Private: true}, {ID: 11, Name: "acme/b", Private: true}}, list, "only what is connected")
}

func TestATokenForSomethingElseIsEndedAndNotUsed(t *testing.T) {
	for name, answer := range map[string]func(*InstallationToken){
		"another repository": func(tok *InstallationToken) { tok.Repositories[0].ID = 11 },
		"one more": func(tok *InstallationToken) {
			tok.Repositories = append(tok.Repositories, ghRepo{ID: 11, FullName: "acme/b"})
		},
		"none":                     func(tok *InstallationToken) { tok.Repositories = nil },
		"renamed":                  func(tok *InstallationToken) { tok.Repositories[0].FullName = "acme/new" },
		"another owner's now":      func(tok *InstallationToken) { tok.Repositories[0].FullName = "octo/a" },
		"another right":            func(tok *InstallationToken) { tok.Permissions["issues"] = "read" },
		"to write":                 func(tok *InstallationToken) { tok.Permissions["contents"] = "write" },
		"rights that are not said": func(tok *InstallationToken) { tok.Permissions = nil },
		"one that has expired":     func(tok *InstallationToken) { tok.ExpiresAt = time.Now().Add(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			s, gh, grant := toolApp(t, holdsEveryRead)
			gh.answer = answer
			_, err := s.ToolToken(context.Background(), grant, toolCall("read_file", "a"))
			_ = refusedFor(t, err, "")
			gh.ended(t, 1)
			gh.answer = nil
			_, err = s.ToolToken(context.Background(), grant, toolCall("read_file", "a"))
			require.NoError(t, err)
		})
	}
}

func TestATokenMadeAfterItsCallEndedIsEnded(t *testing.T) {
	s, gh, grant := toolApp(t, holdsEveryRead)
	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, second(s.CheckTool(ctx, grant, toolCall("read_file", "a"))))
	gh.during = cancel
	_, err := s.ToolToken(ctx, grant, toolCall("read_file", "a"))
	require.ErrorIs(t, err, context.Canceled)
	gh.ended(t, 1)
}

func TestOneInstallationHasTenTokensAtOnceAndSixtyAMinute(t *testing.T) {
	ctx := context.Background()
	s, gh, grant := toolApp(t, holdsEveryRead)
	now := time.Now()
	var clock sync.Mutex
	s.now = func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
	read := toolCall("read_file", "a")
	var held []*githubconnect.ToolToken
	for range 10 {
		tok, err := s.ToolToken(ctx, grant, read)
		require.NoError(t, err)
		held = append(held, tok)
	}
	_, err := s.ToolToken(ctx, grant, read)
	assert.Equal(t, http.StatusTooManyRequests, refusedFor(t, err, githubconnect.ReasonLimited).Status)
	held[0].Revoke()
	held[0].Revoke()
	tok, err := s.ToolToken(ctx, grant, read)
	require.NoError(t, err)
	_, err = s.ToolToken(ctx, grant, read)
	_ = refusedFor(t, err, githubconnect.ReasonLimited)
	for _, h := range append(held, tok) {
		h.Revoke()
	}
	for range 60 - 11 {
		tok, err := s.ToolToken(ctx, grant, read)
		require.NoError(t, err)
		tok.Revoke()
	}
	gh.ended(t, 60)
	_, err = s.ToolToken(ctx, grant, read)
	_ = refusedFor(t, err, githubconnect.ReasonLimited)
	_, err = s.Token(ctx, grant, false)
	require.NoError(t, err, "discovery is not held up")
	clock.Lock()
	now = now.Add(time.Minute)
	clock.Unlock()
	_, err = s.ToolToken(ctx, grant, read)
	require.NoError(t, err)
}

func TestDiscoverysTokenHoldsWhatItAlwaysDid(t *testing.T) {
	s, gh, grant := toolApp(t, holdsEveryRead)
	_, err := s.Token(context.Background(), grant, false)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read"}, gh.mints[0].perms)
	assert.Equal(t, holdsEveryRead, appPermissions, "and a new App asks for what every tool reads")
}
