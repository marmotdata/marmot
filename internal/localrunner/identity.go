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
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// mintIdentity mints a token for the tool call the child names by its nonce. All else comes from the call as this server sent it and the pipeline as it is now: the call must be in flight here, its tool still on, and the pipeline still the one it was sent for with the same name and settings. Any refusal is errNoIdentity.
func (r *Runner) mintIdentity(ctx context.Context, hub *pluginserve.Hub, nonce []byte, audience string) (string, error) {
	refuse := func(why any) (string, error) { return "", fmt.Errorf("%w: %v", errNoIdentity, why) }
	if err := r.sup.mayRoute(); err != nil {
		return refuse(err)
	}
	call, ok := hub.TakeToolInFlight(nonce)
	if !ok || call.Binding == nil {
		return refuse("it names no call in flight to one of Marmot's own pipelines, or asks too often")
	}
	schedule, err := r.opts.Schedules.GetSchedule(ctx, call.Binding.PipelineID)
	if errors.Is(err, runs.ErrScheduleNotFound) {
		return refuse(err)
	}
	if err != nil {
		return "", err
	}
	if schedule.Served() || schedule.Name != call.Source {
		return refuse("the pipeline was renamed or is served from outside Marmot since the call was sent")
	}
	if err := r.MayRunTool(ctx, call.Source, call.Tool); status.Code(err) == codes.PermissionDenied {
		return refuse(err)
	} else if err != nil {
		return "", err
	}
	p, err := r.pipelineFor(schedule, &pipelinetools.Settings{})
	if err != nil {
		return refuse(err)
	}
	now, err := r.bindingOf(p)
	if err != nil {
		return "", err
	}
	bound := pluginsdk.Audience(p.Config)
	if !now.Equal(call.Binding) || bound == "" || bound != audience {
		return refuse("the pipeline's settings changed since the call was sent, or the token would be for another system than theirs")
	}
	token, err := runs.PipelineMinter(r.opts.Identity, schedule, workloadidentity.OperationTool, call.Actor)(ctx, bound)
	if err != nil {
		return "", err
	}
	r.minted.add(token)
	return token, nil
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
