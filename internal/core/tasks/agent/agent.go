// Package agent is the harness a Marmot task runs in. It drives a model
// through a fixed set of read-only tools, enforces the task's limits, and
// accepts a result only when every number in it is read back from a query
// the run made.
//
// The harness holds no access of its own. Everything it can reach goes
// through a Backend, which the caller binds to the principal the task runs
// as. Nothing here talks to the catalog, a database or the network
// directly; the model is reached through a gate of package modelconn.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/sqlguard"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/rs/zerolog/log"
)

// Failure codes of a run.
const (
	CodeStepLimit   = "step_limit"
	CodeTokenLimit  = "token_limit"
	CodeTimeout     = "timeout"
	CodeCancelled   = "cancelled"
	CodeUntraceable = "untraceable_result"
	CodeNoResult    = "no_result"
	CodeRefused     = "model_refused"
	CodeModelError  = "model_error"
	CodeInternal    = "internal"
	// CodeModelBusy is a model too busy to answer, which asked for a
	// longer wait than a run waits for.
	CodeModelBusy = "model_busy"
	// CodeSensitiveData is a run that needed something its model may not have, with no other model to go on with.
	CodeSensitiveData = "sensitive_data"
	// CodeBudgetReached is a run whose next call the agent's monthly budget does not cover.
	CodeBudgetReached = "budget_reached"
	// CodeNoPrice is a run of an agent with a monthly budget whose model has no price to hold to it.
	CodeNoPrice = "no_price"
)

const (
	// maxToolOutputBytes bounds what one tool call puts in the context.
	maxToolOutputBytes = 24 * 1024
	// maxCellRunes bounds one cell of a query result.
	maxCellRunes = 400
	// maxMessageRunes bounds a model message kept in the run record.
	maxMessageRunes = 4000
	// maxResultAttempts is how many submissions a run may have refused.
	maxResultAttempts = 3
	// maxNudges is how often the model is reminded to submit.
	maxNudges = 2
	// contextFullOutput is the output, in tokens, under which a reply cut off by the limit is taken as the context being full rather than the model writing too much
	contextFullOutput = 200
)

// Limits bound one run.
type Limits struct {
	// MaxSteps is the number of model calls.
	MaxSteps int
	// MaxQueries is the number of governed queries that reach a source.
	MaxQueries int
	// MaxRows is the number of rows a query may return.
	MaxRows int
	// MaxTokens is the input plus output tokens across all model calls.
	MaxTokens int64
}

// Config is one run.
type Config struct {
	TaskName string
	// Goal is the task as its author wrote it.
	Goal string
	// Starts says what starts the task, to follow "It runs", for one that events start.
	Starts string
	// ByHand is set when a person started the run, on the last event that would have.
	ByHand bool
	// TriggerContext describes what started the run, when something in
	// the catalog did. It is shown to the model as data.
	TriggerContext string
	// MayRead reports whether a connection may be sent text that cannot be traced to the catalog. The plugin's words about a change are left out for one that may not, so that asking for a change does not end the run. Nil is any.
	MayRead func(ctx context.Context, connectionID string) bool
	// TriggerFrom says where TriggerContext came from. Unset, it cannot be traced.
	TriggerFrom sensitivity.Origin
	// Alerts are the cluster problems and alerts that started the run, when
	// any did: several when events were coalesced into one run.
	Alerts []*AlertContext
	// Actions is what the run may observe and propose, when its task is
	// bound to actions and the Backend is an ActionBackend.
	Actions *ActionsConfig
	// Quiet is set for an agent that reports to a channel: its run may hand in OutcomeNothingFound, which nobody is told of. Without it the model is told nothing of that outcome or of Last.
	Quiet bool
	// Last is the agent's last result with something to tell, so that a run can tell news from what was said before. Nil when there is none.
	Last *LastResult
	// NotApproved are the changes earlier runs asked for that people declined or left to expire, the newest first, and NotApprovedMore how many more there are.
	NotApproved     []NotApproved
	NotApprovedMore int
	Now             time.Time
	Limits          Limits
}

// LastResult is an earlier result of the same agent, which it wrote from data that run read. It is data to this run like any other, and as open or as confidential as what RunID read.
type LastResult struct {
	RunID string
	At    time.Time
	Text  string
	// Held is what that run held when it wrote it.
	Held sensitivity.Held
}

// NotApproved is a change an earlier run asked for that nobody approved. All but By and Why are names, numbers and states, and nothing in it is an email address.
type NotApproved struct {
	Action, Source string
	// Target is empty when it is more than a name.
	Target string
	// Params are what the change was given, Left out those that are more than a name or a number.
	Params  map[string]any
	LeftOut bool
	// By is who declined it, empty when it expired, and Why what they wrote about it.
	By, Why string
	At      time.Time
}

// Usage is what a run consumed.
type Usage struct {
	Steps        int   `json:"steps"`
	Queries      int   `json:"queries"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	// EstimatedCostUSD is what the tokens cost in US dollars, by the model's prices when the run ended. It is an estimate. It is absent until the run ends, and where the model has no prices.
	EstimatedCostUSD *float64 `json:"estimated_cost_usd,omitempty"`
	// CacheWriteTokens are the input tokens written to a prompt cache, which cost more. They are counted for the estimate alone and not kept, so a run cut short by a restart is priced without them.
	CacheWriteTokens int64 `json:"-"`
} // @name TaskUsage

// Failure is why a run produced no result.
type Failure struct {
	Code    string
	Message string
	// Err is what the model's client said when the model did not answer. It can name the server, so it is not for the record.
	Err error
}

func (f *Failure) Error() string { return f.Code + ": " + f.Message }

// Outcome is how a run ended: with a result or with a failure, and in
// both cases with what it used.
type Outcome struct {
	Result  *Result
	Failure *Failure
	Usage   Usage
	// Model is the model that last answered, as the API reported it, which
	// a gateway may have chosen; empty when no reply named one.
	Model string
	// Connection is the one that last answered or was last asked, empty when the run never had one.
	Connection modelconn.Connection
	// Held is what the run held when it ended: what its model was sent and what its tools returned.
	Held sensitivity.Held
	// Read is why what the run read cannot be shown clean, or empty. See ProposeCall.
	Read string
	// FellBack says that a fallback finished the run and why, and is empty when none did. A result already starts with it.
	FellBack string
}

type run struct {
	// session is the run's context on a model, behind the gate.
	session modelconn.Session
	// from says where what the call under way returned came from. It is untraced until the tool says otherwise.
	from sensitivity.Origin
	// returned is what the results of all calls so far hold, sent to the model or not: a result can take rows from a query no model has seen the answer of.
	returned sensitivity.Held
	// read is the same for what the run was told as it started and looked up, without its last result and what it was told of its own changes.
	read sensitivity.Held
	// fellBack says that a fallback took over and why.
	fellBack string
	cfg      Config
	backend  Backend
	rec      Recorder
	nonce    string
	usage    Usage
	// sent is about how many tokens the next model call resends: the prompt, the tools and the conversation so far. It is counted for servers that do not report what a call used.
	sent int64
	// unreported is set once a reply came without its usage.
	unreported bool
	model      string
	queries    map[string]*ranQuery
	allowed    *allowedNumbers
	// toldClaim is set once the model was told that its result claims a change nobody made.
	toldClaim bool
	// toldWeeks is set once the model was told that its result is not of whole weeks.
	toldWeeks bool
	// beyond is set once the run did something besides asking for its changes and seeing what they act on, or something it tried failed.
	beyond bool
	// currencies are those named in what the run was given and read, and weighs is set when that speaks of weights.
	currencies map[string]bool
	weighs     bool
	refused    int
	// knowledge is what read_knowledge returned, in the order it was read.
	knowledge []KnowledgeUsed
	// observations and proposals count the action tools' uses; handles maps
	// each query's and observation's handle to the step that recorded it,
	// which is all a proposal may cite as evidence.
	observations int
	proposals    int
	// declined counts those of proposals that a person had declined before, which nobody was asked about.
	declined int
	// asked is set once the run asked for a change, whatever came of it.
	asked bool
	// lost counts the changes the run asked for and was not told of whether they were accepted.
	lost int
	// told is the ids of the changes the run was told of.
	told    []string
	handles map[string]Evidence
	// lookups counts the uses of the other tools that look something up, whose handles are l1, l2 and so on.
	lookups int
	// failing are the calls of troubleTools that did not do what was asked and that no later call made up for.
	failing []attempt
}

// troubleTools are those whose failure is something to tell people of: a run that could not read what it was to watch has not found nothing.
var troubleTools = []string{toolRunQuery, toolPipelineRuns, toolObserve, toolProposeAction}

// workingTokens is the least room a run needs beside its instructions for the map of sources and its first tool results.
const workingTokens = 4000

// Needs is about how many tokens a run of cfg has to fit in its model's context window besides a reply: its instructions, tools and opening message, and room to work in. A window that cannot hold that ends the run before anything is sent.
func Needs(cfg Config) int {
	return llm.EstimateTokens(systemPrompt(cfg.Actions)+openingMessage(cfg, "", ""), runTools(cfg)) + workingTokens
}

// Run drives a model through cfg's task until it submits a result the
// harness accepts or a limit ends the run. Everything the model is sent goes
// through gate. open names the connections, the budget and who the run is for;
// what the model is told and the log are the harness's. ctx bounds the run in
// time: its deadline is the task's timeout and cancelling it cancels the run.
func Run(ctx context.Context, gate modelconn.Gate, open modelconn.Opening, backend Backend, rec Recorder, cfg Config) Outcome {
	// A task saved before credentials were refused may hold one. The model never sees it, so its digits are not the author's to repeat either.
	cfg.TaskName, cfg.Goal = llm.RedactSecrets(cfg.TaskName), llm.RedactSecrets(cfg.Goal)
	nonce, err := llm.NewNonce()
	if err != nil {
		return Outcome{Failure: &Failure{Code: CodeModelError, Message: "could not start the run"}}
	}
	r := &run{
		cfg:     cfg,
		backend: backend,
		rec:     rec,
		nonce:   nonce,
		queries: map[string]*ranQuery{},
		handles: map[string]Evidence{},
		allowed: newAllowedNumbers(cfg.Goal, cfg.TaskName, cfg.Now.Format("2006-01-02 15:04:05")),
	}
	if r.comparesWeeks() {
		// The days the result has to give are known here, so they pass as dates, and their numbers as nothing else
		for _, w := range lastWeeks(cfg.Now) {
			first, last, both := w.written()
			r.allowed.dates = append(r.allowed.dates, both, first, last)
		}
	}
	r.allowed.addTrusted(notApproved(cfg))
	r.readCurrency(strings.Join([]string{cfg.Goal, cfg.TaskName, cfg.TriggerContext, string(mustJSON(cfg.Alerts))}, "\n"))
	if _, ok := r.actionBackend(); !ok {
		// Without an ActionBackend nothing could serve the tools, so they
		// are not offered at all rather than offered and refused.
		r.cfg.Actions = nil
	}
	system, tools := systemPrompt(r.cfg.Actions), runTools(r.cfg)
	r.sent = int64(llm.EstimateTokens(system, tools))
	open.Use, open.Tools, open.Log = modelconn.UseAgent, tools, r
	// The names of the tools it may use are a plugin's
	open.System = []modelconn.Piece{{Text: system, From: FromCatalog}}
	var (
		res     *Result
		failure *Failure
		out     Outcome
	)
	if r.session, err = gate.Open(ctx, open); err != nil {
		if failure = r.contextFailure(ctx); failure == nil {
			failure = r.notAnswered(err)
		}
	} else {
		r.returned = sensitivity.Held{Class: sensitivity.Clean}
		r.read = r.returned
		// Caught here, so that what the run used, read and asked for is still told
		if fault.Try(fault.About{"task_id": open.Subject.TaskID, "run_id": open.Subject.RunID}, "A run of an agent failed", func() error {
			res, failure = r.loop(ctx)
			return nil
		}) != nil {
			res, failure = nil, &Failure{Code: CodeInternal, Message: "something went wrong inside Marmot, so this run was stopped"}
		}
		out.Connection, out.Held = r.session.Connection(), r.session.Holds().With(r.returned)
		out.Read = r.readWhy()
		r.session.Close(context.WithoutCancel(ctx))
	}
	if res != nil && r.fellBack != "" {
		res.Lead(r.fellBack)
	}
	if failure != nil {
		// The message is stored with the run and told to people, and may quote the model's server
		failure.Message = clean(failure.Message)
		r.note(ctx, StepError, failure.Message)
	}
	out.Result, out.Failure, out.Usage, out.Model, out.FellBack = res, failure, r.usage, r.model, r.fellBack
	return out
}

// How much of the data map the opening message carries: enough to show a
// small catalog whole, never so much that a large one crowds out the task.
const (
	mapSources         = 5
	mapTablesPerSource = 40
)

// dataMap lists the sources this run may query and their tables, through
// the same governed calls list_sources and list_tables make, so the agent
// starts knowing where the data is instead of having to find it. A source
// that cannot be listed is left out; the tools still work.
func (r *run) dataMap(ctx context.Context) string {
	acting := r.cfg.Actions.pipelines()
	sources, err := r.backend.ListSources(ctx)
	if err != nil {
		return ""
	}
	var b strings.Builder
	shownSources, shownTables := 0, 0
	for _, src := range sources {
		if shownSources == mapSources {
			fmt.Fprintf(&b, "(%d more sources; list_sources lists them all)\n", len(sources)-shownSources)
			break
		}
		tables, err := r.backend.ListTables(ctx, src.Name, "")
		if err != nil {
			continue
		}
		shownSources++
		names := make([]string, 0, min(len(tables), mapTablesPerSource))
		for _, t := range tables[:min(len(tables), mapTablesPerSource)] {
			names = append(names, t.Name)
		}
		shownTables += len(names)
		if len(names) == 0 {
			fmt.Fprintf(&b, "%s: no catalogued tables\n", src.Name)
			continue
		}
		fmt.Fprintf(&b, "%s: %s", src.Name, strings.Join(names, ", "))
		if len(tables) > len(names) {
			fmt.Fprintf(&b, " (%d more; list_tables with search finds them)", len(tables)-len(names))
		}
		b.WriteString("\n")
	}
	for _, p := range acting {
		fmt.Fprintf(&b, "%s: %s\n", p.name, p.uses(slices.ContainsFunc(sources, func(s Source) bool { return s.Name == p.name })))
	}
	if shownSources == 0 {
		return llm.Scrub(strings.TrimSpace(b.String()))
	}
	r.record(ctx, Step{
		Kind: StepNote, Status: StepOK,
		Summary: fmt.Sprintf("Gave the agent the sources and tables it may query: %s, %s", counted(shownSources, "source"), counted(shownTables, "table")),
	})
	return llm.Scrub(strings.TrimSpace(b.String()))
}

func (r *run) loop(ctx context.Context) (*Result, *Failure) {
	r.cfg.Alerts = r.toldAlerts(ctx)
	turn := modelconn.Turn{Text: opening(r.cfg, r.nonce, r.dataMap(ctx))}
	for _, p := range turn.Text {
		// The backend judges the last result, by what the run that wrote it read. The facts of an event are judged by their values before they come here, and by name alone the health of an application would count
		if p.From.Kind != sensitivity.Derived && p.From.Kind != sensitivity.Record {
			r.read = r.read.With(r.session.Classify(ctx, p.From))
		}
	}
	nudges := 0
	// cutOffEarly counts replies in a row cut off almost at once
	cutOffEarly := 0
	// garbled is set once the model was asked again for a call its server could not read, until it writes one that can be
	garbled := false
	for {
		if f := r.contextFailure(ctx); f != nil {
			return nil, f
		}
		if r.usage.Steps >= r.cfg.Limits.MaxSteps {
			return nil, &Failure{Code: CodeStepLimit, Message: fmt.Sprintf("the run used its %d steps without submitting a result", r.cfg.Limits.MaxSteps)}
		}
		if r.tokens() >= r.cfg.Limits.MaxTokens {
			return nil, &Failure{Code: CodeTokenLimit, Message: fmt.Sprintf("the run used its %d tokens without submitting a result", r.cfg.Limits.MaxTokens)}
		}

		sent := r.sent
		r.sent += turnTokens(turn)
		reply, err := r.session.Send(ctx, turn, nil)
		if err != nil {
			if spent := (llm.TokenUsage{}).Plus(llm.Broken(err)...); spent != (llm.TokenUsage{}) {
				r.count(ctx, spent)
			}
			if f := r.contextFailure(ctx); f != nil {
				return nil, f
			}
			if !garbled && llm.UnreadableCall(err) {
				garbled = true
				turn.Text = slices.Concat(own(llm.CallAgain).Text, turn.Text)
				continue
			}
			return nil, r.notAnswered(err)
		}
		garbled = false
		r.usage.Steps++
		r.model = r.answeredBy(reply)
		if e := log.Debug(); e.Enabled() {
			names := make([]string, 0, len(reply.Calls))
			for _, c := range reply.Calls {
				names = append(names, c.Name)
			}
			e.Str("task", r.cfg.TaskName).Int("step", r.usage.Steps).Str("stop", string(reply.Stop)).Strs("calls", names).Int("text_runes", utf8.RuneCountInString(reply.Text)).Int64("output_tokens", reply.Usage.Output).Msg("Task model reply")
		}
		usage, reported := r.usageOf(ctx, reply)
		r.count(ctx, usage.Plus(reply.Broken...))
		if text := strings.TrimSpace(reply.Text); text != "" {
			// Some models write a tool call out as text before (or instead of) making it; that is not something to show anyone
			if _, result := resultInText(text); result || leakedToolCall(text) {
				r.record(ctx, Step{Kind: StepNote, Summary: "The model wrote a tool call as text instead of making it", Status: StepOK})
			} else {
				r.record(ctx, Step{Kind: StepMessage, Summary: truncateRunes(clean(sanitizeText(text)), maxMessageRunes), Status: StepOK})
			}
		}

		switch reply.Stop {
		case llm.StopRefusal:
			return nil, &Failure{Code: CodeRefused, Message: "the model declined to continue" + detail(reply.Detail)}
		case llm.StopOther:
			return nil, &Failure{Code: CodeModelError, Message: "the model stopped unexpectedly" + detail(reply.Detail)}
		case llm.StopMaxTokens:
			// A reply cut off almost at once means the conversation no longer fits the model's context window, not that the model wrote too much: asking again cannot help, so the run stops and says why instead of spending every step. Seen with a local model on its default window.
			// Without the server's own count there is no telling how early it was, so the context window is not blamed.
			if reported && usage.Output < contextFullOutput {
				cutOffEarly++
			} else {
				cutOffEarly = 0
			}
			r.note(ctx, StepError, "The model's reply was cut off before it finished")
			if cutOffEarly >= 2 {
				return nil, &Failure{Code: CodeModelError, Message: "the model's replies are being cut off almost at once, which usually means its context window is too small for this task; raise the model's context length"}
			}
			// A reply cut off mid tool call cannot be run. Answer every
			// call so the conversation stays well formed, and ask again.
			turn = own("Your last reply was cut off before it was complete. Nothing in it was run. Send it again, shorter.")
			for _, c := range reply.Calls {
				turn.Results = append(turn.Results, modelconn.Result{ToolResult: llm.ToolResult{CallID: c.ID, Content: "Not run: the reply was cut off.", IsError: true}, From: fromMarmot})
			}
			continue
		}

		if len(reply.Calls) == 0 {
			// Smaller models often write the result out instead of calling the tool; it is read, and checked, all the same
			if raw, ok := resultInText(reply.Text); ok {
				res, content, failure := r.submit(ctx, llm.ToolCall{Name: toolSubmitResult, Input: raw})
				if res != nil || failure != nil {
					return res, failure
				}
				turn = modelconn.Turn{Text: []modelconn.Piece{{Text: content, From: r.said()}}}
				continue
			}
			if nudges >= maxNudges {
				return nil, &Failure{Code: CodeNoResult, Message: "the model stopped without submitting a result"}
			}
			nudges++
			turn = own("You have not submitted a result. Nobody sees your messages: call submit_result with your answer, or with an explanation of why the task could not be completed.")
			continue
		}

		if len(r.cfg.Actions.writes()) > 0 && slices.ContainsFunc(reply.Calls, func(c llm.ToolCall) bool { return c.Name == toolProposeAction }) {
			again, err := r.session.Planning(ctx)
			if err != nil {
				if f := r.contextFailure(ctx); f != nil {
					return nil, f
				}
				return nil, r.notAnswered(err)
			}
			if again {
				// Nothing in that reply is run: the planning model answers the same turn, so it takes no step of its own
				r.usage.Steps--
				r.sent = sent
				continue
			}
		}

		turn = modelconn.Turn{}
		for _, call := range reply.Calls {
			if call.Name == toolSubmitResult {
				res, content, failure := r.submit(ctx, call)
				if failure != nil {
					return nil, failure
				}
				if res != nil {
					return res, nil
				}
				turn.Results = append(turn.Results, modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID, Content: content, IsError: true}, From: r.said()})
				continue
			}
			content, isErr := r.call(ctx, call)
			turn.Results = append(turn.Results, modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID, Content: content, IsError: isErr}, From: r.from})
			if f := r.contextFailure(ctx); f != nil {
				// Out of time mid-reply: the rest of the calls are not run.
				return nil, f
			}
		}
		r.reportUsage(ctx)
		if left := r.cfg.Limits.MaxSteps - r.usage.Steps; left > 0 && left <= 2 {
			turn.Text = own(fmt.Sprintf("You have %d step(s) left. Call submit_result now with what you have.", left)).Text
		}
	}
}

func detail(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return ": " + truncateRunes(clean(sanitizeText(s)), 300)
}

// busyMessage says a run stopped because the model was busy, and when to
// try again if the model said.
func busyMessage(err error) string {
	const busy = "the model was too busy to answer; run the task again "
	wait, ok := llm.RetryAfter(err)
	if !ok {
		return busy + "later"
	}
	if minutes := int(math.Ceil(wait.Minutes())); minutes > 1 {
		return fmt.Sprintf(busy+"in about %d minutes", minutes)
	}
	return busy + "in about a minute"
}

// reportUsage hands the running totals to a recorder that keeps them.
func (r *run) reportUsage(ctx context.Context) {
	if u, ok := r.rec.(UsageRecorder); ok {
		u.RecordUsage(context.WithoutCancel(ctx), r.usage)
	}
}

func (r *run) tokens() int64 { return r.usage.InputTokens + r.usage.OutputTokens }

func (r *run) contextFailure(ctx context.Context) *Failure {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &Failure{Code: CodeTimeout, Message: "the run reached its time limit"}
	case ctx.Err() != nil:
		return &Failure{Code: CodeCancelled, Message: "the run was cancelled"}
	}
	return nil
}

func (r *run) note(ctx context.Context, status StepStatus, text string) {
	// The record of a cancelled or timed out run is still written.
	r.record(context.WithoutCancel(ctx), Step{Kind: StepNote, Summary: text, Status: status})
}

// submit handles submit_result. It returns the result when the submission
// is accepted, the feedback for the model when it is refused, and a
// failure when the run has used up its attempts.
func (r *run) submit(ctx context.Context, call llm.ToolCall) (*Result, string, *Failure) {
	res, rej := buildResult(call.Input, r.queries, r.allowed)
	if rej == nil && res.Outcome == OutcomeNothingFound && !r.cfg.Quiet {
		rej = &rejection{}
		rej.add("%s", badOutcome)
	}
	if rej == nil {
		r.tellGuessed(res)
		res.deliver()
	}
	// corrected is set when the result carries words of Marmot's own that put it right
	corrected := false
	// An answer must not say a change was proposed when none was: the person reading it would wait for an approval that never comes. Weaker models describe the fix instead of calling the tool; the refusal tells them which.
	if rej == nil && r.proposals == 0 && len(r.cfg.Actions.writes()) > 0 && saysProposed(res.Summary) {
		rej = &rejection{}
		rej.add("the summary says a change is proposed, but this run proposed nothing: call propose_action for the change, then submit again, or take the claim out of the summary")
	}
	if rej == nil {
		if untrue := r.untrueClaim(ctx, res.Summary); untrue != "" {
			if r.toldClaim {
				// Said again after being told: the result stands, under what is true in Marmot's own words
				corrected = true
				if !r.allRefused(ctx) {
					text := escapeText(untrue)
					res.Summary, res.Template = text+"\n\n"+res.Summary, text+"\n\n"+res.Template
				}
			} else {
				r.toldClaim = true
				rej = &rejection{}
				rej.add("the summary says a change was made, and it was not. %s Write the summary again with what is true: say what you asked for and that it waits, or that nothing was changed", untrue)
			}
		}
	}
	if rej == nil {
		if told, stands := r.weekProblem(res); told != "" {
			if r.toldWeeks {
				corrected = true
				text := "\n\n" + escapeText(stands)
				res.Summary, res.Template = res.Summary+text, res.Template+text
			} else {
				r.toldWeeks = true
				rej = &rejection{}
				rej.add("%s", told)
			}
		}
	}
	if rej != nil && slices.ContainsFunc(rej.problems, func(p string) bool { return strings.Contains(p, emptyCell) }) {
		r.allowed.noValue = true
	}
	if rej == nil {
		if r.lost > 0 {
			corrected = true
			res.Lead(r.leadUnsure(ctx, res))
		} else if (res.Outcome != OutcomeNothingFound || r.proposals > r.declined) && r.allRefused(ctx) {
			// Always, whatever the summary says of it: models that are told only that a change was refused write that it was proposed, in more ways than can be looked for
			corrected = true
			res.Lead("No change this run asked for was accepted, so it changed nothing and nobody will be asked to approve anything")
		}
		if res.Outcome == OutcomePartial && r.onlyAsked(ctx, res) {
			res.Outcome = OutcomeCompleted
		}
		if res.Outcome == OutcomeNothingFound && (corrected || r.hasNews(res)) {
			res.Outcome = OutcomeCompleted
		}
		res.Knowledge = r.knowledge
		r.record(ctx, Step{
			Kind: StepTool, Tool: toolSubmitResult, Status: StepOK,
			Summary: handedIn(res),
		})
		return res, "", nil
	}
	r.refused++
	r.record(ctx, Step{
		Kind: StepTool, Tool: toolSubmitResult, Status: StepRejected,
		Summary: "Result refused: " + strings.Join(rej.problems, "; "),
	})
	if r.refused >= maxResultAttempts {
		return nil, "", &Failure{
			Code: CodeUntraceable,
			// The problems can quote values the run read, and a run's error
			// is shown to callers who may not read results; they stay in the
			// step record above.
			Message: fmt.Sprintf("the result was refused %d times because it could not be traced to the run's queries", r.refused),
		}
	}
	feedback := "The result was not accepted and nothing was delivered. Fix these and call submit_result again:\n- " +
		strings.Join(rej.problems, "\n- ") + "\n" + shape(r.queries) + "\nKeep the rest as it was."
	return nil, llm.PlainTags(clean(feedback), llm.DataTag(r.nonce)), nil
}

// call runs one tool call that is not submit_result and returns what the
// model is told. Where that came from is left in r.from.
func (r *run) call(ctx context.Context, call llm.ToolCall) (content string, isErr bool) {
	started := time.Now()
	r.from = sensitivity.Origin{}
	step := Step{Kind: StepTool, Tool: call.Name, Input: recordInput(call.Input), Status: StepOK}
	declined := false
	defer func() {
		step.Duration = time.Since(started)
		// Also for a run that is stopped now, whose catalog would else fail to answer
		held := r.session.Classify(context.WithoutCancel(ctx), r.from)
		r.returned = r.returned.With(held)
		if !slices.Contains(notReads, call.Name) && r.from.Kind != sensitivity.Derived {
			r.read = r.read.With(held)
		}
		if slices.Contains(troubleTools, call.Name) {
			r.tried(call, step.Status == StepOK || declined)
		}
		step = cleanStep(step)
		seq := r.record(context.WithoutCancel(ctx), step)
		if step.Handle != "" && step.Status == StepOK {
			r.handles[step.Handle] = Evidence{Handle: step.Handle, Step: seq, Tool: call.Name, QueryID: step.QueryID, Summary: truncateRunes(step.Summary, 300)}
		}
	}()

	out, err := r.dispatch(ctx, call, &step)
	r.beyond = r.beyond || err != nil || !slices.Contains(changeTools, call.Name)
	if err == nil {
		if call.Name != toolRunQuery {
			r.readCurrency(out)
		}
		if step.Handle == "" && len(r.cfg.Actions.writes()) > 0 && slices.Contains(lookupTools, call.Name) {
			r.lookups++
			step.Handle = "l" + strconv.Itoa(r.lookups)
			out = "lookup: " + step.Handle + "\n" + out
		}
		return out, false
	}
	var rejected *rejectedCall
	var toolErr *ToolError
	switch {
	case errors.As(err, &rejected):
		step.Status = StepRejected
		step.Summary = clean(rejected.msg)
		r.from = r.said()
		// It can quote what the model wrote, which is not data and may not pass for its tag
		return llm.PlainTags(step.Summary, llm.DataTag(r.nonce)), true
	case errors.As(err, &toolErr):
		step.Status = StepError
		if toolErr.Denied {
			step.Status = StepDenied
		}
		step.QueryID = toolErr.QueryID
		r.from = toolErr.From
		message := clean(toolErr.Message)
		if declined = toolErr.Declined; declined {
			r.declined++
			r.allowed.addTrusted(message)
		}
		step.Summary = truncateRunes(message, 500)
		if call.Name == toolProposeAction && r.from.Kind == sensitivity.Untraced && !r.mayRead(ctx) {
			// People read why in the run
			step.Kept = sensitivity.UntracedText
			r.from = fromMarmot
			return "It was not done. " + leftOut, true
		}
		// The message can quote the database or the catalog, so it is
		// data like any other tool output.
		return llm.WrapData(r.nonce, truncateRunes(message, 2000)+clean(toolErr.Note)), true
	default:
		log.Error().Str("error", clean(err.Error())).Str("task", r.cfg.TaskName).Str("tool", call.Name).Msg("task tool failed")
		step.Status = StepError
		step.Summary = "The tool failed"
		r.from = fromMarmot
		return "The tool failed. This is a problem in Marmot, not in your call. Try once more or continue without it.", true
	}
}

// record writes a step and returns its sequence number when the recorder
// reports one, or 0. Every step goes through it, so none is stored with a credential in it.
func (r *run) record(ctx context.Context, step Step) int {
	step = cleanStep(step)
	if sr, ok := r.rec.(SeqRecorder); ok {
		return sr.RecordSeq(ctx, step)
	}
	r.rec.Record(ctx, step)
	return 0
}

// rejectedCall is a tool call the harness itself refuses.
type rejectedCall struct{ msg string }

func (e *rejectedCall) Error() string { return e.msg }

func reject(format string, args ...any) error {
	return &rejectedCall{msg: fmt.Sprintf(format, args...)}
}

func (r *run) dispatch(ctx context.Context, call llm.ToolCall, step *Step) (string, error) {
	switch call.Name {
	case toolSearchCatalog:
		return r.searchCatalog(ctx, call.Input, step)
	case toolGetAsset:
		return r.getAsset(ctx, call.Input, step)
	case toolListSources:
		if err := decode(call.Input, &struct{}{}); err != nil {
			return "", err
		}
		return r.listSources(ctx, step)
	case toolListTables:
		return r.listTables(ctx, call.Input, step)
	case toolRunQuery:
		return r.runQuery(ctx, call.Input, step)
	case toolSearchKnowledge:
		return r.searchKnowledge(ctx, call.Input, step)
	case toolReadKnowledge:
		return r.readKnowledge(ctx, call.Input, step)
	case toolPipelineRuns:
		return r.pipelineRuns(ctx, call.Input, step)
	case toolObserve:
		if r.cfg.Actions.any() && len(r.cfg.Actions.Reads) > 0 {
			return r.observe(ctx, call.Input, step)
		}
	case toolProposeAction:
		if r.cfg.Actions.any() && len(r.cfg.Actions.Writes) > 0 {
			told, err := r.proposeAction(ctx, call.Input, step)
			r.asked = true
			var (
				refused  *ToolError
				rejected *rejectedCall
			)
			if err != nil && !errors.As(err, &refused) && !errors.As(err, &rejected) {
				r.lost++
			}
			return told, err
		}
	case toolCheckChanges:
		if r.cfg.Actions.any() && len(r.cfg.Actions.Writes) > 0 {
			if err := decode(call.Input, &struct{}{}); err != nil {
				return "", err
			}
			return r.checkChanges(ctx, step)
		}
	}
	names := "search_catalog, get_asset, search_knowledge, read_knowledge, list_sources, list_tables, run_query, recent_pipeline_runs"
	if r.cfg.Actions.any() && len(r.cfg.Actions.Reads) > 0 {
		names += ", " + toolObserve
	}
	if r.cfg.Actions.any() && len(r.cfg.Actions.Writes) > 0 {
		names += ", " + toolProposeAction + ", " + toolCheckChanges
	}
	return "", reject("There is no tool named %q. The tools are: %s, submit_result.", truncateRunes(call.Name, 60), names)
}

func decode(raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return reject("The tool input is not valid JSON for this tool: %v", err)
	}
	return nil
}

func (r *run) searchCatalog(ctx context.Context, raw json.RawMessage, step *Step) (string, error) {
	var in struct {
		Query string   `json:"query"`
		Types []string `json:"types"`
		Limit int      `json:"limit"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if in.Limit <= 0 {
		in.Limit = 10
	}
	in.Limit = min(in.Limit, 25)
	page, err := r.backend.SearchCatalog(ctx, CatalogSearch{Query: in.Query, Types: in.Types, Limit: in.Limit})
	if err != nil {
		return "", err
	}
	step.Summary = fmt.Sprintf("Searched the catalog for %q: %d of %d match(es) returned", truncateRunes(clean(in.Query), 80), len(page.Assets), page.Total)
	r.from = FromCatalog
	if len(page.Assets) == 0 {
		// Search matches names, descriptions and tags, not the data, so a question's words often find nothing
		return "Nothing in the catalog matches. Search matches names, descriptions and tags, not the data itself. Try fewer or other words, or call list_sources and list_tables to see every table you can query.", nil
	}
	for i := range page.Assets {
		r.addresses(ctx, &page.Assets[i].Description)
	}
	return r.wrapJSON(map[string]any{"total": page.Total, "assets": page.Assets}), nil
}

// addresses keeps the email addresses in what people wrote about something, such as a description, from a model that may not have text from outside: it is told what is before the @. For any other they count in r.from, which is set before. Names, tags, schemas and MRNs are left whole even when they hold one, because a tool call has to repeat them exactly.
func (r *run) addresses(ctx context.Context, texts ...*string) {
	for _, t := range texts {
		addressesIn(r, ctx, t)
	}
}

// addressesIn is addresses for a value that holds texts.
func addressesIn[T any](r *run, ctx context.Context, v *T) {
	if !sensitivity.HoldsAddress(*v) {
		return
	}
	if r.mayRead(ctx) {
		r.from.Address = true
		return
	}
	var cut T
	raw, err := json.Marshal(sensitivity.WithoutAddresses(*v))
	if err == nil {
		err = json.Unmarshal(raw, &cut)
	}
	if err != nil {
		log.Warn().Err(err).Msg("A text with an email address could not be cut, so it is left out")
	}
	*v = cut
}

func (r *run) getAsset(ctx context.Context, raw json.RawMessage, step *Step) (string, error) {
	var in struct {
		MRN string `json:"mrn"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	ref := strings.TrimSpace(in.MRN)
	if ref == "" {
		return "", reject("mrn is required.")
	}
	if !strings.Contains(ref, "://") {
		mrn, err := r.tableMRN(ctx, ref)
		if err != nil {
			return "", err
		}
		ref = mrn
	}
	a, err := r.backend.GetAsset(ctx, ref)
	if err != nil {
		return "", err
	}
	r.from = FromCatalog
	texts := []*string{&a.Description}
	for i := range a.Columns {
		texts = append(texts, &a.Columns[i].Description, &a.Columns[i].PeopleSay)
	}
	r.addresses(ctx, texts...)
	addressesIn(r, ctx, &a.Metadata)
	step.Summary = fmt.Sprintf("Read asset %s (%s)", a.Name, a.Type)
	return r.wrapJSON(a), nil
}

// tableMRN finds the MRN of a table the agent named instead, as the data
// map and list_tables show tables by name. The lookup goes through the same
// governed listing the tools use, so it finds only tables the run may see.
// "source.table" picks a table in one source when a name is in several.
func (r *run) tableMRN(ctx context.Context, name string) (string, error) {
	sources, err := r.backend.ListSources(ctx)
	if err != nil {
		return "", err
	}
	want := name
	if src, table, ok := strings.Cut(name, "."); ok {
		for _, s := range sources {
			if strings.EqualFold(s.Name, src) {
				sources, want = []Source{s}, table
				break
			}
		}
	}
	type match struct{ label, mrn string }
	var found []match
	for _, s := range sources {
		tables, err := r.backend.ListTables(ctx, s.Name, want)
		if err != nil {
			continue
		}
		for _, t := range tables {
			if strings.EqualFold(t.Name, want) {
				found = append(found, match{label: s.Name + "." + t.Name, mrn: t.MRN})
			}
		}
	}
	switch len(found) {
	case 0:
		return "", &ToolError{From: FromCatalog, Message: fmt.Sprintf("No table %q. Pass a table's MRN, or its name as the data map or list_tables shows it.", name)}
	case 1:
		return found[0].mrn, nil
	}
	labels := make([]string, 0, len(found))
	for _, f := range found {
		labels = append(labels, f.label)
	}
	return "", &ToolError{From: FromCatalog, Message: fmt.Sprintf("Several tables are called %q: %s. Pass source.table or the table's MRN.", name, strings.Join(labels, ", "))}
}

func (r *run) searchKnowledge(ctx context.Context, raw json.RawMessage, step *Step) (string, error) {
	var in struct {
		Query string   `json:"query"`
		About string   `json:"about"`
		Kinds []string `json:"kinds"`
		Limit int      `json:"limit"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	in.Query, in.About = strings.TrimSpace(in.Query), strings.TrimSpace(in.About)
	if in.Limit <= 0 {
		in.Limit = 8
	}
	in.Limit = min(in.Limit, 20)
	page, err := r.backend.SearchKnowledge(ctx, KnowledgeSearch{Query: in.Query, About: in.About, Kinds: in.Kinds, Limit: in.Limit})
	if err != nil {
		return "", err
	}
	// The list holds titles and summaries; only an entry's own text is judged by what the entry is marked with
	r.from = FromCatalog
	if in.About != "" {
		step.Summary = fmt.Sprintf("Looked up knowledge about %s: %d entr(ies)", truncateRunes(in.About, 120), len(page.Entries))
	} else {
		step.Summary = fmt.Sprintf("Searched knowledge for %q: %d entr(ies)", truncateRunes(clean(in.Query), 80), len(page.Entries))
	}
	if len(page.Entries) == 0 {
		return "No knowledge entries match. Work from the catalog and the data, and say in the result if a definition you needed was not written down.", nil
	}
	for i := range page.Entries {
		r.addresses(ctx, &page.Entries[i].Summary)
	}
	return r.wrapJSON(map[string]any{"total": page.Total, "entries": page.Entries}), nil
}

func (r *run) readKnowledge(ctx context.Context, raw json.RawMessage, step *Step) (string, error) {
	var in struct {
		MRN string `json:"mrn"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.MRN) == "" {
		return "", reject("mrn is required.")
	}
	e, err := r.backend.ReadKnowledge(ctx, strings.TrimSpace(in.MRN))
	if err != nil {
		return "", err
	}
	r.from = sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{e.MRN}}
	r.addresses(ctx, &e.Summary, &e.Writeup)
	for i := range e.SourceTexts {
		r.addresses(ctx, &e.SourceTexts[i].Text)
	}
	addressesIn(r, ctx, &e.Fields)
	step.Summary = fmt.Sprintf("Read knowledge entry %s (%s)", e.Title, e.Kind)
	// A runbook's "wait 15 minutes" is traced the way a query cell is: the answer lists the entries it used, so a number written exactly as an entry read here gives it may stand in the summary without being a figure. Only read_knowledge counts, not search results, so the model has seen the number in its context. What a source holds of the entry doesn't count, as anybody who writes there could put a figure in.
	own := *e
	own.SourceTexts = nil
	if text, err := json.Marshal(own); err == nil {
		r.allowed.addTrusted(cleanJSON(text))
	}
	if !slices.ContainsFunc(r.knowledge, func(k KnowledgeUsed) bool { return k.MRN == e.MRN }) {
		r.knowledge = append(r.knowledge, KnowledgeUsed{ID: e.ID, MRN: e.MRN, Title: clean(e.Title), Kind: e.Kind})
	}
	return r.wrapJSON(e), nil
}

// Bounds of recent_pipeline_runs: a week back at most, and a page short
// enough to read, with each failure's reason cut to a few lines.
const (
	maxPipelineRunHours   = 168
	defaultPipelineHours  = 24
	maxPipelineRuns       = 50
	defaultPipelineRuns   = 20
	maxPipelineErrorRunes = 300
)

// ReadFailure is why a run holds text nobody can trace once it was told why a pipeline failed.
const ReadFailure = "Read why a pipeline failed, which is written outside Marmot"

var pipelineRunStatuses = []string{"running", "completed", "failed", "cancelled"}

func (r *run) pipelineRuns(ctx context.Context, raw json.RawMessage, step *Step) (string, error) {
	var in struct {
		Hours    int    `json:"hours"`
		Status   string `json:"status"`
		Pipeline string `json:"pipeline"`
		Limit    int    `json:"limit"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	in.Status, in.Pipeline = strings.TrimSpace(in.Status), strings.TrimSpace(in.Pipeline)
	if in.Status != "" && !slices.Contains(pipelineRunStatuses, in.Status) {
		return "", reject("status must be one of %s.", strings.Join(pipelineRunStatuses, ", "))
	}
	if in.Hours <= 0 {
		in.Hours = defaultPipelineHours
	}
	in.Hours = min(in.Hours, maxPipelineRunHours)
	if in.Limit <= 0 {
		in.Limit = defaultPipelineRuns
	}
	in.Limit = min(in.Limit, maxPipelineRuns)

	page, err := r.backend.RecentPipelineRuns(ctx, PipelineRunSearch{
		Since:    r.cfg.Now.Add(-time.Duration(in.Hours) * time.Hour),
		Status:   in.Status,
		Pipeline: in.Pipeline,
		Limit:    in.Limit,
	})
	if err != nil {
		return "", err
	}
	r.from = Recorded(page.Runs)
	byStatus := map[string]int{}
	for i := range page.Runs {
		page.Runs[i].Error = truncateRunes(clean(sanitizeText(page.Runs[i].Error)), maxPipelineErrorRunes)
		byStatus[page.Runs[i].Status]++
		if page.Runs[i].Error != "" {
			r.from = Untraced(ReadFailure)
		}
	}
	step.Summary = fmt.Sprintf("Read pipeline runs from the last %s: %s", counted(in.Hours, "hour"), counted(len(page.Runs), "run"))
	if page.More {
		step.Summary += ", more not shown"
	}
	if len(page.Runs) == 0 {
		r.from = fromMarmot
		none := fmt.Sprintf("No pipeline runs matched in the last %d hour(s).", in.Hours)
		r.allowed.addTrusted(none)
		return none, nil
	}
	out := map[string]any{"window_hours": in.Hours, "runs": page.Runs, "returned_by_status": byStatus}
	if page.More {
		out["more"] = "More runs started in this window than the limit returns. Narrow by status or pipeline, or raise limit."
	}
	body, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		return "", fmt.Errorf("writing pipeline runs: %w", err)
	}
	text := cleanJSON(body)
	if len(text) > maxToolOutputBytes {
		text = strings.ToValidUTF8(text[:maxToolOutputBytes], "") + "\n(cut off: narrow by status or pipeline to see the rest)"
	}
	// Kept with the run, so a number the answer repeats from it is traced
	// the way an observation's is.
	step.Output = text
	r.allowed.addTrusted(step.Output)
	return llm.WrapData(r.nonce, step.Output), nil
}

func (r *run) listSources(ctx context.Context, step *Step) (string, error) {
	sources, err := r.backend.ListSources(ctx)
	if err != nil {
		return "", err
	}
	r.from = FromCatalog
	for i := range sources {
		r.addresses(ctx, &sources[i].Description)
	}
	step.Summary = fmt.Sprintf("Listed queryable sources: %d", len(sources))
	acting := r.cfg.Actions.pipelines()
	if len(sources) == 0 && len(acting) == 0 {
		return "There are no sources this task may query.", nil
	}
	type listed struct {
		Source
		CanQuery bool   `json:"can_query"`
		Tools    string `json:"tools,omitempty"`
	}
	out := make([]listed, 0, len(sources)+len(acting))
	for _, s := range sources {
		out = append(out, listed{Source: s, CanQuery: true})
	}
	for _, p := range acting {
		if i := slices.IndexFunc(out, func(l listed) bool { return l.Name == p.name }); i >= 0 {
			out[i].Tools = p.uses(true)
			continue
		}
		out = append(out, listed{Source: Source{Name: p.name}, Tools: p.uses(false)})
	}
	if len(acting) > 0 {
		step.Summary += fmt.Sprintf(", and the pipelines its tools use: %d", len(acting))
	}
	return r.wrapJSON(map[string]any{"sources": out}), nil
}

func (r *run) listTables(ctx context.Context, raw json.RawMessage, step *Step) (string, error) {
	var in struct {
		Source string `json:"source"`
		Search string `json:"search"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Source) == "" {
		return "", reject("source is required.")
	}
	tables, err := r.backend.ListTables(ctx, strings.TrimSpace(in.Source), in.Search)
	if err != nil {
		return "", err
	}
	r.from = FromCatalog
	for i := range tables {
		r.addresses(ctx, &tables[i].Description)
	}
	if len(tables) > 0 && tables[0].Alike {
		step.Summary = fmt.Sprintf("Listed tables of %s: nothing matches, %d alike", truncateRunes(in.Source, 80), len(tables))
		return "Nothing matches. Alike:\n" + r.wrapJSON(map[string]any{"tables": tables}), nil
	}
	step.Summary = fmt.Sprintf("Listed tables of %s: %d", truncateRunes(in.Source, 80), len(tables))
	return r.wrapJSON(map[string]any{"tables": tables}), nil
}

func (r *run) runQuery(ctx context.Context, raw json.RawMessage, step *Step) (string, error) {
	var in struct {
		Source    string `json:"source"`
		Statement string `json:"statement"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	in.Source = strings.TrimSpace(in.Source)
	if in.Source == "" || strings.TrimSpace(in.Statement) == "" {
		return "", reject("source and statement are required.")
	}
	if err := sqlguard.CheckReadOnly(in.Statement); err != nil {
		return "", reject("The statement was not run: %v.", err)
	}
	if r.usage.Queries >= r.cfg.Limits.MaxQueries {
		return "", reject("The statement was not run: this run has used its %d queries. Submit a result with what you have.", r.cfg.Limits.MaxQueries)
	}
	r.usage.Queries++
	// Identifiers the model learned from the catalog reach the result
	// through the statements it runs, so table names may be written out.
	recorded := clean(in.Statement)
	r.allowed.addIdentifiers(recorded)

	data, err := r.backend.Query(ctx, in.Source, in.Statement, r.cfg.Limits.MaxRows)
	if err != nil {
		var toolErr *ToolError
		if errors.As(err, &toolErr) && toolErr.Denied {
			// A refused query never reached the source.
			r.usage.Queries--
		}
		return "", err
	}

	r.from = data.From
	q := &ranQuery{
		handle:    "q" + strconv.Itoa(len(r.queries)+1),
		id:        data.QueryID,
		source:    in.Source,
		statement: recorded,
	}
	for i := range data.Columns {
		// Some databases name a column after its expression, literals included
		data.Columns[i].Name = clean(data.Columns[i].Name)
		q.columns = append(q.columns, data.Columns[i].Name)
	}
	text, shown := r.formatRows(q, data)
	q.rows = data.Rows[:shown]
	r.queries[q.handle] = q
	r.readQueryCurrency(q)
	for _, row := range q.rows {
		for _, cell := range row {
			r.allowed.addName(cell)
		}
	}

	step.QueryID = data.QueryID
	step.Handle = q.handle
	step.Summary = fmt.Sprintf("Ran query %s on %s: %s", q.handle, in.Source, counted(len(data.Rows), "row"))
	if data.Truncated {
		step.Summary += " (more rows exist than the row limit returns)"
	}
	return llm.WrapData(r.nonce, text), nil
}

// formatRows writes a query result for the model and reports how many
// rows fit. Only the rows shown can be cited, so the model never points
// at a cell it has not seen.
func (r *run) formatRows(q *ranQuery, data *QueryData) (string, int) {
	var b strings.Builder
	fmt.Fprintf(&b, "query: %s\ncolumns:", q.handle)
	for _, c := range data.Columns {
		if c.Type != "" {
			fmt.Fprintf(&b, " %s (%s),", c.Name, c.Type)
			continue
		}
		fmt.Fprintf(&b, " %s,", c.Name)
	}
	b.WriteString("\nrows:\n")
	shown := 0
	for i, row := range data.Rows {
		cells := make([]any, len(row))
		for j, cell := range row {
			column := ""
			if j < len(data.Columns) {
				column = data.Columns[j].Name
			}
			data.Rows[i][j] = boundCell(column, cell)
			cells[j] = data.Rows[i][j]
		}
		line, err := json.Marshal(cells)
		if err != nil {
			line = []byte(`["unprintable row"]`)
		}
		if b.Len()+len(line) > maxToolOutputBytes {
			break
		}
		fmt.Fprintf(&b, "%d: %s\n", i+1, line)
		shown++
	}
	switch {
	case len(data.Rows) == 0:
		b.WriteString("(no rows)\n")
	case shown < len(data.Rows):
		fmt.Fprintf(&b, "Only the first %d of %d rows are shown and can be cited. Narrow or aggregate the query to see the rest.\n", shown, len(data.Rows))
	case data.Truncated:
		fmt.Fprintf(&b, "The query matched more than the %d rows a query may return. Aggregate or narrow it if you need the rest.\n", r.cfg.Limits.MaxRows)
	}
	if len(data.Notes) > 0 {
		// Cleaned as cells are, since a source's names reach it
		b.WriteString("what the catalog says of the tables read:\n- " + strings.Join(strings.Split(clean(strings.Join(data.Notes, "\n")), "\n"), "\n- ") + "\n")
	}
	return b.String(), shown
}

// boundCell keeps a cell small enough to show and to store in a result, and takes credentials out of it. The cell it returns is the only copy the run keeps: what the model is shown, what a figure or table cites and what is stored all come from it.
func boundCell(column string, v any) any {
	switch x := v.(type) {
	case string:
		return cleanCell(column, x)
	case []byte:
		if utf8.Valid(x) {
			return cleanCell(column, string(x))
		}
		return fmt.Sprintf("(%d bytes of binary data)", len(x))
	case nil, bool, float64, float32, int, int32, int64, json.Number, time.Time:
		return x
	default:
		// Maps, slices and driver types: show them as their JSON, bounded.
		raw, err := json.Marshal(x)
		if err != nil {
			return cleanCell(column, fmt.Sprint(x))
		}
		if len(raw) > 0 && raw[0] != '{' && raw[0] != '[' && raw[0] != '"' {
			return json.Number(raw)
		}
		return cleanCell(column, strings.Trim(cleanJSON(raw), `"`))
	}
}

// wrapJSON renders tool output as JSON inside the run's data tags,
// bounded in size.
func (r *run) wrapJSON(v any) string {
	raw, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return "The result could not be shown."
	}
	text := cleanJSON(raw)
	if len(text) > maxToolOutputBytes {
		text = strings.ToValidUTF8(text[:maxToolOutputBytes], "") + "\n(cut off: narrow the request to see the rest)"
	}
	return llm.WrapData(r.nonce, text)
}

// recordInput keeps a tool input for the run record, bounded.
func recordInput(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || !json.Valid(raw) {
		return nil
	}
	if len(raw) > sqlguard.MaxStatementBytes+1024 {
		return json.RawMessage(`{"note":"input too large to record"}`)
	}
	return raw
}

// toolCallText matches the shapes a tool call takes when a model writes it as text: gpt-oss's harmony markup ("<submit_result to=functions.submit_result json{", "<|channel|>commentary to=functions.run_query") and a bare call to one of the agent's tools followed by JSON.
var toolCallText = regexp.MustCompile(`to=functions\.|<\|(channel|call|message|constrain)\|>|^\s*<?(search_catalog|get_asset|search_knowledge|read_knowledge|list_sources|list_tables|run_query|submit_result|observe|propose_action|recent_pipeline_runs)\b[^\n]*\{`)

// leakedToolCall reports whether text is a tool call the model wrote out instead of making.
func leakedToolCall(text string) bool {
	return toolCallText.MatchString(text)
}

// counted is a number of things as a person reads it: 1 table, 7 tables.
func counted(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// handedIn is the step of a result that was accepted.
func handedIn(res *Result) string {
	how := strings.ReplaceAll(res.Outcome, "_", " ")
	var parts []string
	if n := len(res.Figures); n > 0 {
		parts = append(parts, counted(n, "figure"))
	}
	if n := len(res.Tables); n > 0 {
		parts = append(parts, counted(n, "table"))
	}
	if len(parts) == 0 {
		return "Handed in the result: " + how
	}
	return fmt.Sprintf("Handed in the result: %s, with %s read from its queries", how, strings.Join(parts, " and "))
}

// notReads are the tools whose answers do not count as read when the run asks for a change: what became of its own changes, so that a second one is not held up by the first, and pipeline runs, which the backend judges by what started the run.
var notReads = []string{toolProposeAction, toolCheckChanges, toolPipelineRuns}

// readWhy is why what the run read cannot be shown clean, or empty.
func (r *run) readWhy() string {
	if r.read.Class == sensitivity.Clean {
		return ""
	}
	return r.read.Why
}

// changeTools are what a run needs to ask for a change and no more.
var changeTools = []string{toolProposeAction, toolCheckChanges, toolObserve, toolListSources}

// hasNews reports whether a result that says nothing was found holds something to tell all the same: values or tables it read, a change it asked for that nobody had declined before, or something it was to read or ask for and could not.
func (r *run) hasNews(res *Result) bool {
	if len(res.Figures)+len(res.Tables) > 0 || r.proposals > r.declined || strings.TrimSpace(withoutTypedTables(res.Template)) != strings.TrimSpace(res.Template) {
		return true
	}
	return len(r.failing) > 0
}

// attempt is a call of one of troubleTools: what it was made on and, for a query, the tables it names.
type attempt struct {
	on     string
	tables []string
}

// queriedTable is a table named in a query. Only its own name counts, so that a retry may add or drop its schema.
var queriedTable = regexp.MustCompile("(?i)\\b(?:from|join)\\s+(?:[\\w\"`\\[\\]-]+\\.)*[\"`\\[]?([\\w-]+)")

// tried notes how a call went. One that worked makes up for earlier ones on the same thing, a query only for those whose tables it reads as well: a good answer about one table says nothing of another that could not be read.
func (r *run) tried(call llm.ToolCall, ok bool) {
	var in struct{ Source, Action, Pipeline, Statement string }
	_ = json.Unmarshal(call.Input, &in) // input that cannot be read names nothing
	a := attempt{on: strings.ToLower(strings.Join([]string{call.Name, strings.TrimSpace(in.Source), strings.TrimSpace(in.Action), strings.TrimSpace(in.Pipeline)}, "\n"))}
	for _, m := range queriedTable.FindAllStringSubmatch(in.Statement, -1) {
		a.tables = append(a.tables, strings.ToLower(m[1]))
	}
	r.failing = slices.DeleteFunc(r.failing, func(f attempt) bool {
		return f.on == a.on && !slices.ContainsFunc(f.tables, func(t string) bool { return !slices.Contains(a.tables, t) })
	})
	if !ok {
		r.failing = append(r.failing, a)
	}
}

// onlyAsked reports whether all a run did was ask for its changes, each of which waits or was made. That is the whole of what it can do: models called the same run complete one time and partial the next.
func (r *run) onlyAsked(ctx context.Context, res *Result) bool {
	if r.beyond || r.proposals == 0 || len(res.Figures)+len(res.Tables) > 0 {
		return false
	}
	ab, ok := r.actionBackend()
	if !ok {
		return false
	}
	changes, err := ab.Changes(ctx)
	if err != nil {
		log.Warn().Str("error", clean(err.Error())).Str("task", r.cfg.TaskName).Msg("Could not read a run's changes to say how it went")
		return false
	}
	return len(changes) == r.proposals && !slices.ContainsFunc(changes, func(c Change) bool { return c.State != ChangeWaiting && c.State != ChangeSucceeded })
}

// leadUnsure says how many answers to changes were lost, and what became of each by its record when the run ended. It names those on record in res.
func (r *run) leadUnsure(ctx context.Context, res *Result) string {
	changes := r.untold(ctx)
	var said []string
	for _, c := range changes {
		res.UnknownChanges = append(res.UnknownChanges, UnknownChange{ID: c.ID, Action: c.Action, Source: c.Source})
		if c.State == ChangeWaiting {
			c.Became = "A change waits for approval"
		}
		if c.Became != "" {
			said = append(said, c.Became)
		}
	}
	n := max(r.lost, len(changes))
	lost, it, record := "Marmot lost the answer to a change this run asked for", "it was", "its record"
	if n > 1 {
		lost, it, record = fmt.Sprintf("Marmot lost the answers to %d changes this run asked for", n), "they were", "their records"
	}
	if len(said) == 0 {
		return lost + ", so it is not known here whether " + it + " made"
	}
	rest := ""
	if len(said) < n {
		record, rest = "the records found", ". It is not known whether the rest were made"
	}
	return lost + ". When the run ended, " + record + " said: " + strings.Join(said, "; ") + rest
}

// untold is the changes on record for the run that it was not told of, none when they cannot be read.
func (r *run) untold(ctx context.Context) []Change {
	ab, ok := r.actionBackend()
	if !ok {
		return nil
	}
	changes, err := ab.Changes(ctx)
	if err != nil {
		log.Warn().Str("error", clean(err.Error())).Str("task", r.cfg.TaskName).Msg("Could not read the changes a run lost the answer to")
		return nil
	}
	return slices.DeleteFunc(slices.Clone(changes), func(c Change) bool { return slices.Contains(r.told, c.ID) })
}

// allRefused reports whether a run asked for changes and was refused every one. An answer that is no refusal, such as a database that could not be read, may have come after the change was saved or made, so then it is not known.
func (r *run) allRefused(ctx context.Context) bool {
	if !r.asked || r.lost > 0 {
		return false
	}
	ab, ok := r.actionBackend()
	if !ok {
		return false
	}
	changes, err := ab.Changes(ctx)
	if err != nil {
		log.Warn().Str("error", clean(err.Error())).Str("task", r.cfg.TaskName).Msg("Could not read a run's changes to say whether they were refused")
		return false
	}
	return !slices.ContainsFunc(changes, func(c Change) bool { return c.State != ChangeRefused })
}

// untrueClaim is how the run's changes stand, when a summary says that one of the changes the task may ask for was made and none was, and empty otherwise. A change is named by its target, which its plugin wrote, only in a run that was told what plugins say already, or this would be the way it gets in.
func (r *run) untrueClaim(ctx context.Context, summary string) string {
	// Without the answer to a change, nobody here can say that the claim is false
	if r.lost > 0 || !saysMade(summary, r.cfg.Actions.writes()) {
		return ""
	}
	if r.proposals == 0 {
		return "This run changed nothing."
	}
	ab, ok := r.actionBackend()
	if !ok {
		return ""
	}
	changes, err := ab.Changes(ctx)
	if err != nil {
		log.Warn().Str("error", clean(err.Error())).Str("task", r.cfg.TaskName).Msg("Could not read a run's changes to check what its result says of them")
		return ""
	}
	if len(changes) == 0 {
		return "This run changed nothing."
	}
	if slices.ContainsFunc(changes, func(c Change) bool { return c.State == ChangeSucceeded || c.State == ChangeUndone }) {
		return ""
	}
	return "Nothing has changed so far: " + Account(changes, r.session.Holds().Class.Known() != sensitivity.Clean)
}

// participles are the past forms that adding an ending does not give.
var participles = map[string]string{"put": "put", "set": "set", "cut": "cut", "run": "run", "rerun": "rerun", "send": "sent", "make": "made", "give": "given", "take": "taken", "write": "written", "shut": "shut", "reset": "reset", "rebuild": "rebuilt"}

// participle is the past form of a verb a tool is named by, such as paused for pause.
func participle(verb string) string {
	if p := participles[verb]; p != "" {
		return p
	}
	n := len(verb)
	vowel := func(i int) bool { return strings.ContainsRune("aeiou", rune(verb[i])) }
	switch {
	case strings.HasSuffix(verb, "e"):
		return verb + "d"
	case strings.HasSuffix(verb, "y") && !vowel(n-2):
		return verb[:n-1] + "ied"
	case n <= 4 && !vowel(n-3) && vowel(n-2) && !vowel(n-1) && !strings.ContainsRune("wxy", rune(verb[n-1])):
		return verb + verb[n-1:] + "ed"
	}
	return verb + "ed"
}

var toolVerb = regexp.MustCompile(`^[a-z]{3,}`)

// saysMade reports whether a summary says that a change one of the tools makes was made. The words are those of the tools' own names, so what the data says of anything else is left alone.
func saysMade(summary string, tools []ActionTool) bool {
	var verbs []string
	for _, t := range tools {
		for _, name := range []string{t.Action, t.Title} {
			if v := toolVerb.FindString(strings.ToLower(strings.TrimSpace(name))); v != "" && !slices.Contains(verbs, participle(v)) {
				verbs = append(verbs, participle(v))
			}
		}
	}
	if len(verbs) == 0 {
		return false
	}
	done := `(?:` + strings.Join(verbs, "|") + `)`
	made := regexp.MustCompile(`(?im)\b(?:(?:has|have) (?:now |already |just |successfully )*been|was|were|(?:is|are) now|I(?:(?:'|\x{2019})ve| have)?)(?: (?:now|just|successfully))* ` + done + `\b|\bsuccessfully ` + done + `\b|(?:^|[.!?:*-]\s+)` + done + ` (?:the|a|an|it)\b`)
	for _, at := range made.FindAllStringIndex(summary, -1) {
		if !deniedBefore.MatchString(summary[:at[0]]) {
			return true
		}
	}
	return false
}

// lookupTools are the tools besides observe and run_query whose answers a proposal may cite.
var lookupTools = []string{toolSearchCatalog, toolGetAsset, toolSearchKnowledge, toolReadKnowledge, toolListSources, toolListTables, toolPipelineRuns}

var (
	// claimsProposal matches a summary that says a change was or will be proposed.
	claimsProposal = regexp.MustCompile(`(?i)\b(propos(e|ed|es|ing|al|als)|recommend(ed)? (a|an|the) (restart|change|fix))\b`)
	// deniedBefore and deniedAfter match the words around one that say it was not.
	deniedBefore = regexp.MustCompile(`(?i)(\b(no|not|never|cannot|nothing|without|unable to)|n't)\b[^.!?\n;,]{0,24}$`)
	deniedAfter  = regexp.MustCompile(`(?i)^\s*(nothing|no (change|restart|fix)|(could|was|were|is|has)( not|n't)( been| be)? (made|proposed|possible|needed|accepted))\b`)
)

// saysProposed reports whether a summary says that a change is proposed, and not that none was.
func saysProposed(summary string) bool {
	for _, at := range claimsProposal.FindAllStringIndex(summary, -1) {
		if !deniedBefore.MatchString(summary[:at[0]]) && !deniedAfter.MatchString(summary[at[1]:]) {
			return true
		}
	}
	return false
}
