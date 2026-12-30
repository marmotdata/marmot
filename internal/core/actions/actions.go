// Package actions runs plugin tools for people and for whatever acts for them: chat, MCP clients and tasks. A read runs at once. A write is planned, shown and run only once enough people have approved that exact change, and where it runs checks their approval again against its own policy before the plugin acts.
//
// It is the one approval path. What is particular to a caller, such as the people a task names or the target its alert was about, comes in through Rule and Guard.
//
// Everything fails closed. Without a hub, while actions are paused, with a tool switched off or changed since it was planned, nothing is planned or sent. A model names a tool and its parameters only: nothing it writes can approve, confirm or lower what an approval needs.
package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	defaultProposalTTL  = 24 * time.Hour
	defaultMaxPerOrigin = 3
	// approvalWindow is the longest an approval is collected over, the default max_age of a runner's policy; a runner that reports a shorter one shortens it.
	approvalWindow = 15 * time.Minute
	// maxApprovals bounds the approvals a rule may ask for, as many as one signed approval can name.
	maxApprovals = 8
	// maxReadOutput bounds what a read returns to its caller.
	maxReadOutput = 16 * 1024
	// executeTimeout bounds one execute, and finishTimeout recording how it ended, which has a limit of its own so an execute that used all of its time is still recorded.
	executeTimeout = pluginserve.ToolTimeout
	finishTimeout  = 30 * time.Second
	// executingStale is how long an action may sit executing before it is closed as outcome unknown: the replica that sent it went away.
	executingStale = 10 * time.Minute
)

// Hub is where tools run. pluginserve.Hub is the real one.
type Hub interface {
	PlanTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolPlan, *pluginserve.ToolReceipt, error)
	ExecuteTool(ctx context.Context, call pluginserve.ToolCall) (*pluginsdk.ToolResult, *pluginserve.ToolReceipt, error)
	ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error)
	SignApproval(call pluginserve.ToolCall, approval *pluginserve.Approval) error
}

var _ Hub = (*pluginserve.Hub)(nil)

// Switches says which tools people switched on for a pipeline. A pipeline whose own runner decides what it serves answers true for every tool, since the runner's report already leaves out the rest.
type Switches interface {
	ToolOn(ctx context.Context, pipeline, tool string) (bool, error)
}

// Guard is what a caller such as Tasks adds to the checks on its own actions, set for its kind of origin with SetGuard. A change can outlive the task and run it was made under, so p.TaskID and p.RunID may be empty where p.Origin still says task_run.
type Guard interface {
	// Allowed is asked before p is planned, approved, planned again, undone and sent. An error stops it and is shown to people.
	Allowed(ctx context.Context, p *Proposal) error
	// CheckPlan may refuse a plan for what it would act on, such as an object other than the one an alert was about.
	CheckPlan(ctx context.Context, p *Proposal, plan *Plan) error
	// Approvers returns which of p.Approvers still count, with a team that only partly does given as those of its members who do. Nobody else it returns counts, and an empty answer leaves p to those who may approve for its pipeline without being named. It is asked every time that matters, for changes that name someone and are not an undo.
	//
	// It reads through q, which is the transaction the answer decides something in, and locks nothing: that transaction already holds the change. For a list one answer serves every change that is alike, so it goes by p's origin, task, pipeline, source, action, risk, run_as, approvals_required and approvers alone; nothing else of p need be set.
	Approvers(ctx context.Context, q Queryer, p *Proposal) ([]ApproverRef, error)
}

// TaskReader is what the Guard for OriginTaskRun may also be, to say who may read everything a task did, such as its owner when it runs as a service account. That lets them see its changes and what happened to them, and gives them no say in one.
type TaskReader interface {
	MayReadTask(ctx context.Context, by auth.Principal, taskID string) (bool, error)
}

// Stopper is what the Guard for OriginTaskRun may also be, to stop what it runs when everything is stopped. StopAll runs inside the transaction that stops everything, before the log is locked, and must not write to the log.
type Stopper interface {
	StopAll(ctx context.Context, tx pgx.Tx) error
}

// ListGuard is what a Guard may also be, to answer for many changes at once without looking anything up more than once. What ForList returns is used for showing ps and is then thrown away: it never decides anything.
type ListGuard interface {
	ForList(ctx context.Context, ps []*Proposal) Guard
}

// Unguarded is the Guard of a caller with nothing to add, such as chat and MCP. Setting it says so on purpose, since a kind of origin with no guard is refused.
type Unguarded struct{}

func (Unguarded) Allowed(context.Context, *Proposal) error          { return nil }
func (Unguarded) CheckPlan(context.Context, *Proposal, *Plan) error { return nil }
func (Unguarded) Approvers(_ context.Context, _ Queryer, p *Proposal) ([]ApproverRef, error) {
	return p.Approvers, nil
}

// Announcer tells people about actions. Both calls are made after the change they tell of was saved, and neither can stop it.
type Announcer interface {
	// Waiting says p waits for one of userIDs.
	Waiting(ctx context.Context, p *Proposal, userIDs []string)
	// Ended says p was approved and did not end well.
	Ended(ctx context.Context, p *Proposal)
}

// TokenValidator is the part of auth.Service that proves a sign-in.
type TokenValidator interface {
	ValidateToken(ctx context.Context, token string) (*auth.Claims, error)
}

// Config is how actions run on this instance.
type Config struct {
	// ProposalTTL is how long a change waits for approval, a day when unset.
	ProposalTTL time.Duration
	// MaxPerOrigin is how many changes one chat turn, MCP call or task run may ask for, 3 when unset.
	MaxPerOrigin int
}

// Deps is what the service works with. DB, Hub, Switches, Tokens and OnBehalf are needed: without one of them whatever it decides is refused.
type Deps struct {
	DB       *pgxpool.Pool
	Hub      Hub
	Switches Switches
	Tokens   TokenValidator
	// OnBehalf reports whether the assistant made the request ctx belongs to with a person's sign-in. Nothing it does decides an action.
	OnBehalf func(ctx context.Context) bool
	// Bindings is needed for the pipelines Marmot runs itself, whose tools are refused without it.
	Bindings Bindings
	// Starting says about a pipeline whose tools nothing serves whether Marmot's own runner is to serve them, and whether it is about to. Optional: without it such a pipeline is taken to have its tools off.
	Starting func(ctx context.Context, pipeline string) (on, starting bool, err error)
	// SignsInAs says which subject a pipeline's tokens of Marmot's own identity carry and the plugin that sends them, both empty for a pipeline that signs in another way. Optional: without it a system that refuses such a token gets no advice.
	SignsInAs func(ctx context.Context, pipelineID string) (subject, pluginID string, err error)
	// ReadGap is what the settings of a pipeline Marmot runs itself lack for a tool to read anything, empty when nothing does. Optional: without it the plugin says so itself.
	ReadGap func(ctx context.Context, pipelineID, tool string) (plugin.ReadGap, error)
	// MayConnect fails for a read a pipeline's GitHub connection would give no token, with a *pipelinetools.Why where GitHub gave a reason. Beside no error, less is what the read has to do without. Optional: without it the runner says so once the call is made.
	MayConnect func(ctx context.Context, pipelineID, tool string, params map[string]any) (less *pipelinetools.Why, err error)
	// People says who may approve. Unset, it is the instance's own roles, teams and pipeline owners.
	People    People
	Announcer Announcer
	// ChatApprovals reports whether this instance lets people approve from chat. Unset, or when it fails, it does not. It is asked again while the change is locked, so it should answer quickly.
	ChatApprovals func(ctx context.Context) (bool, error)
}

// Service is the broker.
type Service struct {
	cfg  Config
	deps Deps
	db   *pgxpool.Pool
	now  func() time.Time

	guardMu sync.RWMutex
	guards  map[OriginKind]Guard
}

// NewService builds the broker. Until SetGuard has been called for a kind of origin, everything of that kind is refused.
func NewService(cfg Config, deps Deps) *Service {
	if cfg.ProposalTTL <= 0 {
		cfg.ProposalTTL = defaultProposalTTL
	}
	if cfg.MaxPerOrigin <= 0 {
		cfg.MaxPerOrigin = defaultMaxPerOrigin
	}
	if deps.People == nil {
		deps.People = RolePeople{}
	}
	return &Service{cfg: cfg, deps: deps, db: deps.DB, now: time.Now, guards: map[OriginKind]Guard{}}
}

// SetGuard sets the guard asked about every action of one kind of origin. It may be called after the service is in use, and once for each kind, so nothing can replace a guard with a looser one.
func (s *Service) SetGuard(kind OriginKind, g Guard) error {
	if _, err := parseOrigin(Origin(kind, "x")); err != nil {
		return err
	}
	if g == nil {
		return errors.New("a guard cannot be nil")
	}
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.guards[kind] != nil {
		return fmt.Errorf("%s already has a guard", kind)
	}
	s.guards[kind] = g
	return nil
}

// Statuses of a proposal.
const (
	StatusPending   = "pending"
	StatusApproving = "approving"
	StatusExecuting = "executing"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusStale     = "stale"
	StatusRejected  = "rejected"
	StatusExpired   = "expired"
	StatusRefused   = "refused"
	StatusUndone    = "undone"
)

// Statuses lists every status, in the order they are reported.
var Statuses = []string{
	StatusPending, StatusApproving, StatusExecuting, StatusSucceeded, StatusFailed,
	StatusStale, StatusRejected, StatusExpired, StatusRefused, StatusUndone,
}

func isOpen(status string) bool { return status == StatusPending || status == StatusApproving }

// Error codes a proposal can end with.
const (
	CodeRefused           = "refused"
	CodeStale             = "stale"
	CodeFailed            = "failed"
	CodeUnavailable       = "unavailable"
	CodeDefinitionChanged = "definition_changed"
	CodePluginOutdated    = "plugin_outdated"
	// CodeOutcomeUnknown and CodeReceiptUnverified both mean it may have run: no answer came back, or one nothing vouches for. Neither is ever sent again.
	CodeOutcomeUnknown    = "outcome_unknown"
	CodeReceiptUnverified = "receipt_unverified"
	// CodeStarting is a refusal that goes away by itself once the runner has started.
	CodeStarting = "starting"
	// codeInterrupted is how an outcome nobody knows was recorded before CodeOutcomeUnknown.
	codeInterrupted = "interrupted"
)

var (
	ErrUnavailable = errors.New("tools need plugin serving or the local runner, and both are off on this instance")
	ErrPaused      = errors.New("every agent and change is stopped for now")
	ErrToolOff     = pipelinetools.ErrToolOff
	ErrNotFound    = errors.New("change not found")
	// ErrClosed means the change is not waiting for a decision: it was decided, it ran or it expired.
	ErrClosed          = errors.New("this change is not waiting for approval")
	ErrAlreadyApproved = errors.New("you have already approved this change")
	ErrNotAllowed      = errors.New("you may not decide this change")
	// ErrNotSignedIn means the request did not come from a person's own sign-in: an API key, an app they connected, a service account or the assistant.
	ErrNotSignedIn = errors.New("only a person signed in to Marmot can decide this: an API key, a connected app or the assistant cannot")
	// ErrDecideInMarmot means a person in chat asked for what is only decided in Marmot itself.
	ErrDecideInMarmot = errors.New("open this change in Marmot to do that")
	// ErrReauthRequired means the change needs a sign-in within auth.RecentSignInWindow.
	ErrReauthRequired = errors.New("confirm it's you: this needs a sign-in within the last hour")
	// ErrConfirmTarget means a sole admin must type the target's name, Proposal.ConfirmName, exactly.
	ErrConfirmTarget = errors.New("type the target's name exactly as shown to approve this on your own")
	// ErrReasonRequired means whoever approves it has to say why, in their own words, since it goes round what manages its target.
	ErrReasonRequired = errors.New("say why this cannot wait for the usual way: it goes round what manages its target")
	// ErrNoFollowUp means nothing is left to do after the change.
	ErrNoFollowUp = errors.New("nothing is left to follow up on for this change")
	// ErrPlanAgain means what was planned no longer stands and the change must be planned again before anyone approves it.
	ErrPlanAgain = errors.New("this change must be planned again before it can be approved")
	// ErrPlanChanged means it was planned again after the person read it, so what they decided on is not what would run. It is an ErrPlanAgain: read it again, then decide.
	ErrPlanChanged     error = planChanged{}
	ErrNotPlannable          = errors.New("only a change that waits, was declined or whose target moved on can be planned again")
	ErrNotUndoable           = errors.New("this change cannot be undone")
	ErrBusy                  = errors.New("people's access is being changed right now: try again in a moment")
	ErrRunnerOffline         = errors.New("the runner for this pipeline is not connected, so nothing was approved: try again once it is back")
	ErrMissingAsset          = errors.New("asset not found")
	errSettingsMissing       = errors.New("the action settings row is missing")
)

type planChanged struct{}

func (planChanged) Error() string {
	return "this change was planned again since you read it: read it again before you decide"
}
func (planChanged) Unwrap() error { return ErrPlanAgain }

// Refusal is why a tool was not run or a change not made, in words that may be shown to the person and the model. Denied is set when asking again would be refused too, and Starting when the runner is about to be there and nothing else was in the way so far.
type Refusal struct {
	Message  string
	Denied   bool
	Starting bool
	// Outside is set when Message has words of the plugin or its runner in it, which may quote what the tool worked on.
	Outside bool
	// Declined is set when a person declined the same change before, so nobody was asked again.
	Declined bool
	// SignIn is set when the system did not accept the pipeline's own sign-in, for what whoever asked can do about it. Message has that in it once told has seen it.
	SignIn *pipelinetools.Why

	// starts is whose tools are starting, for Starting.
	starts string
	// forReader is Message for someone who may not manage pipelines, empty when it is the same.
	forReader string
}

func (r *Refusal) Error() string { return r.Message }

// told is err for by: a reason in the words they may hear, and a refused sign-in with what to do about it.
func told(err error, by auth.Principal) error {
	var r *Refusal
	if !errors.As(err, &r) {
		return pipelinetools.ToldTo(err, by)
	}
	out := *r
	if r.SignIn == nil {
		if r.forReader == "" || (by != nil && by.HasPermission("ingestion", "manage")) {
			return err
		}
		out.Message = r.forReader
		return &out
	}
	out.SignIn = r.SignIn.For(by)
	out.Message = out.SignIn.Error()
	return &out
}

func denied(format string, args ...any) error {
	return &Refusal{Denied: true, Message: fmt.Sprintf(format, args...)}
}

func refused(format string, args ...any) error {
	return &Refusal{Message: fmt.Sprintf(format, args...)}
}

// Author says who wrote a text.
type Author string

const (
	// AuthorModel is text a model wrote. It explains and never proves anything, and is shown as the model's words.
	AuthorModel  Author = "model"
	AuthorMarmot Author = "marmot"
)

// Reason is why a change was asked for, with who says so.
type Reason struct {
	Text      string `json:"text"`
	WrittenBy Author `json:"written_by"`
}

// Approver types.
const (
	ApproverUser = "user"
	ApproverTeam = "team"
)

// ApproverRef names a person or a team. Only Type and ID are saved; Name is filled in on read.
type ApproverRef struct {
	Type string `json:"type" enums:"user,team"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// RunAs is who an action acts as: whoever asked for it, or who their task runs as.
type RunAs struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Plan is what the plugin said a write would change.
type Plan struct {
	Target       string          `json:"target"`
	TargetKind   string          `json:"target_kind"`
	Summary      string          `json:"summary"`
	Diff         string          `json:"diff,omitempty"`
	Before       json.RawMessage `json:"before,omitempty" swaggertype:"object"`
	After        json.RawMessage `json:"after,omitempty" swaggertype:"object"`
	Precondition string          `json:"precondition"`
	// TargetCleaned is set when Target is not letter for letter what the plugin named, since that held what nobody can see or was too long.
	TargetCleaned bool     `json:"target_cleaned,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
}

// Result is what the plugin said a write did.
type Result struct {
	Target     string          `json:"target"`
	TargetKind string          `json:"target_kind"`
	Summary    string          `json:"summary"`
	Before     json.RawMessage `json:"before,omitempty" swaggertype:"object"`
	After      json.RawMessage `json:"after,omitempty" swaggertype:"object"`
	Warnings   []string        `json:"warnings,omitempty"`
	// Undo is the request that reverses the action, when the plugin returned one.
	Undo *UndoCall `json:"undo,omitempty"`
	// UndoDropped is why an undo the plugin did return is not kept.
	UndoDropped string `json:"undo_dropped,omitempty"`
}

// UndoCall is the inverse request a plugin returned.
type UndoCall struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params,omitempty" swaggertype:"object"`
}

// Approval is one person's approval.
type Approval struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	// Name is what the person is called now, or their username when they set no name or are gone.
	Name            string    `json:"name"`
	AuthenticatedAt time.Time `json:"authenticated_at"`
	ApprovedAt      time.Time `json:"approved_at"`
	// Reason is why they approved it, in their own words, when they said so.
	Reason string `json:"reason,omitempty"`

	digest []byte
}

// Account is a person's account as it stood when something was recorded.
type Account struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	// CreatedAt is when the account was made, so one made to give an approval stands out.
	CreatedAt time.Time `json:"created_at"`
	// ChangedAt is when a deactivated account last changed, which is when it was deactivated unless it was edited since.
	ChangedAt *time.Time `json:"changed_at,omitempty"`
}

// ApproverRecord is set for a destructive change, as things are now while it waits and as they were at the last approval once it does not. It is who could approve the change and how that moved between it first being planned and the last approval. Nothing here stops anyone: an admin can add or remove approvers, and this is where a reader sees that they did.
type ApproverRecord struct {
	WhenPlanned []Account `json:"when_planned"`
	Now         []Account `json:"now"`
	// Joined could not approve when it was first planned and can now. Left is the other way round.
	Joined []Account `json:"joined"`
	Left   []Account `json:"left"`
	// Deactivated would be approvers if their accounts were active.
	Deactivated []Account `json:"deactivated"`
	// Others are the active accounts that may not approve it, which is where someone who lost the role shows. It lists maxOthers of them, the newest first, and OtherCount counts them all.
	Others     []Account `json:"others"`
	OtherCount int       `json:"other_count"`
}

// Proposal is one write someone asked for: the record of the plan, the decisions and the outcome.
type Proposal struct {
	ID string `json:"id"`
	// TaskID and RunID are links only. Both are empty once the task or the run is gone, and TaskName is what the task was called when it asked.
	TaskID   string `json:"task_id,omitempty"`
	TaskName string `json:"task_name,omitempty"`
	RunID    string `json:"run_id,omitempty"`
	// Origin is what asked: chat_turn:<id>, mcp_call:<id> or task_run:<id>.
	Origin string `json:"origin"`
	// PipelineID is the pipeline, Source its name when the change was planned and Action the tool.
	PipelineID string `json:"pipeline_id,omitempty"`
	Source     string `json:"source"`
	Action     string `json:"action"`
	// ToolTitle is what the plugin called the tool when it was asked for, empty for a change from before titles were kept.
	ToolTitle      string         `json:"tool_title,omitempty"`
	Params         map[string]any `json:"params,omitempty" swaggertype:"object"`
	Risk           int            `json:"risk"`
	Reversibility  string         `json:"reversibility"`
	ManifestDigest string         `json:"manifest_digest"`
	RunAs          RunAs          `json:"run_as"`
	// Reason is marked with who wrote it: a model's words are shown as such and decide nothing.
	Reason        Reason          `json:"reason"`
	Target        string          `json:"target"`
	TargetKind    string          `json:"target_kind"`
	Summary       string          `json:"summary"`
	Plan          *Plan           `json:"plan,omitempty"`
	TriggerTarget json.RawMessage `json:"trigger_target,omitempty" swaggertype:"object"`
	Evidence      json.RawMessage `json:"evidence,omitempty" swaggertype:"array,object"`
	// Path is how it reaches its target: direct, change_source for a change to the repository the catalog says defines the asset ForTarget names, or break_glass for one made directly although something else manages the target. PathEvidence is what the catalog says manages either.
	Path         string     `json:"path,omitempty"`
	PathEvidence []Evidence `json:"path_evidence"`
	// TargetMRN is the asset the target is in the catalog, empty when that cannot be told.
	TargetMRN string `json:"target_mrn,omitempty"`
	ForTarget string `json:"for_target,omitempty"`
	// StandingRuleID is the rule it ran on, when somebody approved it in advance.
	StandingRuleID string `json:"standing_rule_id,omitempty"`
	Status         string `json:"status"`
	// ApprovalsRequired is how many different people must approve under ApprovalRule.
	ApprovalsRequired int `json:"approvals_required"`
	// ApprovalRule is none, approvers, two_people or sole_admin, or earlier for a change that ran before these rules.
	ApprovalRule string `json:"approval_rule"`
	// Approvers are the people and teams named to approve or, while it waits, those of them who still count. Empty means the pipeline's owner and the admins.
	Approvers []ApproverRef `json:"approvers"`
	// WaitsFor names the people whose approval it waits for now, apart from those who gave theirs. Empty once it is decided.
	WaitsFor []string `json:"waits_for,omitempty"`
	// Version names the plan someone is looking at. Approve takes it back, so nobody approves a plan they have not seen.
	Version        string          `json:"version"`
	ApproverRecord *ApproverRecord `json:"approver_record,omitempty"`
	// ApprovalReason says why somebody has to look at a change, whatever its tool needs and whoever approved it in advance.
	ApprovalReason string `json:"approval_reason,omitempty"`
	// ApprovalReasonRead is set when that is only what the agent's run read before it asked. An approval in advance then covers this exact change and no other.
	ApprovalReasonRead bool            `json:"approval_reason_read,omitempty"`
	Approvals          []Approval      `json:"approvals"`
	ProposedAt         time.Time       `json:"proposed_at"`
	ExpiresAt          time.Time       `json:"expires_at"`
	ApprovalExpiresAt  *time.Time      `json:"approval_expires_at,omitempty"`
	Result             *Result         `json:"result,omitempty"`
	PlanReceipt        json.RawMessage `json:"plan_receipt,omitempty" swaggertype:"object"`
	ExecuteReceipt     json.RawMessage `json:"execute_receipt,omitempty" swaggertype:"object"`
	ErrorCode          string          `json:"error_code,omitempty"`
	Error              string          `json:"error,omitempty"`
	// OutcomeUnknown is set when it may have run and nobody can say: look at the target.
	OutcomeUnknown bool `json:"outcome_unknown"`
	// UndoUnknown is set when an undo of it may have run and nobody can say.
	UndoUnknown bool   `json:"undo_unknown"`
	UndoOf      string `json:"undo_of,omitempty"`
	// UndoAskedBy is the name of whoever asked for this undo, who need not be who RunAs says the change it undoes was made as. It is empty once they are deleted, and UndoAskedByID still says who it was.
	UndoAskedBy   string `json:"undo_asked_by,omitempty"`
	UndoAskedByID string `json:"undo_asked_by_id,omitempty"`
	UndoneBy      string `json:"undone_by,omitempty"`
	// FollowUp is open once a break_glass change ran or may have run, until somebody says the same change was made where its target is defined, and then done.
	FollowUp  string `json:"follow_up,omitempty" enums:"open,done"`
	DecidedBy string `json:"decided_by,omitempty"`
	// DecidedByName is what whoever declined it is called now, or their username when they set no name or are gone.
	DecidedByName string `json:"decided_by_name,omitempty"`
	// Cancelled is set for a rejected change that whoever asked for it took back themselves, rather than one someone else declined. For an undo that is whoever asked for the undo. What an agent asked for nobody took back, so whoever it runs as declines it.
	Cancelled  bool       `json:"cancelled"`
	DecidedAt  *time.Time `json:"decided_at,omitempty"`
	ExecutedAt *time.Time `json:"executed_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// UndoWaiting is the change that would undo this one, while it waits or runs.
	UndoWaiting string `json:"undo_waiting,omitempty"`
	// Undoable says whether there is something to undo and no undo of it already. Can says whether whoever is looking may.
	Undoable bool `json:"undoable"`
	// NeedsRecentSignIn says approving it, or undoing it, needs a sign-in within the last hour.
	NeedsRecentSignIn bool `json:"needs_recent_sign_in"`
	// CanApprove says whether whoever is looking may approve it now.
	CanApprove bool `json:"can_approve"`
	// ConfirmName is what a sole admin must type to approve it, set only while that is what it waits for. It comes from the plugin's plan, never from what a model said.
	ConfirmName string `json:"confirm_name,omitempty"`

	// approvalsFloor is approvals_required as stored, which a sole admin's approval does not lower.
	approvalsFloor int
	planned        []Account
	// unopenable are the people it waits on who may not open it, set only while they are told of it.
	unopenable     []string
	approvalDigest []byte
	precondition   string
	actor          string
	// binding is what the pipeline pointed at when it was planned. Its hash goes to the runner and the database and nowhere else.
	binding *pluginserve.Binding
	// undoTaken is set for an undo when another of the same change waits, runs or has been done.
	undoTaken bool
	// once is set for a change that is not made while the same one waits; see waitingAlready.
	once bool
}

// OriginKind is the kind of what asked for p.
func (p *Proposal) OriginKind() OriginKind {
	kind, _ := parseOrigin(p.Origin)
	return kind
}

// AskedBy is who asked for p: the person who asked for an undo, and otherwise who it acts as.
func (p *Proposal) AskedBy() RunAs {
	if p.UndoAskedByID != "" {
		return RunAs{Type: ApproverUser, ID: p.UndoAskedByID, Name: p.UndoAskedBy}
	}
	return p.RunAs
}

// call is the proposal as it is sent to the runner.
func (p *Proposal) call() pluginserve.ToolCall {
	return pluginserve.ToolCall{
		Source: p.Source, ID: p.ID, ManifestDigest: p.ManifestDigest, Binding: p.binding,
		Request: pluginsdk.ToolRequest{Tool: p.Action, Params: p.Params, Identity: p.actor, Origin: p.Origin, Precondition: p.precondition},
	}
}

// Settings is the instance's switches for actions.
type Settings struct {
	Paused    bool   `json:"paused"`
	Reason    string `json:"reason"`
	UpdatedBy string `json:"updated_by"`
	// UpdatedByName is what they are called now, or their username.
	UpdatedByName string    `json:"updated_by_name,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
	// Available is false when nothing on this instance can run tools.
	Available bool `json:"available"`
}

// Settings returns the instance's switches.
func (s *Service) Settings(ctx context.Context) (*Settings, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	set.Available = s.deps.Hub != nil
	return set, nil
}

// Pause stops every agent and every action. What runs is stopped too, and a change its runner already has is called off, which may come too late for it. Waiting changes keep waiting. Stopping is always the safe way round, so whatever holds tool:manage may do it, a script with an API key included.
func (s *Service) Pause(ctx context.Context, by auth.Principal, reason string) (*Settings, error) {
	if by == nil || !by.HasPermission("tool", "manage") || s.assistantAsks(ctx) {
		return nil, ErrNotAllowed
	}
	if err := s.setPaused(ctx, true, cleanLine(reason, 500), by.AuditSubject(), s.now()); err != nil {
		return nil, err
	}
	return s.Settings(ctx)
}

// Resume lets actions run again. It takes a person signed in as themselves who may manage tools now, as an approval does.
func (s *Service) Resume(ctx context.Context, who Person, reason string) (*Settings, error) {
	if err := s.deciding(ctx, who); err != nil {
		return nil, err
	}
	ok, err := s.deps.People.Holds(ctx, s.db, ApproverUser, who.userID, "tool", "manage")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotAllowed
	}
	if err := s.setPaused(ctx, false, cleanLine(reason, 500), who.subject(), s.now()); err != nil {
		return nil, err
	}
	return s.Settings(ctx)
}

// allowed checks the instance's switches, before every read, plan, approval and execute.
func (s *Service) allowed(ctx context.Context) error {
	if s.deps.Hub == nil || s.deps.Switches == nil {
		return ErrUnavailable
	}
	set, err := s.settings(ctx)
	if err != nil {
		// A setting that cannot be read is one that may say paused.
		return err
	}
	if set.Paused {
		return ErrPaused
	}
	return nil
}

// mayRun is allowed, the tool's own switch and the caller's guard.
func (s *Service) mayRun(ctx context.Context, p *Proposal) error { return s.facts().mayRun(ctx, p) }

func (f *facts) mayRun(ctx context.Context, p *Proposal) error {
	if err := f.open(ctx); err != nil {
		return err
	}
	on, err := f.toolOn(ctx, p.Source, p.Action)
	if err != nil {
		return fmt.Errorf("reading which tools are switched on: %w", err)
	}
	if !on {
		return f.whyOff(ctx, p)
	}
	g, err := f.guard(p)
	if err != nil {
		return err
	}
	if err := g.Allowed(ctx, p); err != nil {
		return err
	}
	return f.refuseDenied(ctx, p)
}

func (s *Service) guard(p *Proposal) (Guard, error) {
	s.guardMu.RLock()
	defer s.guardMu.RUnlock()
	g := s.guards[p.OriginKind()]
	if g == nil {
		return nil, fmt.Errorf("%w: what asked for it is not available on this instance", ErrNotAllowed)
	}
	return g, nil
}

func (s *Service) checkPlan(ctx context.Context, p *Proposal, plan *Plan) error {
	g, err := s.guard(p)
	if err != nil {
		return err
	}
	return g.CheckPlan(ctx, p, plan)
}
