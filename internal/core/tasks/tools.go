package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Tasks that act. A task is bound to tools of pipelines whose tools Marmot's local runner or a runner elsewhere serves; the binding is the same either way. The agent may run the bound reads and ask for the bound changes, and it does both through the actions service, the one way anything is run here: that service plans the change, decides who may approve it, runs it once and keeps the record. A task never approves, resumes or undoes anything, and there is nothing here that could.
//
// What this package adds is what only it knows: what the task is bound to and how far each binding is narrowed, whether the task is paused, who it runs as, what its run read and what started it. Everything fails closed. Without the actions service, with the instance or the task paused, with a binding that no longer matches what the runner reports or with a task saved to run as someone else, nothing is planned or run.

// Actions is the part of the actions service tasks use. None of it can approve, undo or resume.
type Actions interface {
	Propose(ctx context.Context, req actions.Request) (*actions.Outcome, error)
	Get(ctx context.Context, by auth.Principal, id string) (*actions.Proposal, error)
	List(ctx context.Context, by auth.Principal, f actions.Filter) ([]*actions.Proposal, int, error)
	Settings(ctx context.Context) (*actions.Settings, error)
	Reachable(ctx context.Context, by auth.Principal, pipeline, tool string, rule actions.Rule) error
}

// Triggers is what tasks hear from the runners: what each reports it serves, and the events its triggers send. Nothing is run through it.
type Triggers interface {
	ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error)
	SubscribeTriggers(fn pluginserve.TriggerSubscriber) (unsubscribe func())
}

// ActionsConfig is how actions run on this instance.
type ActionsConfig struct {
	// MaxProposalsPerRun is how many changes a run is told it may ask for. The actions service counts them too, by its MaxPerOrigin, which should say the same.
	MaxProposalsPerRun int
	// BreakerThreshold is how many times a target may fire again within the cooldown after a successful action before the task's actions pause.
	BreakerThreshold int
	// WebhookBaseURL is the URL webhooks are reached at, without a path.
	WebhookBaseURL string
}

// Defaults for actions.
const (
	defaultMaxProposalsPerRun = 3
	defaultBreakerThreshold   = 2
	// maxApprovals bounds the approvals a binding may require.
	maxApprovals = 8
)

var (
	// ErrActionsUnavailable means the instance does not serve plugins, so there is no runner to act through.
	ErrActionsUnavailable = errors.New("nothing runs tools on this instance, so agents cannot act here")
	// ErrTaskActionsPaused means the task's own actions are paused.
	ErrTaskActionsPaused = errors.New("this agent's actions are paused")
	// ErrSourceNotServed means nothing can run a source's tools or triggers.
	ErrSourceNotServed = errors.New("nothing can run tools or triggers for this source")
	// ErrWebhookUnauthorised is the one answer for a request to no webhook and for one a webhook refuses, so that nobody learns which URLs exist.
	ErrWebhookUnauthorised = errors.New("there is no such webhook, or the request does not carry its secret or a valid signature")
	// ErrWebhookNotFound is ErrWebhookUnauthorised for a URL that is no webhook's, for Marmot's own use. Answer it as ErrWebhookUnauthorised, whose words it has.
	ErrWebhookNotFound = fmt.Errorf("%w", ErrWebhookUnauthorised)
	// ErrWebhookReplayed is a correctly signed request that was already accepted. Only someone holding a signed request can get it.
	ErrWebhookReplayed    = errors.New("this signed request was already received: sign each request with a new timestamp")
	ErrWebhookRateLimited = errors.New("too many requests to this webhook")
	ErrWebhookTooLarge    = fmt.Errorf("the request body is larger than %d KiB", MaxWebhookBody>>10)
	ErrWebhookNeedsKey    = errors.New("this sender signs with a secret Marmot has to keep encrypted, and no encryption key is configured: set server.encryption_key, then try again")
	// ErrAlertSourceAdminOnly is returned when someone who is not an administrator sets up, rotates or removes an alert source: each is a way into the whole instance.
	ErrAlertSourceAdminOnly = errors.New("only an administrator can set up or change alert sources and webhooks")
	// ErrAlertSourceNotFound means no alert source has that id.
	ErrAlertSourceNotFound = errors.New("alert source not found")
	// ErrAlertSourceExists means another alert source has the name.
	ErrAlertSourceExists = errors.New("an alert source with this name already exists")
)

// actionsAllowed is the kill switch check, made before every read and change and in the trigger path. t may be nil for the instance only. The actions service checks the instance's switches again itself, and asks the guard about the task.
func (s *Service) actionsAllowed(ctx context.Context, t *Task) error {
	if s.actions == nil {
		return ErrActionsUnavailable
	}
	set, err := s.actions.Settings(ctx)
	if err != nil {
		// A setting that cannot be read is a setting that may say paused.
		return fmt.Errorf("reading the action settings: %w", err)
	}
	switch {
	case !set.Available:
		return ErrActionsUnavailable
	case set.Paused:
		return actions.ErrPaused
	case t != nil && t.ActionsPaused:
		return ErrTaskActionsPaused
	}
	return nil
}

// PauseTaskActions pauses one task's actions. The task keeps running and answering; it only stops asking for changes and reading through its tools. Changes that already wait can no longer be approved until it resumes.
func (s *Service) PauseTaskActions(ctx context.Context, actor Actor, id, reason string) (*Task, error) {
	if _, err := s.toChange(ctx, actor, id); err != nil {
		return nil, err
	}
	reason = truncate(strings.TrimSpace(sanitizeLine(reason)), 500)
	if reason == "" {
		reason = "Paused by " + sanitizeLine(actor.Principal.DisplayName()) + "."
	}
	if err := s.store.setTaskActionsPaused(ctx, id, true, reason, actor.name(), EventTaskActionsPaused, s.now()); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// ResumeTaskActions lets a task act again, including after the circuit breaker paused it.
func (s *Service) ResumeTaskActions(ctx context.Context, actor Actor, id string) (*Task, error) {
	if _, err := s.toChange(ctx, actor, id); err != nil {
		return nil, err
	}
	if err := s.store.setTaskActionsPaused(ctx, id, false, "", actor.name(), EventTaskActionsResumed, s.now()); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// minApprovals is the fewest approvals a write may need: none for a bounded write that can be undone when the runner's policy asks for none, otherwise one person, two for risk 3, and never fewer than the policy asks for.
func minApprovals(risk int, reversibility string, policy int) int {
	if policy <= 0 && mayRunUnapproved(risk, reversibility) {
		return 0
	}
	n := max(1, policy)
	if risk >= int(pluginsdk.RiskDestructive) {
		n = max(n, 2)
	}
	return n
}

// mayRunUnapproved reports whether a write is the kind that may run without approval: bounded, and undoable.
func mayRunUnapproved(risk int, reversibility string) bool {
	return risk == int(pluginsdk.RiskBounded) && reversibility == string(pluginsdk.ReversibilityReversible)
}

// deliveryParam is the parameter a delivery's destination is named by.
const deliveryParam = "channel"

// isDelivery reports whether a write only delivers the task's result: a bounded write that can be undone, posting to the channel its binding pins to one value, so the model never chooses where it goes. The SDK has no marker for it, so it is read from the tool's risk and reversibility and a channel parameter the binding fixes. A delivery needs no approval by default where the runner's policy allows none, and of what its run read only sensitive catalogue data makes it wait.
func isDelivery(spec pluginsdk.ToolSpec, b ActionBinding) bool {
	if spec.Risk != pluginsdk.RiskBounded || spec.Reversibility != pluginsdk.ReversibilityReversible {
		return false
	}
	if !slices.ContainsFunc(spec.Params, func(p pluginsdk.ToolParam) bool { return p.Name == deliveryParam }) {
		return false
	}
	n, ok := b.Params[deliveryParam]
	return ok && len(n.Values) == 1 && n.Min == nil && n.Max == nil
}

// sanitizeLine keeps one line of printable text.
func sanitizeLine(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			out = append(out, ' ')
		case r < 0x20 || r == 0x7f:
		default:
			out = append(out, r)
		}
	}
	return string(out)
}
