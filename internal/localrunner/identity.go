package localrunner

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// callInFlight is the tool call the child asks for a token for, with the pipeline as it is now and as its tools are given it. The call must be in flight here, its tool still on, and the pipeline still the one it was sent for with the same name and settings. Any refusal is no.
func (r *Runner) callInFlight(ctx context.Context, take func([]byte) (pluginserve.ToolInFlight, bool), nonce []byte, no error) (pluginserve.ToolInFlight, *runs.Schedule, *pipeline, error) {
	var call pluginserve.ToolInFlight
	refuse := func(why any) (pluginserve.ToolInFlight, *runs.Schedule, *pipeline, error) {
		return call, nil, nil, fmt.Errorf("%w: %v", no, why)
	}
	if err := r.sup.mayRoute(); err != nil {
		return refuse(err)
	}
	call, ok := take(nonce)
	if !ok || call.Binding == nil {
		return refuse("it names no call in flight to one of Marmot's own pipelines, or asks too often")
	}
	schedule, err := r.opts.Schedules.GetSchedule(ctx, call.Binding.PipelineID)
	if errors.Is(err, runs.ErrScheduleNotFound) {
		return refuse(err)
	}
	if err != nil {
		return call, nil, nil, err
	}
	if schedule.Served() || schedule.Name != call.Source {
		return refuse("the pipeline was renamed or is served from outside Marmot since the call was sent")
	}
	if err := r.MayRunTool(ctx, call.Source, call.Tool); status.Code(err) == codes.PermissionDenied {
		return refuse(err)
	} else if err != nil {
		return call, nil, nil, err
	}
	p, err := r.pipelineFor(schedule, &pipelinetools.Settings{})
	if err != nil {
		return refuse(err)
	}
	now, err := r.bindingOf(p)
	if err != nil {
		return call, nil, nil, err
	}
	if !now.Equal(call.Binding) {
		return refuse("the pipeline's settings changed since the call was sent")
	}
	return call, schedule, p, nil
}

// mintIdentity mints a token for the tool call the child names by its nonce. All else comes from the call as this server sent it and the pipeline as it is now. Any refusal is errNoIdentity.
func (r *Runner) mintIdentity(ctx context.Context, hub *pluginserve.Hub, nonce []byte, audience string) (string, error) {
	call, schedule, p, err := r.callInFlight(ctx, hub.TakeToolInFlight, nonce, errNoIdentity)
	if err != nil {
		return "", err
	}
	bound := pluginsdk.Audience(p.Config)
	if bound == "" || bound != audience {
		return "", fmt.Errorf("%w: the token would be for another system than the pipeline's settings name", errNoIdentity)
	}
	token, err := runs.PipelineMinter(r.opts.Identity, schedule, workloadidentity.OperationTool, call.Actor)(ctx, bound)
	if err != nil {
		return "", err
	}
	r.minted.add(token)
	return token, nil
}

// mintConnection is mintIdentity for a pipeline that signs in through a connection. The token is for the one repository the call names and ends with the call. A call is given one at most.
func (r *Runner) mintConnection(ctx context.Context, hub *pluginserve.Hub, nonce []byte) (*pluginserve.ConnectionToken, error) {
	call, schedule, p, err := r.callInFlight(ctx, hub.TakeConnectionInFlight, nonce, errNoConnection)
	if err != nil {
		return nil, err
	}
	if p.connected == nil || r.opts.Connections == nil {
		return nil, fmt.Errorf("%w: the pipeline does not sign in through a connection", errNoConnection)
	}
	settings, err := r.tools.Get(ctx, schedule.ID)
	if err != nil {
		return nil, err
	}
	token, err := r.opts.Connections.ToolToken(ctx, p.connected, githubconnect.ToolCall{Pipeline: schedule.Name, Tool: call.Tool, Repo: call.Repo, Chosen: settings.PrivateRepos})
	if err != nil {
		return nil, err
	}
	// Known to whoever cleans the log before anyone else has it
	r.minted.addUntil(token.Value, token.ExpiresAt)
	if !call.WhenDone(token.Revoke) {
		token.Revoke()
		return nil, fmt.Errorf("%w: the call ended while its token was made", errNoConnection)
	}
	return &pluginserve.ConnectionToken{Value: token.Value, AppSlug: token.AppSlug}, nil
}

// MayConnect says why a call would be given no token, for a pipeline that signs in through a connection, or beside no error what it has to do without. For any other pipeline both are nil. The words for whoever asked are a *pipelinetools.Why.
func (r *Runner) MayConnect(ctx context.Context, pipelineID, tool string, params map[string]any) (*pipelinetools.Why, error) {
	schedule, err := r.opts.Schedules.GetSchedule(ctx, pipelineID)
	if err != nil || schedule.Served() || r.opts.Connections == nil {
		return nil, err
	}
	p, err := r.pipelineFor(schedule, &pipelinetools.Settings{})
	if err != nil || p.connected == nil {
		return nil, err
	}
	settings, err := r.tools.Get(ctx, schedule.ID)
	if err != nil {
		return nil, err
	}
	repo, _ := params["repo"].(string)
	about := pipelinetools.Why{Pipeline: schedule.Name, ID: schedule.ID, Tool: tool, Repo: repo}
	less, err := r.opts.Connections.CheckTool(ctx, p.connected, githubconnect.ToolCall{Pipeline: schedule.Name, Tool: tool, Repo: repo, Chosen: settings.PrivateRepos})
	if err != nil {
		return nil, pipelinetools.NoToken(err, about)
	}
	return pipelinetools.WithLess(less, about), nil
}

// ConnectionProblems says what is in the way of the reads that are on for a pipeline that signs in through a connection. found is what Repositories listed.
func (r *Runner) ConnectionProblems(ctx context.Context, schedule *runs.Schedule, settings *pipelinetools.Settings, found []githubconnect.ToolRepository) []*pipelinetools.Why {
	p, err := r.pipelineFor(schedule, &pipelinetools.Settings{})
	if err != nil || p.connected == nil || r.opts.Connections == nil {
		return nil
	}
	on := githubconnect.ToolsNow{Tools: settings.Tools}
	for _, f := range found {
		if f.Private && slices.Contains(settings.PrivateRepos, f.ID) {
			on.Chosen = append(on.Chosen, f)
		}
	}
	var out []*pipelinetools.Why
	for _, problem := range r.opts.Connections.ToolProblems(ctx, p.connected, on) {
		var why *pipelinetools.Why
		if errors.As(pipelinetools.NoToken(problem.Error, pipelinetools.Why{Pipeline: schedule.Name, ID: schedule.ID, Repo: problem.Repo}), &why) {
			out = append(out, why)
		}
	}
	return out
}

// Repositories lists what tools could read through a pipeline's connection. Its error is a *githubconnect.Error for a connection that gives none.
func (r *Runner) Repositories(ctx context.Context, schedule *runs.Schedule) ([]githubconnect.ToolRepository, error) {
	p, err := r.pipelineFor(schedule, &pipelinetools.Settings{})
	if err != nil {
		return nil, err
	}
	return r.ConnectionRepositories(ctx, p.connected)
}

// ConnectionRepositories is Repositories for the decrypted settings of a pipeline nobody has saved yet.
func (r *Runner) ConnectionRepositories(ctx context.Context, config map[string]any) ([]githubconnect.ToolRepository, error) {
	if r.opts.Connections == nil || config == nil {
		return nil, githubconnect.ErrNotAvailable
	}
	return r.opts.Connections.ToolRepositories(ctx, config)
}

// mintedTokens are the tokens the child was given that still work, so they can be taken out of its log: its plugins write there and the child knows a call's tokens only for that call.
type mintedTokens struct {
	mu     sync.Mutex
	tokens []mintedToken
	// now is the clock; nil is the real one.
	now func() time.Time
}

type mintedToken struct {
	// pattern finds the token by all but its signature, so also one whose end was cut off with the end of a long line.
	pattern *regexp.Regexp
	expires time.Time
}

// current drops the tokens that have expired and returns the time. The caller holds mu.
func (m *mintedTokens) current() time.Time {
	now := time.Now()
	if m.now != nil {
		now = m.now()
	}
	m.tokens = slices.DeleteFunc(m.tokens, func(t mintedToken) bool { return !now.Before(t.expires) })
	return now
}

func (m *mintedTokens) add(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	expires := m.current().Add(workloadidentity.TokenTTL)
	signed := token[:strings.LastIndex(token, ".")+1]
	if signed == "" {
		signed = token
	}
	m.tokens = append(m.tokens, mintedToken{regexp.MustCompile(regexp.QuoteMeta(signed) + `[\w-]*`), expires})
}

// addUntil is add for a GitHub token, which works until expires.
func (m *mintedTokens) addUntil(token string, expires time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.current()
	m.tokens = append(m.tokens, mintedToken{pluginserve.GitHubTokenPattern(token), expires})
}

func (m *mintedTokens) clean(s string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.current()
	for _, t := range m.tokens {
		s = t.pattern.ReplaceAllLiteralString(s, plugin.RedactedText)
	}
	return s
}

// SignsInAs is the subject a pipeline's tokens of Marmot's own identity carry, which the system it signs in to must trust, and the pipeline's plugin. Both are empty for a pipeline that signs in another way.
func (r *Runner) SignsInAs(ctx context.Context, pipelineID string) (subject, pluginID string, err error) {
	schedule, err := r.opts.Schedules.GetSchedule(ctx, pipelineID)
	if err != nil {
		return "", "", err
	}
	if r.opts.Identity == nil || !pipelinetools.SignsInWithMarmot(schedule) {
		return "", "", nil
	}
	return r.opts.Identity.PipelineSubject(schedule.Name, schedule.ID), schedule.PluginID, nil
}
