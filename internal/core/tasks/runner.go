package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	limitspkg "github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/fault"
)

const (
	pollInterval      = 2 * time.Second
	heartbeatInterval = 5 * time.Second
	// staleAfter is how long a running run may go without a heartbeat before it is failed as interrupted.
	staleAfter = time.Minute
	// finishTimeout bounds the writes that end a run.
	finishTimeout = 30 * time.Second
)

var (
	errCancelRequested = errors.New("cancel requested")
	errPausedDuring    = errors.New("the task was paused")
	errStoppedAll      = errors.New("every agent was stopped")
	errRunLost         = errors.New("run no longer claimed by this replica")
)

// runLoop claims due runs and runs them until ctx ends.
func (s *Service) runLoop(ctx context.Context) {
	if s.ready != nil {
		select {
		case <-ctx.Done():
			return
		case <-s.ready:
		}
	}
	ticker := time.NewTicker(cmp.Or(s.cfg.PollInterval, pollInterval))
	defer ticker.Stop()
	for {
		for {
			var r *Run
			err := fault.Try(nil, "Claiming a run of an agent failed", func() (err error) {
				r, err = s.store.claimRun(ctx, s.replica, s.cfg.MaxConcurrentRuns)
				return err
			})
			if err != nil {
				if ctx.Err() == nil {
					log.Error().Err(err).Msg("Claiming a task run failed")
				}
				break
			}
			if r == nil {
				break
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.execute(ctx, r)
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// execute runs one claimed run to its end. parent ending means the replica is shutting down.
func (s *Service) execute(parent context.Context, r *Run) {
	logger := log.With().Str("task_id", r.TaskID).Str("run_id", r.ID).Logger()
	bg := context.WithoutCancel(parent)

	end := func(f finish) {
		ctx, cancel := context.WithTimeout(bg, finishTimeout)
		defer cancel()
		s.finish(ctx, r, f)
	}
	defer fault.Caught(fault.About{"task_id": r.TaskID, "run_id": r.ID}, "A run of an agent failed", func() {
		end(finish{status: StatusFailed, code: CodeInternal, msg: msgBroke})
	})

	t, err := s.store.getTask(bg, r.TaskID)
	if err != nil {
		logger.Error().Err(err).Msg("Reading the task of a run failed")
		end(finish{status: StatusFailed, code: CodeInternal, msg: "The agent could not be read."})
		return
	}

	// Either can have happened since the run was claimed
	switch {
	case t.RunAs.Type != r.RunAs.Type || t.RunAs.ID != r.RunAs.ID:
		// Who may read a run's result depends on whose access it used, which is on record since then
		end(finish{status: StatusCancelled, code: agent.CodeCancelled, msg: reasonTakenOver})
		return
	case !t.Enabled:
		end(finish{status: StatusCancelled, code: agent.CodeCancelled, msg: reasonPausedFirst})
		return
	}

	limits := agent.Limits{
		MaxSteps:   t.Limits.MaxSteps,
		MaxQueries: t.Limits.MaxQueries,
		MaxRows:    t.Limits.MaxRows,
		MaxTokens:  t.Limits.MaxTokens,
	}
	// Limits are bounded by today's ceilings, so lowering a ceiling takes effect on existing tasks without anyone saving them.
	limits.MaxSteps = min(limits.MaxSteps, s.cfg.Ceilings.MaxSteps)
	limits.MaxQueries = min(limits.MaxQueries, s.cfg.Ceilings.MaxQueries)
	limits.MaxRows = min(limits.MaxRows, s.cfg.Ceilings.MaxRows)
	limits.MaxTokens = min(limits.MaxTokens, s.cfg.Ceilings.MaxTokens)
	timeout := min(t.Limits.TimeoutSeconds, s.cfg.Ceilings.TimeoutSeconds)

	capped, err := s.checkPlanForRun(bg, &limits)
	if err != nil {
		var le *limitspkg.ErrLimitExceeded
		if errors.As(err, &le) {
			end(finish{status: StatusFailed, code: CodeLimitExceeded, msg: le.Message})
			return
		}
		logger.Error().Err(err).Msg("Checking the limits on all agents failed")
		end(finish{status: StatusFailed, code: CodeInternal, msg: "The limits on all agents could not be checked."})
		return
	}

	if err := s.checkBudget(bg, t); err != nil {
		var le *limitspkg.ErrLimitExceeded
		if errors.As(err, &le) {
			end(finish{status: StatusFailed, code: agent.CodeBudgetReached, msg: le.Message})
			return
		}
		logger.Error().Err(err).Msg("Checking an agent's budget failed")
		end(finish{status: StatusFailed, code: CodeInternal, msg: "Marmot could not check what this agent has spent of its monthly limit."})
		return
	}

	id, err := s.actsAs(bg, t.Owner, t.RunAs)
	if err != nil {
		if errors.Is(err, ErrRunAsUnavailable) {
			msg := cannotAct(t.RunAs, err)
			s.pauseBroken(bg, t, msg)
			end(finish{status: StatusFailed, code: CodeRunAsUnavailable, msg: msg})
			return
		}
		logger.Error().Err(err).Msg("Resolving the run-as principal failed")
		end(finish{status: StatusFailed, code: CodeInternal, msg: "The principal this agent runs as could not be resolved."})
		return
	}

	model, err := s.resolveModel(bg, t.ModelConnectionID)
	switch {
	case errors.Is(err, ErrModelRemoved):
		// Never another model instead: it could send the task's data somewhere its owner chose to avoid
		s.pauseBroken(bg, t, msgModelRemoved)
		end(finish{status: StatusFailed, code: CodeModelUnavailable, msg: msgModelRemoved})
		return
	case errors.Is(err, ErrNoDefaultModel):
		end(finish{status: StatusFailed, code: CodeNoModel, msg: "No default model is chosen for agents. Choose one and this agent runs again on its own."})
		return
	case errors.Is(err, ErrNoModel):
		end(finish{status: StatusFailed, code: CodeNoModel, msg: "No model is connected for agents. Connect one and this agent runs again on its own."})
		return
	case err != nil:
		logger.Error().Str("error", llm.RedactSecrets(err.Error())).Msg("Setting up a run's model failed")
		end(finish{status: StatusFailed, code: CodeInternal, msg: "The model this agent uses could not be set up. Test it in the model settings."})
		return
	}
	conn := model.Connection
	if err := s.store.setRunConnection(bg, r.ID, conn); err != nil {
		logger.Warn().Err(err).Msg("Recording a run's model failed")
	}

	runCtx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	runCtx, cancelTimeout := context.WithTimeout(runCtx, time.Duration(timeout)*time.Second)
	defer cancelTimeout()

	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		defer fault.Caught(fault.About{"run_id": r.ID}, "Keeping the run of an agent failed", func() { cancel(fault.Err) })
		s.heartbeat(runCtx, r.ID, cancel)
	}()

	var missing *missingTool
	err = s.withBindings(bg, []*Task{t})
	if err == nil {
		missing, err = s.missingTool(bg, t, id.Principal())
	}
	if err != nil || missing != nil {
		cancel(nil)
		<-hbDone
		if err != nil {
			logger.Error().Err(err).Msg("Reading what a run may use failed")
			end(finish{status: StatusFailed, code: CodeInternal, msg: msgToolsUnread})
			return
		}
		s.withoutTools(bg, t, r, missing, end)
		return
	}

	// What started the run is kept only as far as the run-as principal may see it: that is what the model is shown and what readers get back.
	visible := s.visibleEvents(bg, id, r.TriggerDetail)
	if visible != nil {
		if err := s.store.setTriggerDetail(bg, r.ID, visible); err != nil {
			logger.Warn().Err(err).Msg("Recording a run's visible trigger events failed")
		}
	}

	alerts := alertsOf(r.TriggerDetail)
	var tools *agent.ActionsConfig
	g := &governed{svc: s, runAs: t.RunAs, owner: t.Owner, stop: cancel, sources: t.Sources, taskName: t.Name, runID: r.ID, taskID: t.ID, webhook: fromWebhook(r.TriggerDetail), outsideText: fetchedAlert(r.TriggerDetail), byEvent: r.Trigger == TriggerEvent || visible.any()}
	told, withheld, err := g.tell(bg, t, visible)
	g.toldOutside = told.outside()
	if err == nil {
		tools, err = s.offeredTools(bg, t, g.mustWait())
	}
	if err != nil {
		cancel(nil)
		<-hbDone
		logger.Error().Err(err).Msg("Reading what a run may use failed")
		end(finish{status: StatusFailed, code: CodeInternal, msg: msgToolsUnread})
		return
	}
	// What the run may act on is held to every alert that started it, and what it is told to those its principal may see.
	for _, a := range alerts {
		if a.Target != nil {
			g.alertTargets = append(g.alertTargets, a.Target)
		}
	}
	var contexts []*agent.AlertContext
	if told != nil {
		for _, a := range told.Alerts {
			c := a.context()
			c.TextLeftOut = withheld
			contexts = append(contexts, c)
		}
	}
	starts := ""
	if t.Trigger.Type == TriggerEvent {
		starts = t.Trigger.Words()
	}
	cfg := agent.Config{
		TaskName:       t.Name,
		Goal:           t.Prompt,
		Starts:         starts,
		ByHand:         r.Trigger == TriggerManual,
		TriggerContext: triggerContext(told, withheld),
		TriggerFrom:    triggerFrom(told),
		MayRead: func(ctx context.Context, id string) bool {
			return s.models.MayHave(ctx, id, sensitivity.Held{Class: sensitivity.UntracedText})
		},
		Alerts:  contexts,
		Actions: tools,
		Now:     s.now().In(t.Trigger.clock()),
		Limits:  limits,
	}
	var lastRead *readMark
	if t.ReportsTo != nil && t.ReportsTo.Type == ReportsToChannel {
		cfg.Quiet = true
		if cfg.Last, lastRead, err = s.lastTold(bg, t); err != nil {
			logger.Warn().Err(err).Msg("Reading an agent's last result failed; the run goes on without it")
		}
		if cfg.Last != nil && (modelconn.CheckContext(conn, agent.Needs(cfg)) != nil || !s.models.MayHave(bg, conn.ID, cfg.Last.Held)) {
			// A small model has room for the task before it has room for what was said, and what its model may not have would end every run
			cfg.Last, lastRead = nil, nil
		}
		g.toldOutside = g.toldOutside || lastRead.outside(g.byEvent)
		if lastRead != nil && lastRead.Sensitive {
			g.recordRead(runRead{Last: true})
		}
		if lastRead.untraced(g.byEvent) {
			g.recordRead(runRead{LastUsed: true})
		}
	}
	if cfg.Actions != nil && len(cfg.Actions.Writes) > 0 {
		if cfg.NotApproved, cfg.NotApprovedMore, err = s.notApproved(bg, id.Principal(), t); err != nil {
			logger.Warn().Err(err).Msg("Reading which of an agent's changes were not approved failed; the run goes on without them")
		}
		if modelconn.CheckContext(conn, agent.Needs(cfg)) != nil {
			// Asking for a declined one again is answered with why, so a small model can do without
			cfg.NotApproved, cfg.NotApprovedMore = nil, 0
		}
	}
	if err := modelconn.CheckContext(conn, agent.Needs(cfg)); err != nil {
		cancel(nil)
		<-hbDone
		end(finish{status: StatusFailed, code: CodeContextTooSmall, msg: capitalize(err.Error()) + "."})
		return
	}
	rec := &recorder{store: s.store, runID: r.ID}
	outcome := agent.Run(runCtx, s.models, modelconn.Opening{
		Subject: modelconn.Subject{UserID: personOwning(t), TaskID: t.ID, RunID: r.ID},
		// The one that was checked above, so a default changed in between applies to the next run
		Run: conn.ID, Planning: t.PlanningModelConnectionID, Fallback: t.FallbackModelConnectionID, BudgetUSD: t.MonthlyBudgetUSD,
	}, g, rec, cfg)
	if cfg.Quiet {
		rec.Record(bg, g.markRead(bg, t, told, cfg.Last, lastRead, outcome.Read))
	}
	cause := context.Cause(runCtx)
	cancel(nil)
	<-hbDone
	// The run was recorded with the model asked for; its server may answer with another, which the replies name, and another connection may have finished it
	used := outcome.Connection
	if used.ID == "" {
		used = conn
	}
	if model := cmp.Or(outcome.Model, used.Model); used.ID != conn.ID || model != conn.Model {
		answered := used
		answered.Model = model
		if err := s.store.setRunConnection(bg, r.ID, answered); err != nil {
			logger.Warn().Err(err).Msg("Recording the model a run used failed")
		}
	}

	f := finish{usage: &outcome.Usage, held: outcome.Held}
	var lost *errAccessLost
	if outcome.Failure == nil && cause == nil {
		// Paused after its last tool call, it is a stopped run all the same
		if stop, err := s.store.stopping(bg, r.ID); err != nil {
			logger.Warn().Err(err).Msg("Reading whether a run was stopped failed")
		} else if errors.Is(stop, errPausedDuring) || errors.Is(stop, errStoppedAll) {
			cause = stop
		}
	}
	switch {
	case errors.As(cause, &lost):
		f.status, f.code, f.msg = StatusFailed, CodeRunAsUnavailable, lost.msg
	case errors.Is(cause, errStoppedAll):
		f.status, f.code, f.msg = StatusCancelled, agent.CodeCancelled, reasonStoppedAll
	case errors.Is(cause, errPausedDuring):
		f.status, f.code, f.msg = StatusCancelled, agent.CodeCancelled, reasonPausedDuring
	case outcome.Failure == nil && outcome.Result.Outcome == agent.OutcomeNotCompleted && g.waits(bg):
		// Its part is done: the rest is for whoever approves
		outcome.Result.Outcome = agent.OutcomePartial
		f.status, f.result = StatusSucceeded, outcome.Result
	case outcome.Failure == nil && outcome.Result.Outcome == agent.OutcomeNotCompleted:
		// An explanation of why there is no answer is not a success; the explanation is kept as the result.
		f.status, f.code, f.result = StatusFailed, CodeNotCompleted, outcome.Result
		f.msg = "The agent could not complete the task. Its result explains why."
	case outcome.Failure == nil && outcome.Result.Outcome == agent.OutcomeDeclined:
		f.status, f.code, f.result = StatusFailed, CodeDeclined, outcome.Result
		f.msg = "The agent declined the task. Its result explains why."
	case outcome.Failure == nil:
		f.status, f.result = StatusSucceeded, outcome.Result
	case errors.Is(cause, errRunLost):
		logger.Warn().Msg("A run was taken from this replica; leaving it as it is")
		return
	case errors.Is(cause, fault.Err):
		f.status, f.code, f.msg = StatusFailed, CodeInternal, msgBroke
	case errors.Is(cause, errCancelRequested):
		f.status, f.code, f.msg = StatusCancelled, agent.CodeCancelled, "Cancelled while running."
	case parent.Err() != nil:
		f.status, f.code, f.msg = StatusFailed, CodeInterrupted, "Marmot restarted while this run was in progress."
	case capped && outcome.Failure.Code == agent.CodeTokenLimit:
		f.status, f.code, f.msg = StatusFailed, CodeLimitExceeded, "This run stopped before it finished. "+monthUsedUp(s.now())
	default:
		f.status, f.code, f.msg = StatusFailed, outcome.Failure.Code, capitalize(outcome.Failure.Message)+"."
		if why := slotRemoved(t, outcome.Failure.Err); why != "" {
			// As with its own model: never another one instead
			s.pauseBroken(bg, t, why)
			f.code, f.msg = CodeModelUnavailable, why
		} else if outcome.Failure.Err != nil {
			// The person reads only what is theirs to know, so how it failed goes to whoever runs Marmot. What the server said may quote what it was sent
			logger.Warn().Str("connection", used.Name).Str("error", modelconn.Cause(outcome.Failure.Err)).Msg("A run failed because its model did not answer")
			f.msg = modelconn.Explain(used, outcome.Failure.Err, false)
		}
	}
	// It asked for a change and only the words about it are missing, so what it asked for is its result
	if f.status == StatusFailed && f.result == nil && g.mayHaveProposed() {
		if asked := g.account(bg, true); asked != "" {
			switch f.code {
			case agent.CodeNoResult, agent.CodeUntraceable, agent.CodeStepLimit:
				f.result = agent.Unwritten(asked)
				// It quotes what the plugins said, which the run may not have been told
				f.held = f.held.With(sensitivity.Held{Class: sensitivity.UntracedText, Why: "Its result says what a plugin said about a change"})
				if outcome.FellBack != "" {
					f.result.Lead(outcome.FellBack)
				}
				f.status, f.code, f.msg = StatusSucceeded, "", ""
			default:
				f.msg += " " + g.account(bg, false)
			}
		}
	}
	end(f)
}

// msgBroke is why a run failed in which Marmot itself broke.
const msgBroke = "Something went wrong inside Marmot, so this run was stopped."

// msgToolsUnread is why a run failed for which nobody could tell what it may use.
const msgToolsUnread = "Marmot could not read which tools this agent may use, or whether they are paused. Nothing was done: run it again."

// maxLastResult is how much of its last result an agent is shown, in characters.
const maxLastResult = 3000

// lastTold is t's last result with something to tell, or nil, and what its run recorded of what it read. This is the one place where an earlier run's words reach a later one: they were written from what that run read, so the later run counts as having read it too. A result found with someone else's access is left out. So is one whose run did not record what it read, and one that is sensitive only for the result before it, or one sensitive run would keep every later result from the channel, and for an agent that may change things one that holds text from outside only for that, or it would ask for good, and one that holds text from outside which this channel may not have.
func (s *Service) lastTold(ctx context.Context, t *Task) (last *agent.LastResult, read *readMark, err error) {
	r, err := s.store.latestNews(ctx, t)
	if err != nil || r == nil || r.Result == nil || r.FinishedAt == nil {
		return nil, nil, err
	}
	m, err := s.store.readMark(ctx, r.ID)
	if err != nil || m == nil || m.ByLast || ((m.UsedByLast || m.OutsideByLast) && t.changes()) || (m.Received && !m.mayPost(t)) {
		return nil, nil, err
	}
	return &agent.LastResult{RunID: r.ID, At: *r.FinishedAt, Text: agent.ChatText(r.Result, maxLastResult), Held: r.Held}, m, nil
}

// changes reports whether t may ask for a change.
func (t *Task) changes() bool {
	return slices.ContainsFunc(t.Actions, func(b ActionBinding) bool { return b.Risk > 0 })
}

// cannotAct is why a task whose run-as principal can no longer act is paused, from the error Access.Resolve gave.
func cannotAct(runAs RunAs, err error) string {
	var owner *ownerLostAccount
	if errors.As(err, &owner) {
		return owner.why + ". Save the agent to make it run as you, then resume it."
	}
	if runAs.Type != RunAsServiceAccount {
		return fmt.Sprintf("This agent runs as %s, who can no longer act. Save the agent to make it run as you, then resume it.", runAs.Name)
	}
	why := strings.TrimPrefix(err.Error(), ErrRunAsUnavailable.Error()+": ")
	return capitalize(why) + ", and this agent runs as it. Save the agent to make it run as you, then resume it."
}

// msgModelRemoved is why a task whose own model connection is gone is paused.
const msgModelRemoved = "Its model was removed. Choose another, then resume."

// errAccessLost ends a run whose task was paused because whoever it acts as may no longer act.
type errAccessLost struct{ msg string }

func (e *errAccessLost) Error() string { return e.msg }

// pauseBroken pauses a task that cannot run until someone changes it, with why. One saved to run as someone else since t was read is left alone, as the reason is not about it.
func (s *Service) pauseBroken(ctx context.Context, t *Task, reason string) {
	err := s.store.setEnabled(ctx, t.ID, false, reason, nil, false, t)
	if errors.Is(err, errTaskTakenOver) {
		return
	}
	if err != nil {
		log.Error().Err(err).Str("task_id", t.ID).Msg("Pausing a task that cannot run failed")
		return
	}
	s.events.invalidate()
	if t, err := s.taskWithBindings(ctx, t.ID); err == nil {
		s.published(ctx, t)
	}
}

// heartbeat keeps a run claimed and turns a cancel request or a lost claim into the run's cancellation.
func (s *Service) heartbeat(ctx context.Context, runID string, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var stop error
		var lost bool
		err := fault.Try(fault.About{"run_id": runID}, "Keeping the run of an agent failed", func() (err error) {
			stop, lost, err = s.store.heartbeat(context.WithoutCancel(ctx), runID, s.replica)
			return err
		})
		switch {
		case err != nil:
			log.Warn().Err(err).Str("run_id", runID).Msg("Task run heartbeat failed")
		case lost:
			cancel(errRunLost)
			return
		case stop != nil:
			cancel(stop)
			return
		}
	}
}

// checkPlanForRun checks the instance's caps for a run that has been claimed, and so is already counted, and bounds its tokens by what the month has left. capped is true when that is less than the run could use otherwise. Runs under way at the same time are each given all of what was left when they started, less what the others had reported by then.
func (s *Service) checkPlanForRun(ctx context.Context, limits *agent.Limits) (capped bool, err error) {
	now := s.now()
	if limit := s.cfg.Plan.RunsPerDay; limit > 0 {
		n, err := s.store.runsStartedSince(ctx, now.Add(-24*time.Hour), false)
		if err != nil {
			return false, err
		}
		if n > limit {
			return false, &limitspkg.ErrLimitExceeded{
				Resource: limitspkg.Resource("task_runs_per_day"), Current: n - 1, Limit: limit,
				Message: fmt.Sprintf("This run did not start, because agents here may start %d runs a day.", limit),
			}
		}
	}
	if limit := s.cfg.Plan.TokensPerMonth; limit > 0 {
		used, err := s.store.tokensSince(ctx, monthStart(now))
		if err != nil {
			return false, err
		}
		left := limit - used
		if left <= 0 {
			return false, monthError(now, used, limit)
		}
		if left < limits.MaxTokens {
			limits.MaxTokens, capped = left, true
		}
	}
	return capped, nil
}

// monthUsedUp says that the month's tokens are used up, when agents run again and which setting changes it.
func monthUsedUp(now time.Time) string {
	return fmt.Sprintf("Agents here have used all the tokens they may use this month. They can run again from %s (UTC). Whoever runs Marmot can change the limit with the agents.tokens_per_month setting.",
		monthStart(now).AddDate(0, 1, 0).Format("2 January 2006"))
}

func monthError(now time.Time, used, limit int64) error {
	return &limitspkg.ErrLimitExceeded{
		Resource: limitspkg.Resource("task_tokens_per_month"), Current: used, Limit: limit,
		Message: "This run did not start. " + monthUsedUp(now),
	}
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// finish ends a run.
func (s *Service) finish(ctx context.Context, r *Run, f finish) {
	f.costUSD = s.costOf(ctx, r.ID)
	done, err := s.store.finishRun(ctx, r.ID, f)
	if err != nil {
		log.Error().Err(err).Str("run_id", r.ID).Msg("Finishing a task run failed")
		return
	}
	if done {
		s.reportRun(ctx, r.ID)
		s.restIfSpent(ctx, r.ID)
	}
}

// reportRun tells whom a run concerns that it ended.
func (s *Service) reportRun(ctx context.Context, runID string) {
	if s.reporter == nil {
		return
	}
	// Read as they are now: the run has its result, and its task may have been saved or paused since it was claimed
	ended, err := s.store.getRun(ctx, runID, true)
	if err != nil {
		log.Warn().Err(err).Str("run_id", runID).Msg("Reading a finished run to report it failed")
		return
	}
	switch ended.ErrorCode {
	case agent.CodeBudgetReached:
		// Its owner is told that it rests, which is the news
		return
	case CodeLimitExceeded, agent.CodeNoPrice:
		// An agent that runs often would tell of every run until the month ends or the price is set
		told, err := s.store.stoppedByLimitBefore(ctx, ended, monthStart(s.now()))
		if err != nil {
			log.Warn().Err(err).Str("run_id", runID).Msg("Reading the run before one a limit stopped failed; it is reported")
		} else if told {
			return
		}
	}
	t, err := s.taskWithBindings(ctx, ended.TaskID)
	if err != nil {
		log.Warn().Err(err).Str("run_id", runID).Msg("Reading a finished run's task to report it failed")
		return
	}
	s.reporter.RunFinished(ctx, t, ended)
	s.tellOwnerKept(ctx, t, ended)
}

// recorder writes the record of a run as it happens.
type recorder struct {
	store *store
	runID string
	mu    sync.Mutex
	seq   int
}

func (r *recorder) Record(ctx context.Context, step agent.Step) {
	r.RecordSeq(ctx, step)
}

// RecordSeq records a step and returns its sequence number, which a proposal cites as evidence.
func (r *recorder) RecordSeq(ctx context.Context, step agent.Step) int {
	r.mu.Lock()
	r.seq++
	seq := r.seq
	r.mu.Unlock()
	if err := r.store.insertStep(context.WithoutCancel(ctx), r.runID, seq, step); err != nil {
		log.Warn().Err(err).Str("run_id", r.runID).Msg("Recording a task run step failed")
	}
	return seq
}

func (r *recorder) RecordUsage(ctx context.Context, u agent.Usage) {
	if err := r.store.recordUsage(context.WithoutCancel(ctx), r.runID, u); err != nil {
		log.Warn().Err(err).Str("run_id", r.runID).Msg("Recording task run usage failed")
	}
}

// visibleEvents is the trigger detail of a run reduced to the events the run-as principal may see, the rest counted as dropped. Nil when the run was not started by events.
func (s *Service) visibleEvents(ctx context.Context, id Identity, raw json.RawMessage) *triggerDetail {
	if len(raw) == 0 {
		return nil
	}
	var d triggerDetail
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil
	}
	alerts := d.Alerts
	if len(alerts) == 0 && d.Alert != nil {
		alerts = []*AlertEvent{d.Alert}
	}
	if len(d.Events) == 0 && len(alerts) == 0 {
		return nil
	}
	seesAll := id.SeesEveryAsset("view")
	seeAsset := func(mrn string) bool {
		switch {
		case mrn == "":
			return false
		case seesAll:
			return true
		}
		ok, err := id.SeesAsset(ctx, "view", mrn)
		return err == nil && ok
	}
	out := &triggerDetail{Events: []CatalogEvent{}, Dropped: d.Dropped, Webhook: fromWebhook(raw), Fetched: fetchedAlert(raw), Filtered: true}
	for _, a := range alerts {
		// An alert read from a connected source is what reading that source shows, so it needs the same access.
		if a.Origin == AlertOriginWatch && !id.MayUseSource(ctx, a.Source) {
			out.Dropped++
			continue
		}
		out.Alerts = append(out.Alerts, a)
	}
	for _, ev := range d.Events {
		var visible bool
		switch {
		case isPipelineEvent(ev.Type):
			// As the ingestion run APIs: every run or none, and the error's connection detail only for a principal that may manage ingestion.
			visible = id.Can("ingestion", "view")
			if !id.Can("ingestion", "manage") {
				ev.Detail = ev.ViewerDetail
			}
		case ev.Type == EventAssetDeleted:
			// A deleted asset can no longer be checked one by one.
			visible = seesAll
		case ev.Type == EventLineageChanged:
			// As the lineage API: both ends must be visible.
			visible = seeAsset(ev.MRN) && seeAsset(ev.SourceMRN)
		default:
			visible = seeAsset(ev.MRN)
		}
		ev.ViewerDetail = ""
		if visible {
			out.Events = append(out.Events, ev)
		} else {
			out.Dropped++
		}
	}
	return out
}

// triggerContext describes the events that started a run, for the model.
func triggerContext(d *triggerDetail, withheld bool) string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	for _, ev := range d.Events {
		line, _ := json.Marshal(ev)
		b.Write(line)
		b.WriteByte('\n')
	}
	if d.Dropped > 0 {
		fmt.Fprintf(&b, "%d more event(s) not shown.\n", d.Dropped)
	}
	if withheld && len(d.Events) > 0 {
		b.WriteString("What others wrote in these events, such as an error message, was left out. It can be looked up with a tool, but once this run has read why a pipeline failed, every change it asks for waits for approval.\n")
	}
	return strings.TrimSpace(b.String())
}

// triggerFrom says where triggerContext's text comes from: facts Marmot keeps, unless it says why a pipeline failed, which is written outside Marmot.
func triggerFrom(d *triggerDetail) sensitivity.Origin {
	if d == nil || len(d.Events) == 0 {
		return agent.FromCatalog
	}
	if slices.ContainsFunc(d.Events, func(e CatalogEvent) bool { return e.Detail != "" && isPipelineEvent(e.Type) }) {
		return agent.Untraced(agent.ReadFailure)
	}
	return agent.Recorded(d.Events)
}

// alertsOf returns the cluster problems and alerts that started a run.
func alertsOf(raw json.RawMessage) []*AlertEvent {
	var d triggerDetail
	if len(raw) == 0 || json.Unmarshal(raw, &d) != nil {
		return nil
	}
	if len(d.Alerts) == 0 && d.Alert != nil {
		return []*AlertEvent{d.Alert}
	}
	return d.Alerts
}

// fromWebhook reports whether anything that started a run came to a webhook: a request, or an alert an alerting system sent to one. A detail that cannot be read is taken to have, since it cannot be shown not to.
func fromWebhook(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var d triggerDetail
	if json.Unmarshal(raw, &d) != nil {
		return true
	}
	return d.Webhook || slices.ContainsFunc(append(d.Alerts, d.Alert), (*AlertEvent).fromWebhook)
}

// fetchedAlert reports whether an alert Marmot read from an alerting system had a part in starting a run. A detail that cannot be read counts as fromWebhook.
func fetchedAlert(raw json.RawMessage) bool {
	var d triggerDetail
	if len(raw) == 0 || json.Unmarshal(raw, &d) != nil {
		return false
	}
	return d.Fetched || slices.ContainsFunc(append(d.Alerts, d.Alert), (*AlertEvent).fetched)
}

// filteredDetail reports whether a trigger detail holds only events the run-as principal may see.
func filteredDetail(raw json.RawMessage) bool {
	var d triggerDetail
	return len(raw) > 0 && json.Unmarshal(raw, &d) == nil && d.Filtered
}

// eventCountOnly replaces the events in a trigger detail with their number, for callers who may not see what the events name.
func eventCountOnly(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var d triggerDetail
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil
	}
	n := len(d.Events) + len(d.Alerts) + d.Dropped
	if len(d.Alerts) == 0 && d.Alert != nil {
		n++
	}
	out, _ := json.Marshal(map[string]int{"event_count": n})
	return out
}
