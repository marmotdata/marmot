package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Tasks that act. A task is bound to actions on pipelines whose tools Marmot's local runner or a runner elsewhere serves; the binding is the same either way. The agent may run the bound reads and propose the bound writes; a write runs only after enough people approve that exact change, and where it runs checks their approval again against its policy, with the same code, before the plugin acts. Approvals are Marmot-signed: Marmot enforces who may approve (tool:approve, tasks:read, a sign-in within the last five minutes, distinct people, two and never the run-as user for risk 3) and signs the result with its approval key; the runner re-checks the signature, the digest and the count of distinct approvers.
//
// Everything fails closed. Without plugin serving, with the instance or the task paused, with the configuration switch off, with a binding that no longer matches what the runner reports, or with a task saved to run as someone else since the proposal, nothing is planned or executed. The model names an action and parameters only; the binding decides whether they are allowed and the alert decides what they may act on.

// ActionHub is what Tasks acts through: it sends each tool to the runner that serves its source.
type ActionHub interface {
	PlanTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error)
	ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error)
	ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error)
	SubscribeTriggers(fn pluginserve.TriggerSubscriber) (unsubscribe func())
	// SignApproval signs approval for call with Marmot's approval key.
	SignApproval(call pluginserve.ToolCall, approval *pluginserve.Approval) error
}

// ActionsConfig is how actions run on this instance.
type ActionsConfig struct {
	// Disabled switches every action off, whatever the instance setting says: the switch for an operator who cannot reach the UI.
	Disabled bool
	// MaxProposalsPerRun bounds the proposals one run may make.
	MaxProposalsPerRun int
	// ProposalTTL is how long a proposal waits for approval.
	ProposalTTL time.Duration
	// BreakerThreshold is how many times a target may fire again within the cooldown after a successful action before the task's actions pause.
	BreakerThreshold int
	// WebhookBaseURL is the URL webhooks are reached at, without a path.
	WebhookBaseURL string
}

// Defaults for actions.
const (
	defaultMaxProposalsPerRun = 3
	defaultProposalTTL        = 24 * time.Hour
	defaultBreakerThreshold   = 2
	// approvalWindow is the longest an approval may be collected over: the default max_age of a runner's approvals policy, so an approval Marmot accepts is never one a runner refuses for its age.
	approvalWindow = 15 * time.Minute
	// StepUpWindow is how recently a person must have signed in to approve or undo an action that NeedsRecentSignIn: such an approval is their decision now, not a session left open.
	StepUpWindow = auth.RecentSignInWindow
	// maxApprovers bounds the approvals a binding may require.
	maxApprovals = 8
)

// Proposal statuses.
const (
	ProposalPending   = "pending"
	ProposalApproving = "approving"
	ProposalExecuting = "executing"
	ProposalSucceeded = "succeeded"
	ProposalFailed    = "failed"
	ProposalStale     = "stale"
	ProposalRejected  = "rejected"
	ProposalExpired   = "expired"
	ProposalRefused   = "refused"
	ProposalUndone    = "undone"
)

// ProposalStatuses lists every proposal status, in the order the API reports them.
var ProposalStatuses = []string{
	ProposalPending, ProposalApproving, ProposalExecuting, ProposalSucceeded, ProposalFailed,
	ProposalStale, ProposalRejected, ProposalExpired, ProposalRefused, ProposalUndone,
}

// Error codes a proposal can end with.
const (
	ActionCodeRefused           = "refused"
	ActionCodeStale             = "stale"
	ActionCodeFailed            = "failed"
	ActionCodeReceiptUnverified = "receipt_unverified"
	ActionCodeDefinitionChanged = "definition_changed"
	ActionCodeUnavailable       = "unavailable"
)

var (
	// ErrActionsUnavailable means the instance does not serve plugins, so there is no runner to act through.
	ErrActionsUnavailable = errors.New("actions need plugin serving, which is off on this instance")
	// ErrActionsDisabled means the configuration switches actions off.
	ErrActionsDisabled = errors.New("actions are switched off in this instance's configuration")
	// ErrActionsPaused means an administrator paused every task's actions.
	ErrActionsPaused = errors.New("actions are paused on this instance")
	// ErrTaskActionsPaused means the task's own actions are paused.
	ErrTaskActionsPaused  = errors.New("this task's actions are paused")
	ErrProposalNotFound   = errors.New("proposal not found")
	ErrProposalClosed     = errors.New("the proposal is not waiting for approval")
	ErrAlreadyApproved    = errors.New("you have already approved this proposal")
	ErrApproverNotAllowed = errors.New("you may not approve this proposal")
	// ErrReauthRequired means the action needs a sign-in within StepUpWindow and the person's is older, or the request was not made with a sign-in at all.
	ErrReauthRequired  = errors.New("confirm it's you: this needs a sign-in within the last hour")
	ErrNotUndoable     = errors.New("this action cannot be undone")
	ErrNotReplannable  = errors.New("only a stale or waiting proposal can be planned again")
	ErrSourceNotServed = errors.New("no runner has reported actions or triggers for this source")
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

// ProposalPlan is what the runner said a write would change.
type ProposalPlan struct {
	Target       string          `json:"target"`
	TargetKind   string          `json:"target_kind"`
	Summary      string          `json:"summary"`
	Diff         string          `json:"diff,omitempty"`
	Before       json.RawMessage `json:"before,omitempty" swaggertype:"object"`
	After        json.RawMessage `json:"after,omitempty" swaggertype:"object"`
	Precondition string          `json:"precondition"`
	Warnings     []string        `json:"warnings,omitempty"`
} // @name TaskProposalPlan

// ProposalResult is what the runner said a write did.
type ProposalResult struct {
	Target     string          `json:"target"`
	TargetKind string          `json:"target_kind"`
	Summary    string          `json:"summary"`
	Before     json.RawMessage `json:"before,omitempty" swaggertype:"object"`
	After      json.RawMessage `json:"after,omitempty" swaggertype:"object"`
	Warnings   []string        `json:"warnings,omitempty"`
	// Undo is the request that would reverse the action, when the plugin returned one; undoing it is a new proposal, approved like any write.
	Undo *ProposalUndo `json:"undo,omitempty"`
} // @name TaskProposalResult

// ProposalUndo is the inverse request a plugin returned.
type ProposalUndo struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params,omitempty" swaggertype:"object"`
} // @name TaskProposalUndo

// ProposalApproval is one person's approval.
type ProposalApproval struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	// AuthenticatedAt is when they had last signed in: within StepUpWindow of ApprovedAt when the action NeedsRecentSignIn.
	AuthenticatedAt time.Time `json:"authenticated_at"`
	ApprovedAt      time.Time `json:"approved_at"`
} // @name TaskProposalApproval

// Proposal is one write a task proposed: the action record.
type Proposal struct {
	ID       string `json:"id"`
	TaskID   string `json:"task_id"`
	TaskName string `json:"task_name"`
	RunID    string `json:"run_id,omitempty"`
	Source   string `json:"source"`
	Action   string `json:"action"`
	// ToolTitle is the action's title as the task's binding recorded it, and Provider and ProviderName the plugin behind the source, so people read "Post a report on Discord" rather than ids. Each is empty when unknown.
	ToolTitle    string `json:"tool_title,omitempty"`
	Provider     string `json:"provider,omitempty"`
	ProviderName string `json:"provider_name,omitempty"`
	// Params, Plan details, Evidence, Result details and the receipts can quote what the task read, so they are returned only to callers who may read task results.
	Params         map[string]any     `json:"params,omitempty" swaggertype:"object"`
	Risk           int                `json:"risk"`
	Reversibility  string             `json:"reversibility"`
	ManifestDigest string             `json:"manifest_digest"`
	RunAs          RunAs              `json:"run_as"`
	Reason         string             `json:"reason,omitempty"`
	Target         string             `json:"target"`
	TargetKind     string             `json:"target_kind"`
	TriggerTarget  *agent.AlertTarget `json:"trigger_target,omitempty"`
	Summary        string             `json:"summary"`
	Plan           *ProposalPlan      `json:"plan,omitempty"`
	Evidence       []agent.Evidence   `json:"evidence,omitempty"`
	EvidenceSteps  []Step             `json:"evidence_steps,omitempty"`
	// EvidenceSources names the sources the evidence steps read, by their plugin and the titles of their reads, so the evidence reads in words. Returned with the evidence.
	EvidenceSources   map[string]SourceLabel `json:"evidence_sources,omitempty"`
	Status            string                 `json:"status"`
	ApprovalsRequired int                    `json:"approvals_required"`
	// Approvers are who the proposal waits on: the people and teams its binding named when it was proposed.
	Approvers []ApproverRef `json:"approvers"`
	// ApprovalReason says why a write its binding lets run without approval waited for approval after all, such as "Read customers.email". Empty otherwise.
	ApprovalReason    string             `json:"approval_reason,omitempty"`
	Approvals         []ProposalApproval `json:"approvals"`
	ProposedAt        time.Time          `json:"proposed_at"`
	ExpiresAt         time.Time          `json:"expires_at"`
	ApprovalExpiresAt *time.Time         `json:"approval_expires_at,omitempty"`
	Result            *ProposalResult    `json:"result,omitempty"`
	PlanReceipt       json.RawMessage    `json:"plan_receipt,omitempty" swaggertype:"object"`
	ExecuteReceipt    json.RawMessage    `json:"execute_receipt,omitempty" swaggertype:"object"`
	ErrorCode         string             `json:"error_code,omitempty"`
	Error             string             `json:"error,omitempty"`
	UndoOf            string             `json:"undo_of,omitempty"`
	UndoneBy          string             `json:"undone_by,omitempty"`
	// Undoable is true for a succeeded action whose plugin returned an undo and whose manifest says it is reversible.
	Undoable   bool       `json:"undoable"`
	DecidedBy  string     `json:"decided_by,omitempty"`
	DecidedAt  *time.Time `json:"decided_at,omitempty"`
	ExecutedAt *time.Time `json:"executed_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// CanApprove says whether the caller may approve it now.
	CanApprove bool `json:"can_approve"`
	// NeedsRecentSignIn says approving it, or undoing it once it has run, needs a sign-in within StepUpWindow.
	NeedsRecentSignIn bool `json:"needs_recent_sign_in"`

	approvalDigest []byte
	precondition   string
	actor          string
	origin         string
} // @name TaskProposal

// SourceLabel is how a source and its actions read to people.
type SourceLabel struct {
	Provider     string `json:"provider,omitempty"`
	ProviderName string `json:"provider_name,omitempty"`
	// Actions maps each action the task is bound to on the source to its title.
	Actions map[string]string `json:"actions"`
} // @name TaskSourceLabel

// ProposalFilter narrows a proposal list.
type ProposalFilter struct {
	TaskID string
	Status []string
	// Search matches the summary or the target.
	Search string
	// WaitingFor keeps the open proposals the user may approve.
	WaitingFor *Approver
	Limit      int
	Offset     int
}

// Approver is a person who may approve: a user holding tool:approve and tasks:read. Service accounts never approve: an approval is a person's.
type Approver struct {
	UserID   string
	Username string
}

// ActionSettings is the instance's action switches.
type ActionSettings struct {
	// Paused is the administrator's switch.
	Paused    bool      `json:"paused"`
	Reason    string    `json:"reason"`
	UpdatedBy string    `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
	// DisabledByConfig is the configuration switch, which wins.
	DisabledByConfig bool `json:"disabled_by_config"`
	// Available is false when the instance does not serve plugins.
	Available bool `json:"available"`
	// ApprovalTrust is how runners trust approvals: marmot, Marmot-signed.
	ApprovalTrust      string `json:"approval_trust"`
	StepUpSeconds      int    `json:"step_up_seconds"`
	MaxProposalsPerRun int    `json:"max_proposals_per_run"`
	ProposalTTLSeconds int    `json:"proposal_ttl_seconds"`
	ApprovalWindowSecs int    `json:"approval_window_seconds"`
	BreakerThreshold   int    `json:"breaker_threshold"`
} // @name TaskActionSettings

// actionsAllowed is the kill switch check, made before every plan, execute and observe and in the trigger path. t may be nil for the instance only.
func (s *Service) actionsAllowed(ctx context.Context, t *Task) error {
	if s.hub == nil {
		return ErrActionsUnavailable
	}
	if s.cfg.Actions.Disabled {
		return ErrActionsDisabled
	}
	set, err := s.store.actionSettings(ctx)
	if err != nil {
		// A setting that cannot be read is a setting that may say paused.
		return fmt.Errorf("reading the action settings: %w", err)
	}
	if set.Paused {
		return ErrActionsPaused
	}
	if t != nil && t.ActionsPaused {
		return ErrTaskActionsPaused
	}
	return nil
}

// ActionSettings returns the instance's action switches.
func (s *Service) ActionSettings(ctx context.Context) (*ActionSettings, error) {
	set, err := s.store.actionSettings(ctx)
	if err != nil {
		return nil, err
	}
	set.DisabledByConfig = s.cfg.Actions.Disabled
	set.Available = s.hub != nil
	set.ApprovalTrust = pluginserve.ApprovalTrustMarmot
	set.StepUpSeconds = int(StepUpWindow.Seconds())
	set.ApprovalWindowSecs = int(approvalWindow.Seconds())
	set.MaxProposalsPerRun = s.cfg.Actions.MaxProposalsPerRun
	set.ProposalTTLSeconds = int(s.cfg.Actions.ProposalTTL.Seconds())
	set.BreakerThreshold = s.cfg.Actions.BreakerThreshold
	return set, nil
}

// SetActionsPaused pauses or resumes every task's actions. Pausing does not touch proposals: they wait, and nothing runs until actions resume.
func (s *Service) SetActionsPaused(ctx context.Context, actor Actor, paused bool, reason string) (*ActionSettings, error) {
	reason = truncate(sanitizeLine(reason), 500)
	if err := s.store.setActionSettings(ctx, paused, reason, actor.name(), s.now()); err != nil {
		return nil, err
	}
	return s.ActionSettings(ctx)
}

// PauseTaskActions pauses one task's actions. The task keeps running and answering; it only stops proposing and observing.
func (s *Service) PauseTaskActions(ctx context.Context, actor Actor, id, reason string) (*Task, error) {
	if _, err := s.toChange(ctx, actor, id); err != nil {
		return nil, err
	}
	reason = truncate(sanitizeLine(reason), 500)
	if reason == "" {
		reason = "Paused by " + actor.name() + "."
	}
	if err := s.store.setTaskActionsPaused(ctx, id, true, reason, actor.name(), "actions_paused", s.now()); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// ResumeTaskActions lets a task act again, including after the circuit breaker paused it.
func (s *Service) ResumeTaskActions(ctx context.Context, actor Actor, id string) (*Task, error) {
	if _, err := s.toChange(ctx, actor, id); err != nil {
		return nil, err
	}
	if err := s.store.setTaskActionsPaused(ctx, id, false, "", actor.name(), "actions_resumed", s.now()); err != nil {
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
