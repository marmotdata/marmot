package githubapp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
)

// toolRights are the permissions a token for each tool holds, all to read. A tool that is not here gets none, so one that makes changes never does.
var toolRights = map[string][]string{
	"read_file":          {"metadata", "contents"},
	"list_files":         {"metadata", "contents"},
	"list_pull_requests": {"metadata", "pull_requests"},
	"read_pull_request":  {"metadata", "pull_requests", "checks", "statuses"},
	"list_workflow_runs": {"metadata", "actions"},
	"get_workflow_run":   {"metadata", "actions"},
}

const (
	// maxToolTokens is how many calls may have a token of one installation at once, and toolTokensAMinute how many may start in a minute, over chat, MCP and agents. GitHub's own limit is shared with discovery.
	maxToolTokens     = 10
	toolTokensAMinute = 60
	// lookupsAMinute bounds what is asked of GitHub to decide whether a call may have a token.
	lookupsAMinute = 120
	// personKept is how long GitHub's word that a person can read a repository is taken, and lookupKept how long a repository's name stands for its id. The answer to each mint is checked against it.
	personKept = 5 * time.Minute
	lookupKept = time.Minute
	// mintTimeout and revokeTimeout bound one request, which goes on when the call it is for has ended.
	mintTimeout   = 15 * time.Second
	revokeTimeout = 10 * time.Second
	maxKept       = 10000
)

var (
	ownerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)
	repoName  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// toolState is what the service keeps between tool calls. None of it is a token.
type toolState struct {
	mu      sync.Mutex
	repos   map[string]kept[ghRepo]
	people  map[string]kept[bool]
	rights  map[int64]kept[map[string]string]
	calls   map[int64]*window
	lookups map[int64]*window
	// waits are the pauses before each try to end a token; nil is the real ones.
	waits []time.Duration
}

type kept[T any] struct {
	value T
	until time.Time
}

// window counts what one installation was asked for in the last minute, and what is still going on.
type window struct {
	at   []time.Time
	live int
}

func (w *window) take(now time.Time, most int) bool {
	w.at = slices.DeleteFunc(w.at, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(w.at) >= most {
		return false
	}
	w.at = append(w.at, now)
	return true
}

func windowOf(m *map[int64]*window, installation int64) *window {
	if *m == nil {
		*m = map[int64]*window{}
	}
	w := (*m)[installation]
	if w == nil {
		w = &window{}
		(*m)[installation] = w
	}
	return w
}

func recall[K comparable, T any](t *toolState, m *map[K]kept[T], key K, now time.Time) (T, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k, ok := (*m)[key]
	if !ok || !now.Before(k.until) {
		var none T
		return none, false
	}
	return k.value, true
}

func remember[K comparable, T any](t *toolState, m *map[K]kept[T], key K, value T, until time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if *m == nil || len(*m) >= maxKept {
		*m = map[K]kept[T]{}
	}
	(*m)[key] = kept[T]{value, until}
}

// clear forgets what GitHub said, for when the App is changed or removed.
func (t *toolState) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.repos, t.people, t.rights = nil, nil, nil
}

func (t *toolState) mayLookUp(installation int64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return windowOf(&t.lookups, installation).take(now, lookupsAMinute)
}

func (t *toolState) begin(installation int64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	w := windowOf(&t.calls, installation)
	if w.live >= maxToolTokens || !w.take(now, toolTokensAMinute) {
		return false
	}
	w.live++
	return true
}

func (t *toolState) end(installation int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	windowOf(&t.calls, installation).live--
}

func noToken(reason githubconnect.Reason, message string) *githubconnect.Error {
	return &githubconnect.Error{Op: "tool token", Status: http.StatusForbidden, Message: message, Reason: reason}
}

func tooMany() *githubconnect.Error {
	return &githubconnect.Error{Op: "tool token", Status: http.StatusTooManyRequests, Message: "GitHub is being read too often for now; try again in a minute", Reason: githubconnect.ReasonLimited}
}

func noAnswer() *githubconnect.Error {
	return &githubconnect.Error{Op: "tool token", Status: http.StatusBadGateway, Message: "GitHub did not answer; try again in a moment"}
}

// readable is a call that may have a token, with the repository it is for.
type readable struct {
	rec    *record
	gh     gitHub
	grant  *Grant
	repo   ghRepo
	repoAt string
	rights []string
}

// connected opens a grant for tools, which needs one that names who connected.
func (s *Service) connected(ctx context.Context, grant string) (*record, gitHub, *Grant, error) {
	g, err := s.keys.verifyGrant(grant)
	if err != nil {
		return nil, nil, nil, noToken(githubconnect.ReasonConnectAgain, "the GitHub connection is not valid on this Marmot; connect to GitHub again")
	}
	rec, gh, err := s.current(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if rec == nil || rec.AppID != g.AppID {
		return nil, nil, nil, noToken(githubconnect.ReasonConnectAgain, "the GitHub App this pipeline was connected with is no longer set up; connect to GitHub again")
	}
	if g.PersonID <= 0 || g.Person == "" {
		return nil, nil, nil, noToken(githubconnect.ReasonConnectAgain, "this connection is from before Marmot noted who connects; connect to GitHub again")
	}
	return rec, gh, g, nil
}

// lookupToken reads names and who may read what, over everything the grant covers. It never leaves the server.
func (s *Service) lookupToken(ctx context.Context, gh gitHub, grant string, g *Grant) (string, error) {
	sum := sha256.Sum256([]byte("lookup\x00" + grant))
	key := string(sum[:])
	if tok, ok := s.cache.get(key, s.now()); ok {
		return tok.Token, nil
	}
	if !s.tools.mayLookUp(g.Installation, s.now()) {
		return "", tooMany()
	}
	tok, err := gh.mint(ctx, g.Installation, g.Read, map[string]string{"metadata": "read"})
	if err != nil {
		return "", mintError(err)
	}
	s.cache.put(key, tok, s.now())
	return tok.Token, nil
}

// mayRead decides whether a call may have a token: a tool that reads, a repository of the connection under the name it has now, and for a private one that somebody chose it and that whoever connected GitHub can still read it.
func (s *Service) mayRead(ctx context.Context, grant string, call githubconnect.ToolCall) (*readable, error) {
	rights := toolRights[call.Tool]
	if rights == nil {
		return nil, noToken(githubconnect.ReasonUnsupported, "a GitHub connection only reads, and this tool is not one that reads through it")
	}
	rec, gh, g, err := s.connected(ctx, grant)
	if err != nil {
		return nil, err
	}
	notConnected := noToken(githubconnect.ReasonNotConnected, "this repository is not part of the GitHub connection")
	if !ownerName.MatchString(call.Owner) || !repoName.MatchString(call.Repo) || strings.Trim(call.Repo, ".") == "" {
		return nil, notConnected
	}
	lookup, err := s.lookupToken(ctx, gh, grant, g)
	if err != nil {
		return nil, err
	}
	r := &readable{rec: rec, gh: gh, grant: g, rights: rights, repoAt: fmt.Sprintf("%d/%s/%s", g.Installation, strings.ToLower(call.Owner), strings.ToLower(call.Repo))}
	var known bool
	if r.repo, known = recall(&s.tools, &s.tools.repos, r.repoAt, s.now()); !known {
		if !s.tools.mayLookUp(g.Installation, s.now()) {
			return nil, tooMany()
		}
		found, err := gh.repository(ctx, lookup, call.Owner, call.Repo)
		var ae *apiError
		switch {
		case errors.As(err, &ae) && ae.Limited:
			return nil, tooMany()
		case errors.As(err, &ae) && ae.Status < http.StatusInternalServerError:
			return nil, notConnected
		case err != nil:
			return nil, noAnswer()
		}
		r.repo = *found
		remember(&s.tools, &s.tools.repos, r.repoAt, r.repo, s.now().Add(lookupKept))
	}
	if !slices.Contains(g.Read, r.repo.ID) || !strings.EqualFold(r.repo.FullName, call.Owner+"/"+call.Repo) {
		return nil, notConnected
	}
	if r.repo.Private {
		if !slices.Contains(call.Chosen, r.repo.ID) {
			// In the words for one that is not there, since they reach whoever asked
			return nil, noToken(githubconnect.ReasonNotChosen, notConnected.Message)
		}
		if err := s.personCanRead(ctx, gh, lookup, g, r.repo.ID, call); err != nil {
			return nil, err
		}
	}
	return r, s.holds(ctx, rec, gh, g, rights)
}

// personCanRead asks GitHub whether who connected can still read a private repository. Only a yes is kept, so somebody who may again does not wait.
func (s *Service) personCanRead(ctx context.Context, gh gitHub, lookup string, g *Grant, repo int64, call githubconnect.ToolCall) error {
	key := fmt.Sprintf("%d/%d/%d/%s", g.Installation, repo, g.PersonID, g.Person)
	if yes, ok := recall(&s.tools, &s.tools.people, key, s.now()); ok && yes {
		return nil
	}
	if !s.tools.mayLookUp(g.Installation, s.now()) {
		return tooMany()
	}
	asked := s.now()
	who, err := gh.collaborator(ctx, lookup, call.Owner, call.Repo, g.Person)
	var ae *apiError
	switch {
	case errors.As(err, &ae) && ae.Limited:
		return tooMany()
	case err != nil && (!errors.As(err, &ae) || ae.Status != http.StatusNotFound):
		return noAnswer()
	case err != nil, who.User.ID != g.PersonID, !slices.Contains([]string{"read", "write", "admin"}, who.Permission):
		lost := noToken(githubconnect.ReasonPersonLost, "whoever connected GitHub can no longer read this repository; connect to GitHub again")
		lost.Person = g.Person
		return lost
	}
	remember(&s.tools, &s.tools.people, key, true, asked.Add(personKept))
	return nil
}

// holds fails when the installation lacks a permission the tool needs, saying whether the App asks for it. What it lacked is asked again, so accepting it on GitHub works at once.
func (s *Service) holds(ctx context.Context, rec *record, gh gitHub, g *Grant, rights []string) error {
	lacks := func(perms map[string]string) (missing []string) {
		for _, right := range rights {
			if levels[perms[right]] < levels["read"] {
				missing = append(missing, right)
			}
		}
		return missing
	}
	if perms, ok := recall(&s.tools, &s.tools.rights, g.Installation, s.now()); ok && len(lacks(perms)) == 0 {
		return nil
	}
	if !s.tools.mayLookUp(g.Installation, s.now()) {
		return tooMany()
	}
	inst, err := gh.installation(ctx, g.Installation)
	if err != nil {
		if e := mintError(err); e.Status != http.StatusBadGateway {
			return e
		}
		return noAnswer()
	}
	remember(&s.tools, &s.tools.rights, g.Installation, inst.Permissions, s.now().Add(personKept))
	missing := lacks(inst.Permissions)
	if len(missing) == 0 {
		return nil
	}
	reason, message := githubconnect.ReasonAppLacks, "the GitHub App "+appName(rec)+" may not read "+permissionList(missing)
	if info, err := gh.app(ctx); err == nil && info != nil && len(lacks(info.Permissions)) == 0 {
		reason, message = githubconnect.ReasonNotAccepted, inst.Account.Login+" has not accepted yet that the GitHub App "+appName(rec)+" reads "+permissionList(missing)
	}
	e := noToken(reason, message)
	e.Missing, e.Account = missing, inst.Account.Login
	return e
}

// CheckTool implements githubconnect.ToolProvider.
func (s *Service) CheckTool(ctx context.Context, grant string, call githubconnect.ToolCall) error {
	_, err := s.mayRead(ctx, grant, call)
	return err
}

// ToolToken implements githubconnect.ToolProvider. The token is for this call alone: one repository, what the tool reads, never kept. Whoever gets it calls Revoke when the call ends.
func (s *Service) ToolToken(ctx context.Context, grant string, call githubconnect.ToolCall) (*githubconnect.ToolToken, error) {
	r, err := s.mayRead(ctx, grant, call)
	if err != nil {
		return nil, err
	}
	installation := r.grant.Installation
	if !s.tools.begin(installation, s.now()) {
		return nil, tooMany()
	}
	perms := map[string]string{}
	for _, right := range r.rights {
		perms[right] = "read"
	}
	// Seen through even when the call is cancelled, since GitHub may have made the token by then
	asking, cancel := context.WithTimeout(context.WithoutCancel(ctx), mintTimeout)
	defer cancel()
	tok, err := r.gh.mint(asking, installation, []int64{r.repo.ID}, perms)
	if err != nil {
		s.tools.end(installation)
		return nil, mintError(err)
	}
	var once sync.Once
	revoke := func() {
		once.Do(func() {
			s.tools.end(installation)
			go func() {
				defer fault.Caught(nil, "Ending a GitHub token failed")
				s.endToken(r.gh, tok, call.Pipeline, r.repo.ID)
			}()
		})
	}
	if !r.covers(tok, s.now()) {
		revoke()
		s.tools.clear()
		log.Warn().Str("pipeline", call.Pipeline).Int64("repository", r.repo.ID).Msg("GitHub gave a token for something other than what was asked; it was not used")
		return nil, noToken("", "GitHub gave a token for something other than this repository, so it was not used; try again")
	}
	if err := ctx.Err(); err != nil {
		revoke()
		return nil, err
	}
	return &githubconnect.ToolToken{Token: githubconnect.Token{Value: tok.Token, ExpiresAt: tok.ExpiresAt, AppSlug: r.rec.Slug}, Revoke: revoke}, nil
}

// covers reports whether a token is for the one repository, under the name the call gave, and reads no more than its tool needs.
func (r *readable) covers(tok *InstallationToken, now time.Time) bool {
	if len(tok.Repositories) != 1 || len(tok.Permissions) == 0 || !tok.ExpiresAt.After(now) {
		return false
	}
	repo := tok.Repositories[0]
	if repo.ID != r.repo.ID || !strings.EqualFold(repo.FullName, r.repo.FullName) || (repo.Private && !r.repo.Private) {
		return false
	}
	for right, level := range tok.Permissions {
		if level != "read" || !slices.Contains(r.rights, right) {
			return false
		}
	}
	return true
}

// endToken ends a token, trying three times. One that cannot be ended works until it expires.
func (s *Service) endToken(gh gitHub, tok *InstallationToken, pipeline string, repo int64) {
	waits := s.tools.waits
	if waits == nil {
		waits = []time.Duration{0, 2 * time.Second, 10 * time.Second}
	}
	var err error
	for _, wait := range waits {
		time.Sleep(wait)
		ctx, cancel := context.WithTimeout(context.Background(), revokeTimeout)
		err = gh.revoke(ctx, tok.Token)
		cancel()
		var ae *apiError
		if err == nil || (errors.As(err, &ae) && ae.Status == http.StatusUnauthorized) {
			return
		}
	}
	log.Warn().Err(err).Str("pipeline", pipeline).Int64("repository", repo).Time("expires", tok.ExpiresAt).Msg("Could not end the GitHub token of a tool call; it works until it expires")
}

// ToolRepositories implements githubconnect.ToolProvider.
func (s *Service) ToolRepositories(ctx context.Context, grant string) ([]githubconnect.ToolRepository, error) {
	_, gh, g, err := s.connected(ctx, grant)
	if err != nil {
		return nil, err
	}
	lookup, err := s.lookupToken(ctx, gh, grant, g)
	if err != nil {
		return nil, err
	}
	if !s.tools.mayLookUp(g.Installation, s.now()) {
		return nil, tooMany()
	}
	repos, err := gh.repositories(ctx, lookup)
	if err != nil {
		if e := mintError(err); e.Status != http.StatusBadGateway {
			return nil, e
		}
		return nil, noAnswer()
	}
	out := make([]githubconnect.ToolRepository, 0, len(repos))
	for _, r := range repos {
		if slices.Contains(g.Read, r.ID) {
			out = append(out, githubconnect.ToolRepository{ID: r.ID, Name: r.FullName, Private: r.Private})
		}
	}
	slices.SortFunc(out, func(a, b githubconnect.ToolRepository) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}
