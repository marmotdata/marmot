// Package tasks is the agents Marmot runs. A task is one of them: a goal written as a prompt, completed in the background by an agent that works only through the catalog and governed queries.
//
// A task has no access of its own. Every run acts as the principal the task runs as, with that principal's access resolved afresh (see Access), so the catalog and the query service make the decisions they make for that principal anywhere else.
package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// ClientTask is the client recorded on a governed query a task made.
const ClientTask = "task"

// Trigger types. TriggerManual is a run somebody asked for, and the trigger of a task that runs only when somebody asks: it has no next run. TriggerEvent starts a run when something happens: a catalogue change, a pipeline finishing, a problem a runner's plugin reports or an alert.
const (
	TriggerOnce     = "once"
	TriggerSchedule = "schedule"
	TriggerEvent    = "event"
	TriggerManual   = "manual"
)

// Pipeline events from before one event carried how the run ended. Deprecated: accepted on input and mapped onto EventIngestionFinished.
const (
	legacyIngestionCompleted = "ingestion.completed"
	legacyIngestionFailed    = "ingestion.failed"
)

// Run statuses.
const (
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Run-as principal types.
const (
	RunAsUser           = "user"
	RunAsServiceAccount = "service_account"
)

// Failure codes a run can end with, beyond the agent's own.
const (
	CodeRunAsUnavailable = "run_as_unavailable"
	CodeInterrupted      = "interrupted"
	CodeLimitExceeded    = "limit_exceeded"
	CodeInternal         = agent.CodeInternal
	// CodeNotCompleted and CodeDeclined end a run whose agent handed in an explanation instead of an answer.
	CodeNotCompleted = "not_completed"
	CodeDeclined     = "declined"
	// CodeNoModel ends a run when no model is connected for tasks. The task is not paused: connecting one is enough.
	CodeNoModel = "no_model"
	// CodeModelUnavailable ends a run whose task names a model connection that no longer exists. The task is paused and never falls back to another model, which could send its data somewhere its owner chose to avoid.
	CodeModelUnavailable = "model_unavailable"
	// CodeToolsUnavailable ends a run that could not have a tool its agent uses, before anything is sent.
	CodeToolsUnavailable = "tools_unavailable"
	// CodeContextTooSmall ends a run whose instructions and tools do not fit the model's context window, before anything is sent.
	CodeContextTooSmall = "context_too_small"
	// CodeEventUndecided is a run that never started: Marmot could not read whether its event should start one.
	CodeEventUndecided = "event_undecided"
)

var (
	ErrNotFound      = errors.New("agent not found")
	ErrRunNotFound   = errors.New("run not found")
	ErrAlreadyExists = errors.New("an agent with this name already exists")
	// ErrRunFinished is returned when a finished run is cancelled.
	ErrRunFinished = errors.New("the run has already finished")
	// ErrRunAsNotAllowed is returned when the caller is a kind of principal a task cannot run as.
	ErrRunAsNotAllowed = errors.New("agents run as a person or a service account: sign in as one, or name a service account")
	// ErrNotRunAs is returned when someone other than the principal a task runs as asks to run or resume it. Saving the task makes it theirs.
	ErrNotRunAs = errors.New("only whoever this agent runs as can run or resume it: save it to make it run as you")
	// ErrNotOwner is returned to someone who may manage tasks but not change this one.
	ErrNotOwner = errors.New("only this agent's owner or an administrator can change it")
	// ErrNotReader is why someone is not shown what a task's runs found and did. Reading a run never fails with it: what they may not read is left out.
	ErrNotReader = errors.New("only the owner of this agent, the person it ran as and those who may read every agent's results can read what it found")
	// ErrServiceAccountForbidden is returned when the caller may not have a task run as the service account it names. Access.MayRunAs decides, and wraps it with why.
	ErrServiceAccountForbidden = errors.New("you may not run an agent as this service account")
	// ErrRunAsUnavailable means the principal a task runs as can no longer act: removed, deactivated or barred. Access.Resolve returns it only when that is certain, since a run that meets it pauses its task.
	ErrRunAsUnavailable = errors.New("run-as principal unavailable")
	// ErrSecretRefused is wrapped by the ValidationError for a name, description or prompt that looks like it holds a credential. Nothing of the task is stored.
	ErrSecretRefused = errors.New("the text looks like it holds a credential")
	// ErrNoModel is returned when someone asks for a run and no model is connected for tasks. A run that starts on its own fails with CodeNoModel instead.
	ErrNoModel = errors.New("no model is connected for agents: connect one, then try again")
	// ErrNoDefaultModel is ErrNoModel where models are connected and none is chosen for tasks, which takes choosing one rather than connecting one.
	ErrNoDefaultModel = fmt.Errorf("%w (models are connected, and none is chosen as the default)", ErrNoModel)
	// ErrNeedsSwitchingOn is returned when someone asks to run or resume a task that uses a pipeline's tool or event which is switched off. Task.NeedsSwitchingOn lists them.
	ErrNeedsSwitchingOn = errors.New("this agent uses tools or events that are switched off: switch them on for their pipelines, then resume it")
	// ErrAllStopped is returned when someone asks for a run while every agent is stopped.
	ErrAllStopped = errors.New("every agent is stopped on this instance: nothing runs until somebody lets them go on")
	// ErrPaused is returned when someone asks for a run of a task that is paused. Nothing of a paused task runs, whoever asks.
	ErrPaused = errors.New("this agent is paused: resume it first, then run it")
	// ErrModelRemoved is returned when someone asks to run or resume a task whose own model connection is gone.
	ErrModelRemoved = errors.New("the model this agent uses was removed: choose another for it first")
	// errPlanningRemoved and errFallbackRemoved are the same for the other models a task may name.
	errPlanningRemoved = fmt.Errorf("%w (it was the one that decides on its changes)", ErrModelRemoved)
	errFallbackRemoved = fmt.Errorf("%w (it was the one that takes over when the first fails)", ErrModelRemoved)
)

// Task list states.
const (
	StateActive = "active"
	StatePaused = "paused"
	// StateAttention is a task whose last finished run failed, or that Marmot paused.
	StateAttention = "attention"
	// StateRunning is a task with a run waiting to start or under way.
	StateRunning = "running"
)

// Task list orders.
const (
	SortName   = "name"
	SortRecent = "recent"
	// SortAttention puts what needs attention first, then what is running, then what runs soonest.
	SortAttention = "attention"
)

// ListCounts is how many tasks matching a list's filters, whatever its state filter, are in each state a list can narrow to.
type ListCounts struct {
	Attention int `json:"attention"`
	Running   int `json:"running"`
	Paused    int `json:"paused"`
}

// Owner is a principal whose tasks a list is narrowed to: the tasks that run as them or that they last saved.
type Owner struct {
	Type    string
	ID      string
	Subject string
}

// ListFilter narrows and orders a task list. Empty fields do not filter.
type ListFilter struct {
	Search  string
	Owner   *Owner
	Trigger string
	// Model keeps tasks that name this connection, whether to run on, to decide on changes or to fall back to. Those that follow a default do not name one.
	Model  string
	State  string
	Sort   string
	Limit  int
	Offset int
	// Repeating keeps tasks that run on their own (a schedule or catalog events) when true, and tasks that run once or when asked when false.
	Repeating *bool
	// Viewer adds the latest result, as an excerpt, of each task whose results they may read, so a list can show answers without opening every task. Nil leaves results out.
	Viewer auth.Principal
}

// Run list kinds.
const (
	// RunsProblems is runs that failed or only partly did the task.
	RunsProblems = "problems"
	// RunsChanges is runs that proposed a change.
	RunsChanges = "changes"
)

// RunFilter narrows and pages one task's runs. An empty Kind is every run.
type RunFilter struct {
	Kind   string
	Limit  int
	Offset int
}

// RunCounts is how many of a task's runs are of each kind a run list can narrow to.
type RunCounts struct {
	Problems int `json:"problems"`
	Changes  int `json:"changes"`
} // @name TaskRunCounts

// ResultFilter narrows the results feed.
type ResultFilter struct {
	Owner *Owner
	// Attention keeps only runs that are their task's latest finished run and failed: errors, declined and not completed.
	Attention bool
	Limit     int
	Offset    int
}

// ValidationError is a problem with a task definition the caller can fix.
type ValidationError struct {
	Field   string
	Message string
	// Err is the kind of problem, such as ErrSecretRefused, for callers that treat it apart from the rest. Usually nil.
	Err error
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

func (e *ValidationError) Unwrap() error { return e.Err }

// boundField is a field of one tool or source, whose place in the list means nothing to a person.
var boundField = regexp.MustCompile(`^(?:actions|sources)\[\d+\](?:\.([a-z_]+).*)?$`)

// Words is the problem as a person reads it: Field has the exact place for a client.
func (e *ValidationError) Words() string {
	m := boundField.FindStringSubmatch(e.Field)
	switch {
	case m == nil:
		return e.Error()
	case m[1] == "":
		return e.Message
	}
	return strings.ReplaceAll(m[1], "_", " ") + ": " + e.Message
}

func invalid(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}

// Trigger is what starts a task.
type Trigger struct {
	Type string `json:"type"`
	// RunAt is when a once task runs. Absent means when it is created.
	RunAt *time.Time `json:"run_at,omitempty"`
	// Cron is a five field expression, on the clock of TimeZone.
	Cron string `json:"cron,omitempty"`
	// TimeZone is the IANA time zone a schedule keeps to, such as Europe/London: 9:00 stays 9:00 there when the clocks change. Absent is UTC. Of a once task it only says whose clock its time is shown on.
	TimeZone string `json:"time_zone,omitempty"`
	// On says which events start an event task.
	On *EventTrigger `json:"on,omitempty"`
	// Repeat is whether the same problem reported again starts the task: every_time, or after_cooldown once CooldownSeconds have passed since it last did. Event tasks only.
	Repeat          string `json:"repeat,omitempty"`
	CooldownSeconds int    `json:"cooldown_seconds,omitempty"`
	// Concurrency is what an event does while a run waits or runs: coalesce into the waiting run, queue a run of its own (at most QueueLimit waiting), or ignore. Event tasks only.
	Concurrency string `json:"concurrency,omitempty"`
	QueueLimit  int    `json:"queue_limit,omitempty"`
	// Events and Filter are the catalogue event list from before event triggers named their source. Deprecated: accepted on input, mapped onto On, and never returned.
	Events []string     `json:"events,omitempty"`
	Filter *EventFilter `json:"filter,omitempty"`
} // @name TaskTrigger

// Words says what starts the task, to follow "It runs". Times are on the clock of its time zone.
func (t Trigger) Words() string {
	switch t.Type {
	case TriggerSchedule:
		return cronWords(t.Cron, t.TimeZone)
	case TriggerOnce:
		if t.RunAt != nil {
			_, loc, err := readZone(t.TimeZone)
			if err != nil {
				return "once, at " + t.RunAt.UTC().Format("2006-01-02 15:04 UTC")
			}
			return "once, at " + t.RunAt.In(loc).Format("2006-01-02 15:04 ") + zoneWords(t.TimeZone)
		}
		return "once"
	case TriggerEvent:
		if t.On == nil {
			return "when events arrive"
		}
		return t.On.words()
	}
	return "when a person asks"
}

// EventFilter is the deprecated filter for Trigger.Events.
type EventFilter struct {
	AssetTypes []string `json:"asset_types"`
	Providers  []string `json:"providers"`
	Pipelines  []string `json:"pipelines"`
} // @name TaskEventFilter

// RunAs is the principal a task acts as.
type RunAs struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
} // @name TaskRunAs

// TaskOwner is the person or service account a task belongs to.
type TaskOwner struct {
	Type string `json:"type" enums:"user,service_account"`
	ID   string `json:"id"`
	// Name is the person's or account's name now. Read only.
	Name string `json:"name,omitempty"`
} // @name TaskOwner

// is reports whether o is the owner with this type and id. No owner is nobody, and neither is an empty type or id.
func (o *TaskOwner) is(kind, id string) bool {
	return o != nil && kind != "" && id != "" && o.Type == kind && o.ID == id
}

// Limits bound one run.
type Limits struct {
	MaxSteps       int   `json:"max_steps"`
	MaxQueries     int   `json:"max_queries"`
	MaxRows        int   `json:"max_rows"`
	MaxTokens      int64 `json:"max_tokens"`
	TimeoutSeconds int   `json:"timeout_seconds"`
} // @name TaskLimits

// Task is a task definition.
type Task struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	Prompt         string  `json:"prompt"`
	Enabled        bool    `json:"enabled"`
	DisabledReason string  `json:"disabled_reason"`
	Trigger        Trigger `json:"trigger"`
	RunAs          RunAs   `json:"run_as"`
	// Owner is the person or service account that last saved the task, who may change it and read its results. A person also hears about it. Absent when their account was removed.
	Owner *TaskOwner `json:"owner,omitempty"`
	// ReportsTo is the person, team or chat channel told when a run finishes. Everyone in a channel sees the result, whatever else they may read in Marmot, unless the run read data marked sensitive: then the channel gets a link. Absent means its owner, whoever that is after the next save, and so does one whose account, team or channel was removed.
	ReportsTo *ReportsTo `json:"reports_to,omitempty"`
	// PostsReceived is set when whoever saved the task was told that it posts what starts it, such as a request to a webhook or why a pipeline failed, to the channel it reports to, and saved it so. Without it such a result stays in Marmot and the channel gets a link.
	PostsReceived bool `json:"posts_received"`
	// postsTo is the channel PostsReceived was chosen for, as ReportsTo.place. PostsReceived holds while they are the same.
	postsTo string
	// limitChanged says that a save changes what the task may spend, so LimitReachedUntil is saved with it.
	limitChanged bool
	// NeedsSwitchingOn is every tool and event the task uses that is switched off for its pipeline, worked out each time the task is read. A task saved while there are any is paused, and can be resumed once there are none.
	NeedsSwitchingOn []SwitchOn `json:"needs_switching_on,omitempty"`
	// PausedFor is what was switched off when the task was saved, which is why it is paused, with whether each is on now. Switching them on does not start it: someone resumes it. Empty when it is on or was paused for anything else.
	PausedFor []PausedFor `json:"paused_for,omitempty"`
	// ModelConnectionID is the model connection the task's owner chose. Empty follows the instance's default for tasks.
	ModelConnectionID string `json:"model_connection_id,omitempty"`
	// PlanningModelConnectionID is the connection that decides on the changes a run asks for. Empty follows the instance's default, and without one the run's own model decides.
	PlanningModelConnectionID string `json:"planning_model_connection_id,omitempty"`
	// FallbackModelConnectionID is the connection that takes over when the run's model fails. Empty is none, and there is no default.
	FallbackModelConnectionID string `json:"fallback_model_connection_id,omitempty"`
	// MonthlyBudgetUSD is the most its runs may spend on models in a calendar month, in UTC. Left out is no budget.
	MonthlyBudgetUSD *float64 `json:"monthly_budget_usd,omitempty" extensions:"x-nullable"`
	// LimitReachedUntil is when the task goes on by itself now that its monthly budget is spent, or what is left of it does not cover another call. Until then nothing starts a run of it, unless the budget is raised. Left out while it may run. Read only.
	LimitReachedUntil *time.Time `json:"limit_reached_until,omitempty"`
	// Month is what its runs used of models this month. Only on getTask, for callers who may read its results.
	Month *Month `json:"month,omitempty"`
	// Model is the name of the connection a run would use now, to show people. It is looked up on read and never saved, and is empty when there is none.
	Model string `json:"model,omitempty"`
	// PlanningModel and FallbackModel are the names of the connections those two ids name, empty when there is none or it is gone. Read only.
	PlanningModel string `json:"planning_model,omitempty"`
	FallbackModel string `json:"fallback_model,omitempty"`
	// AssetID is the Agent asset that stands for the task in the catalog (see Mirror). Empty until it has been made.
	AssetID string   `json:"asset_id,omitempty"`
	Sources []string `json:"sources"`
	Limits  Limits   `json:"limits"`
	// Actions are the reads and writes the task may use on served sources.
	Actions []ActionBinding `json:"actions"`
	// Reach summarises Actions for lists.
	Reach Reach `json:"reach"`
	// Systems are the plugins of the pipelines and query sources the task touches, for its logo: those its definition names and, for callers who may read task results, those its recent runs queried. Only on lists and getTask.
	Systems []System `json:"systems,omitempty"`
	// HeldEvents is how many events arrived in a flood and are held for a person to run or discard.
	HeldEvents int `json:"held_events"`
	// ActionsPaused stops the task observing and proposing, set by a person or by the circuit breaker, whose reason says why.
	ActionsPaused       bool       `json:"actions_paused"`
	ActionsPausedReason string     `json:"actions_paused_reason,omitempty"`
	ActionsPausedBy     string     `json:"actions_paused_by,omitempty"`
	ActionsPausedAt     *time.Time `json:"actions_paused_at,omitempty"`
	NextRunAt           *time.Time `json:"next_run_at,omitempty"`
	LastRun             *Run       `json:"last_run,omitempty"`
	// LatestResult is the most recent run that handed in a result, with the result, for callers who may read results.
	LatestResult *Run      `json:"latest_result,omitempty"`
	CreatedBy    string    `json:"created_by"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedBy    string    `json:"updated_by"`
	UpdatedAt    time.Time `json:"updated_at"`
} // @name Task

// Input is a task definition as a caller writes it.
type Input struct {
	// Name is optional on create: left empty, the task is named after its prompt. Left empty on update, the task keeps its name.
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Prompt      string  `json:"prompt"`
	Enabled     *bool   `json:"enabled"`
	Trigger     Trigger `json:"trigger"`
	// RunAsServiceAccountID makes the task run as a service account instead of the caller.
	RunAsServiceAccountID string `json:"run_as_service_account_id"`
	// ModelConnectionID picks the model connection the task runs on; empty follows the instance's default for tasks.
	ModelConnectionID string `json:"model_connection_id,omitempty"`
	// PlanningModelConnectionID picks the connection that decides on the changes a run asks for; empty follows the instance's default, and without one the run's own model decides.
	PlanningModelConnectionID string `json:"planning_model_connection_id,omitempty"`
	// FallbackModelConnectionID picks the connection that takes over when the run's model fails; empty is none.
	FallbackModelConnectionID string `json:"fallback_model_connection_id,omitempty"`
	// MonthlyBudgetUSD is the most the task's runs may spend on models in a calendar month, in UTC. It needs a price for every model the task may use. Left out is no budget.
	MonthlyBudgetUSD *float64 `json:"monthly_budget_usd,omitempty" extensions:"x-nullable"`
	// ReportsTo picks the person, team or chat channel told when a run finishes. Everyone in a channel sees the result, whatever else they may read in Marmot, unless the run read data marked sensitive: then the channel gets a link. Left out, it is the task's owner.
	ReportsTo *ReportsTo `json:"reports_to,omitempty"`
	// PostsReceived says that the person saving a task that is started by text from outside Marmot (a webhook, an alert, a plugin's event, a pipeline that failed) knows it is posted to the channel in ReportsTo. Left out, a task keeps what it had while its owner, what starts it and the channel stay the same.
	PostsReceived *bool    `json:"posts_received,omitempty"`
	Sources       []string `json:"sources"`
	Limits        Limits   `json:"limits"`
	// Actions replaces the task's action bindings; leaving it out removes them, so saving a task never keeps actions the saver did not see.
	Actions []ActionBinding `json:"actions"`
	// DraftID names the draft a new task was made from, for the action log. It changes nothing about the task, which is checked like any other.
	DraftID string `json:"draft_id,omitempty"`
} // @name TaskInput

// ReportsToChannel is a chat channel a team chose, beside ApproverUser and ApproverTeam, which are the other types of ReportsTo. Its id is that of the team's setting and not the platform's.
const ReportsToChannel = "channel"

// ReportsTo is the one person, team or chat channel a task's results are sent to. Being told that a run finished does not let anyone open the run in full, but everyone in a channel sees the result there.
type ReportsTo struct {
	Type string `json:"type" enums:"user,team,channel"`
	// ID is the person's or team's, or that of the channel a team set up for chat.
	ID string `json:"id"`
	// Name is the person's, team's or channel's name now. Read only.
	Name string `json:"name,omitempty"`
	// Provider is the chat platform a channel is on, and absent for a person or a team. Read only.
	Provider string `json:"provider,omitempty" enums:"slack,telegram,discord"`
	// place is where a channel is now: its connection and its id there. The team that set it up can change it, and ID then stays the same.
	place string
} // @name TaskReportsTo

// Kinds of SwitchOn.
const (
	SwitchTool    = "tool"
	SwitchTrigger = "trigger"
)

// SwitchOn is a pipeline's tool or trigger that a task uses and that is switched off. Saving a task never switches one on.
type SwitchOn struct {
	// Pipeline is the pipeline's name, as bindings and event triggers name it, and PipelineID its id.
	Pipeline   string `json:"pipeline"`
	PipelineID string `json:"pipeline_id"`
	Kind       string `json:"kind" enums:"tool,trigger"`
	Name       string `json:"name"`
	Title      string `json:"title,omitempty"`
} // @name TaskSwitchOn

// PausedFor is a tool or trigger that was switched off when the task using it was saved.
type PausedFor struct {
	SwitchOn
	// On is whether it is switched on now.
	On bool `json:"on"`
} // @name TaskPausedFor

// Run is one run of a task.
type Run struct {
	ID            string          `json:"id"`
	TaskID        string          `json:"task_id"`
	TaskName      string          `json:"task_name"`
	Status        string          `json:"status"`
	Trigger       string          `json:"trigger"`
	TriggerDetail json.RawMessage `json:"trigger_detail,omitempty" swaggertype:"object"`
	RequestedBy   string          `json:"requested_by"`
	RunAs         RunAs           `json:"run_as"`
	// Model is the model that answered, as its API names it.
	Model string `json:"model"`
	// ModelConnectionID and ModelConnectionName are the connection the run used, kept as they were then: the connection may since have been renamed or removed.
	ModelConnectionID   string `json:"model_connection_id,omitempty"`
	ModelConnectionName string `json:"model_connection_name,omitempty"`
	ErrorCode           string `json:"error_code"`
	Error               string `json:"error"`
	// Outcome is how the agent says the task went: completed, partial, not_completed, declined or, when it reports to a channel and had nothing new to tell it, nothing_found. Empty when it handed in nothing.
	Outcome string `json:"outcome"`
	// WaitsForApproval is whether a change the run asked for still waits for someone to approve it.
	WaitsForApproval bool `json:"waits_for_approval,omitempty"`
	// Excerpt is the start of the result as plain text, on lists, for callers who may read results.
	Excerpt string `json:"excerpt,omitempty"`
	// Knowledge is the knowledge the result rests on, kept beside the excerpt on lists, where the result itself is left out.
	Knowledge    []agent.KnowledgeUsed `json:"knowledge,omitempty"`
	Usage        agent.Usage           `json:"usage"`
	ScheduledFor time.Time             `json:"scheduled_for"`
	CreatedAt    time.Time             `json:"created_at"`
	StartedAt    *time.Time            `json:"started_at,omitempty"`
	FinishedAt   *time.Time            `json:"finished_at,omitempty"`
	// Result and Steps carry data the task read, so they are only returned to callers who may read task results.
	Result *agent.Result `json:"result,omitempty"`
	Steps  []Step        `json:"steps,omitempty"`

	// Models tells what the run used apart by the part of the work and the model. Only on getTaskRun, for callers who may read its result.
	Models []modelusage.ModelTotal `json:"models,omitempty"`
	// HeldClass is how sensitive what the run was told is, and HeldWhy names what made it so. Only on getTaskRun once the run ended, for callers who may read its result.
	HeldClass sensitivity.Class `json:"held_class,omitempty" swaggertype:"string" enums:"clean,untraced,unknown,sensitive"`
	HeldWhy   string            `json:"held_why,omitempty"`

	// Held is what the run's context held when it ended, which is as much as its result may hold. The zero value is a run nobody recorded that of, and counts as unknown.
	Held sensitivity.Held `json:"-"`

	cancelRequested bool
} // @name TaskRun

// Step is one entry in the record of what the agent did.
type Step struct {
	Seq        int             `json:"seq"`
	Kind       string          `json:"kind"`
	Tool       string          `json:"tool,omitempty"`
	Input      json.RawMessage `json:"input,omitempty" swaggertype:"object"`
	Summary    string          `json:"summary"`
	Status     string          `json:"status"`
	QueryID    string          `json:"query_id,omitempty"`
	DurationMS int             `json:"duration_ms"`
	CreatedAt  time.Time       `json:"created_at"`
	// Output is what an observation returned, bounded. It is untrusted text from the watched system.
	Output string `json:"output,omitempty"`
} // @name TaskRunStep

// Reasons a Capabilities is not enabled.
const (
	// ReasonNoModel is an instance with no model connected for tasks.
	ReasonNoModel = "no_model"
	// ReasonNoDefault is an instance with models connected and none chosen for tasks.
	ReasonNoDefault = "no_default"
	// ReasonModelUnavailable is an instance whose default model is connected but cannot be used, such as one whose stored key can no longer be read.
	ReasonModelUnavailable = "model_unavailable"
	// ReasonDisabled is an instance whose configuration switches tasks off.
	ReasonDisabled = "disabled"
)

// Capabilities is what this instance's tasks can do.
type Capabilities struct {
	// Enabled is true when a task could run now. Reason says why when it is false.
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty" enums:"no_model,no_default,model_unavailable,disabled"`
	// Model is the name of the default model connection for tasks.
	Model  string   `json:"model"`
	Events []string `json:"events"`
	// Actions is true when tasks can act here: plugin serving is on and the configuration does not switch actions off.
	Actions bool `json:"actions"`
	// AlertProviders lists the alerting systems an alert source can be.
	AlertProviders []string `json:"alert_providers"`
	Defaults       Limits   `json:"defaults"`
	Ceilings       Limits   `json:"ceilings"`
	// SensitiveDataBlocked is set when no connected model may receive sensitive data, so an agent that reads any stops there. Say so before an agent is saved.
	SensitiveDataBlocked bool `json:"sensitive_data_blocked,omitempty"`
	// SensitiveDataReason says what stops an agent then: sensitive for data marked so, and untraced when what a tool returned, an alert or a webhook said counts too, because it cannot be traced to the catalog.
	SensitiveDataReason string `json:"sensitive_data_reason,omitempty" enums:"sensitive,untraced"`
} // @name TaskCapabilities

// ActionBinding is one action a task may use. Reads (risk 0) are bound like writes, so a task observes only what it was given.
type ActionBinding struct {
	Source string `json:"source"`
	Action string `json:"action"`
	// Params narrows the manifest's parameters: allowed values, bounds. Never wider than the manifest; checked when the task is saved.
	Params map[string]ParamNarrowing `json:"params,omitempty"`
	// Approvals is how many distinct people must approve a write: at least what the runner's policy requires, and at least 2 for risk 3. Zero means the write runs without approval, which only a low risk write that can be undone may do, and only where the policy allows it; zero on any other write is lifted to its minimum. Always 0 for a read.
	Approvals int `json:"approvals"`
	// Approvers names who may approve the write: people and teams, any member of a team counting. Empty leaves it to the people who approve that source's changes by default, and a write that runs without approval still waits on someone when its run read sensitive data. Always empty for a read.
	Approvers []ApproverRef `json:"approvers"`
	// AnyTarget lets a run started by an alert act on any object within the binding's narrowed scope, not only the one the alert is about.
	AnyTarget bool `json:"any_target"`
	// Risk, Reversibility, Title and ManifestDigest are the manifest's when the task was saved. Read only.
	Risk           int    `json:"risk"`
	Reversibility  string `json:"reversibility"`
	Title          string `json:"title,omitempty"`
	ManifestDigest string `json:"manifest_digest"`
	// Provider is the plugin behind the source, for its logo, when known. Read only.
	Provider string `json:"provider,omitempty"`
} // @name TaskActionBinding

// Approver types.
const (
	ApproverUser = "user"
	ApproverTeam = "team"
)

// ApproverRef names a person or a team who may approve, in the shape owners take elsewhere. Only Type and ID are saved; the rest is filled in on read.
type ApproverRef struct {
	Type string `json:"type" enums:"user,team"`
	ID   string `json:"id"`
	// Name is the person's or team's name now. Read only.
	Name string `json:"name,omitempty"`
	// Username and ProfilePicture are a person's, for showing them. Read only.
	Username       string `json:"username,omitempty"`
	ProfilePicture string `json:"profile_picture,omitempty"`
} // @name TaskApprover

// ParamNarrowing narrows one parameter. Values applies to strings, enums, booleans ("true", "false") and whole numbers (in decimal); Min and Max to whole numbers.
type ParamNarrowing struct {
	Values []string `json:"values,omitempty"`
	Min    *int64   `json:"min,omitempty"`
	Max    *int64   `json:"max,omitempty"`
} // @name TaskActionParamNarrowing

// Reach is what a task can touch beyond the catalog, for lists.
type Reach struct {
	// Acts is true when the task may propose writes.
	Acts bool `json:"acts"`
	// Observes is true when the task may run reads on served sources.
	Observes bool `json:"observes"`
	// On lists the served sources its bindings name.
	On []string `json:"on"`
} // @name TaskReach

// System is a plugin a task or a suggestion touches, with the logo it is shown by.
type System struct {
	Plugin string `json:"plugin"`
	// Logo is the mm-provider-logo key: the icon the plugin's registry entry names, or its id.
	Logo string `json:"logo"`
} // @name TaskSystem

// EventTrigger says which events start a task.
type EventTrigger struct {
	// SourceKind is catalogue, pipelines, plugin or alert.
	SourceKind string `json:"source_kind"`
	// Plugin is the plugin a runner serves (kubernetes) for a plugin trigger, and the alerting system (alertmanager, grafana, datadog) for an alert trigger.
	Plugin string `json:"plugin,omitempty"`
	// Events are the events that count. A plugin event is a trigger the runner reports, alone (any condition) or as trigger/condition.
	Events []string `json:"events"`
	// Sources narrows a plugin or alert trigger to these runner sources or alert sources by name; empty means any of the plugin's or provider's.
	Sources []string `json:"sources"`
	Filter  Filters  `json:"filter"`
} // @name TaskEventTrigger

// Filters narrow an event trigger. A list that is set only matches events that carry one of its values.
type Filters struct {
	// Namespaces, Kinds and NamePrefix narrow a plugin's or an alert's target.
	Namespaces []string `json:"namespaces,omitempty"`
	Kinds      []string `json:"kinds,omitempty"`
	NamePrefix string   `json:"name_prefix,omitempty"`
	// Matchers narrow an alert by label; every one must match.
	Matchers []LabelMatcher `json:"matchers,omitempty"`
	// Severities keeps alerts whose severity label is one of these.
	Severities []string `json:"severities,omitempty"`
	// AssetTypes and Providers narrow catalogue events.
	AssetTypes []string `json:"asset_types,omitempty"`
	Providers  []string `json:"providers,omitempty"`
	// Pipelines and Result narrow pipeline events: empty Result is any.
	Pipelines []string `json:"pipelines,omitempty"`
	Result    string   `json:"result,omitempty"`
} // @name TaskEventFilters

// LabelMatcher matches one alert label: =, !=, =~ or !~, as Alertmanager's. A regular expression must match the whole value.
type LabelMatcher struct {
	Name  string `json:"name"`
	Op    string `json:"op"`
	Value string `json:"value"`

	re *regexp.Regexp
} // @name TaskAlertLabelMatcher

// triggerDetail is what started an event run, as stored.
type triggerDetail struct {
	Events []CatalogEvent `json:"events"`
	Alerts []*AlertEvent  `json:"alerts,omitempty"`
	// Alert is how a run recorded before coalescing carried its one alert.
	Alert   *AlertEvent `json:"alert,omitempty"`
	Dropped int         `json:"dropped,omitempty"`
	// Webhook is set once any event came to a webhook, one the run keeps no more of than its count included.
	Webhook bool `json:"webhook,omitempty"`
	// Fetched is Webhook for an alert Marmot read from an alerting system.
	Fetched bool `json:"fetched,omitempty"`
	// Filtered marks events already reduced to what the run-as principal may see. Unfiltered events are never returned, only counted.
	Filtered bool `json:"filtered,omitempty"`
}

// CatalogEvent is one catalog event that triggered a run.
type CatalogEvent struct {
	Type string `json:"type"`
	MRN  string `json:"mrn,omitempty"`
	// SourceMRN is the upstream end of a lineage edge; MRN is the downstream end.
	SourceMRN string `json:"source_mrn,omitempty"`
	Name      string `json:"name,omitempty"`
	Pipeline  string `json:"pipeline,omitempty"`
	// Result is how a pipeline run ended: succeeded or failed.
	Result string `json:"result,omitempty"`
	// Warnings is how many warnings a pipeline run that succeeded left, such as for a part of its source it could not read.
	Warnings int    `json:"warnings,omitempty"`
	Detail   string `json:"detail,omitempty"`
	// ViewerDetail is a pipeline run's error without its connection detail, which replaces Detail for a run-as principal that may view ingestion but not manage it. It never leaves the stored trigger: visibleEvents clears it.
	ViewerDetail string    `json:"viewer_detail,omitempty"`
	At           time.Time `json:"at"`
}
