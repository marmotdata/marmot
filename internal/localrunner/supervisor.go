package localrunner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	// pollInterval is how often each replica looks at what is switched on.
	pollInterval = 5 * time.Second
	// checkInterval and checkTimeout bound how long a lost lock goes unnoticed: five seconds between them.
	checkInterval = 2 * time.Second
	checkTimeout  = 3 * time.Second
	// leaseFresh is how recent the last check of the lock must be for this replica to act as its holder.
	leaseFresh = checkInterval + checkTimeout
	// takeoverWait is how long a new holder waits before it starts a runner. Whoever held the lock before kills its own within leaseFresh, so there are never two.
	takeoverWait = 15 * time.Second
	// changeDebounce lets a few changes in a row cause one restart.
	changeDebounce = 2 * time.Second
	// changeLimit is the longest a change waits for more of them. With pollInterval before it is seen, whatever was switched off or denied stops within ten seconds, however often something else changes.
	changeLimit = 4 * time.Second
	// restartDrain is how long a tool already running may take to finish when the child is replaced or no longer needed: any time a tool may take at all, since it takes nothing new meanwhile.
	restartDrain = pluginserve.ToolTimeout + 5*time.Second
	// shutdownDrain is what it has instead when the server itself is stopping, which cannot wait that long.
	shutdownDrain = 10 * time.Second
	// killAfter is how long a child that was told to stop at once has before it is killed.
	killAfter = 2 * time.Second
	// prepareTimeout bounds what getting ready to start asks of the database, which ends well before another replica could have taken over and started.
	prepareTimeout = 5 * time.Second
	minBackoff     = time.Second
	maxBackoff     = time.Minute
	// healthyAfter is how long a child must last for the next restart to be quick again.
	healthyAfter = 5 * time.Minute
	// unconnectedLimit is how long a child may go without a connection before it is replaced. A new one trusts keys that were replaced outright, which a running one never does.
	unconnectedLimit = 2 * time.Minute
)

// Status says what the local runner is doing on this replica.
type Status string

const (
	// StatusDisabled is plugins.local_runner.enabled set to false.
	StatusDisabled Status = "disabled"
	// StatusIdle is no pipeline here with a tool or trigger switched on, so nothing runs.
	StatusIdle Status = "idle"
	// StatusWaiting is another replica holding the lock, which runs the local runner for all of them.
	StatusWaiting Status = "waiting_for_lock"
	// StatusLeading is this replica running it. Healthy says whether it is up and connected.
	StatusLeading Status = "leading"
	// StatusNeedsEncryptionKey is server.encryption_key not being set, without which there are no signing keys.
	StatusNeedsEncryptionKey Status = "needs_encryption_key"
	// StatusPolicyInvalid is a mistake in the policy file. No tool runs until it is fixed.
	StatusPolicyInvalid Status = "policy_invalid"
	// StatusStopped is every agent having been stopped. The runner stays down until they are resumed.
	StatusStopped Status = "stopped"
	// StatusPooler is a connection pooler between Marmot and its database, through which the lock cannot be held.
	StatusPooler Status = "pooler"
)

// Problem is one pipeline whose tools are on but cannot be served, and why.
type Problem struct {
	Pipeline string `json:"pipeline"`
	Message  string `json:"message"`
}

// WatchProblem is a trigger that is on and whose watch keeps ending, and why. The pipeline's tools are served all the same.
type WatchProblem struct {
	Pipeline, Trigger, Message string
}

// State is what the local runner is doing on this replica and how well.
type State struct {
	Status Status `json:"status"`
	// Healthy is set while this replica's runner is connected and taking tools.
	Healthy bool `json:"healthy"`
	// Message explains a state that needs someone's attention, or why the runner is not healthy yet.
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
	// Restarts counts how often the runner ended on its own since this replica last took the lock.
	Restarts int       `json:"restarts"`
	Problems []Problem `json:"problems,omitempty"`
	// Watches are the triggers that are on and do not manage to watch.
	Watches []WatchProblem `json:"-"`
	// AuditFaults are the audit files that were found gone, changed or cut short. They stay here, and in the database, as evidence.
	AuditFaults []AuditFault `json:"audit_faults,omitempty"`
}

// AuditFault is an audit file that no longer matches what the database recorded of it.
type AuditFault struct {
	File    string    `json:"file"`
	Message string    `json:"message"`
	Found   time.Time `json:"found"`
}

// wanted is what the local runner should be serving.
type wanted struct {
	pipelines []pipeline
	problems  []Problem
	// fingerprint changes with anything the child would have to be restarted for.
	fingerprint string
	// noKey is set when there is no encryption key.
	noKey bool
	// held is set while every agent is stopped, and then no child runs.
	held bool
}

// backend is what the supervisor needs of the rest of Marmot.
type backend interface {
	want(ctx context.Context) (*wanted, error)
	// held reports whether every agent is stopped.
	held(ctx context.Context) (bool, error)
	// open starts what the child connects to, and close stops it. Both may be called again.
	open(ctx context.Context) error
	close()
	// openOnEveryReplica is whether replicas without the lock need it open too, to pass tools on to the one with it.
	openOnEveryReplica() bool
	// tookLock is called when this replica takes the lock.
	tookLock()
	// prepare makes what the child is told, with a new credential. It may take long, and keeps its own time limits.
	prepare(ctx context.Context, w *wanted) (*frame, error)
	// auditHead records the child's audit log growing.
	auditHead(path, head string, lines int64)
	// ended is called once a child is gone, with the lock still held, and takes its credential away.
	ended()
}

// supervisor runs at most one child, on at most one replica, while something is switched on.
type supervisor struct {
	backend backend
	locker  locker
	start   starter
	wake    chan struct{}
	// takeover is takeoverWait, shorter only in tests that have no other replica.
	takeover time.Duration
	// logged are the problems the last look found, which only the loop touches.
	logged []Problem

	// The fields below belong to the loop.
	changed      string
	changedAt    time.Time
	changedSince time.Time
	retryAt      time.Time
	backoff      time.Duration
	refused      string
	opened       bool

	mu       sync.Mutex
	held     *held
	running  *running
	state    State
	restarts int
}

// held is the lock while this replica has it. lost and ok are guarded by the supervisor's mu.
type held struct {
	lease   lease
	since   time.Time
	ok      time.Time
	lost    bool
	cancel  context.CancelFunc
	watched chan struct{}
}

// fresh reports whether the lock was held a moment ago. The wall clock is compared as well as the monotonic one, which stands still while a machine is suspended.
func (h *held) fresh(now time.Time) bool {
	return !h.lost && now.Sub(h.ok) < leaseFresh && now.Round(0).Sub(h.ok.Round(0)).Abs() < leaseFresh
}

// running is the child and what it said. Everything but child, fingerprint and started is guarded by the supervisor's mu.
type running struct {
	child       child
	fingerprint string
	audit       string
	started     time.Time

	connected   bool
	changedAt   time.Time
	message     string
	policyFault bool
	problems    []Problem
	watches     []WatchProblem
}

func newSupervisor(b backend, l locker, start starter) *supervisor {
	return &supervisor{backend: b, locker: l, start: start, takeover: takeoverWait, wake: make(chan struct{}, 1), state: State{Status: StatusIdle, Since: time.Now()}}
}

func (s *supervisor) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// shownError is an error whose text may be shown to users.
type shownError struct{ error }

// shown is what the state says of err. The state goes to users, so an error that may carry a database's host or a query is only in the log.
func shown(err error) string {
	var e shownError
	if errors.As(err, &e) {
		return e.Error()
	}
	return "it could not start; Marmot's log says why"
}

// run supervises until ctx ends, then stops the child and gives up the lock.
func (s *supervisor) run(ctx context.Context) {
	for {
		next := pollInterval
		_ = fault.Try(nil, "Looking after the local runner failed", func() error { next = s.step(ctx); return nil })
		select {
		case <-ctx.Done():
			s.standDown(ctx)
			return
		case <-s.wake:
		case <-time.After(next):
		}
	}
}

// logProblems says once, not at every look, why a pipeline with tools on is not served.
func (s *supervisor) logProblems(problems []Problem) {
	for _, p := range problems {
		if !slices.Contains(s.logged, p) {
			log.Warn().Str("pipeline", p.Pipeline).Str("reason", p.Message).Msg("The local runner cannot serve a pipeline's tools")
		}
	}
	s.logged = problems
}

// step does what is due and returns when to look again.
func (s *supervisor) step(ctx context.Context) time.Duration {
	wantCtx, cancel := context.WithTimeout(ctx, pollInterval)
	w, err := s.backend.want(wantCtx)
	cancel()
	if ctx.Err() != nil {
		return 0
	}
	if err != nil {
		// Nothing is stopped for it: the lock's own check decides that.
		log.Warn().Err(err).Msg("Could not read which pipelines have tools switched on")
		return pollInterval
	}
	s.logProblems(w.problems)
	switch {
	case w.noKey && len(w.pipelines) > 0:
		s.standDown(ctx)
		s.set(StatusNeedsEncryptionKey, "plugin tools need server.encryption_key to be set", w.problems)
		return pollInterval
	case len(w.pipelines) == 0:
		s.standDown(ctx)
		s.set(StatusIdle, "", w.problems)
		return pollInterval
	}

	if s.backend.openOnEveryReplica() {
		if err := s.open(ctx); err != nil {
			if s.set(StatusWaiting, shown(err), w.problems) {
				log.Warn().Err(err).Msg("Could not listen for the local runner")
			}
			return pollInterval
		}
	}
	if !s.lead(ctx, w) {
		return pollInterval
	}
	return s.supervise(ctx, w)
}

// lead reports whether this replica holds the lock, taking it when it is free.
func (s *supervisor) lead(ctx context.Context, w *wanted) bool {
	s.mu.Lock()
	h := s.held
	lost := h != nil && h.lost
	s.mu.Unlock()
	if h != nil && !lost {
		return true
	}
	if lost {
		s.dropLost(h)
	}

	lockCtx, cancel := context.WithTimeout(ctx, 2*pollInterval)
	defer cancel()
	l, err := s.locker.TryLock(lockCtx)
	switch {
	case errors.Is(err, errPooler):
		if s.set(StatusPooler, err.Error(), w.problems) {
			log.Error().Msg("The local runner cannot start: " + err.Error())
		}
		return false
	case errors.Is(err, errHeld):
		if s.set(StatusWaiting, "", w.problems) {
			log.Info().Msg("Another Marmot runs the local runner; this one stands by")
		}
		return false
	case err != nil:
		message := "could not ask the database for the lock; Marmot's log says why"
		if errors.As(err, new(shownError)) {
			message = shown(err)
		}
		if s.set(StatusWaiting, message, w.problems) {
			log.Warn().Err(err).Msg("Could not take the local runner's lock")
		}
		return false
	}

	now := time.Now()
	watchCtx, stop := context.WithCancel(context.Background())
	h = &held{lease: l, since: now, ok: now, cancel: stop, watched: make(chan struct{})}
	s.mu.Lock()
	s.held = h
	s.restarts = 0
	s.mu.Unlock()
	s.retryAt, s.backoff, s.refused, s.changed = time.Time{}, 0, "", ""
	s.backend.tookLock()
	// Unguarded: it ends the panics of the check, and stopping the child calls only the system
	go s.watch(watchCtx, h)
	log.Info().Dur("starting_in", s.takeover).Msg("This Marmot runs the local runner")
	return true
}

// watch checks the lock and kills the child the moment it may be lost. It works alone, so nothing the loop is waiting for delays it.
func (s *supervisor) watch(ctx context.Context, h *held) {
	defer close(h.watched)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(checkInterval):
		}
		checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
		err := fault.Try(nil, "Checking the local runner's lock failed", func() error { return h.lease.Check(checkCtx) })
		cancel()
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		s.mu.Lock()
		// A check that comes back after the machine was suspended says nothing about the time in between, when another replica may have started.
		if err == nil && !h.fresh(now) {
			err = errors.New("it went unchecked for too long")
		}
		if err == nil {
			h.ok = now
			s.mu.Unlock()
			continue
		}
		h.lost = true
		if s.running != nil {
			s.running.child.Kill()
		}
		s.mu.Unlock()
		log.Error().Err(err).Msg("Lost the local runner's lock; stopped the runner")
		s.poke()
		return
	}
}

// dropLost clears up after a lost lock. The credential is left to the next holder, which has replaced it or will.
func (s *supervisor) dropLost(h *held) {
	<-h.watched
	h.lease.Release()
	s.mu.Lock()
	r := s.running
	s.held, s.running = nil, nil
	s.mu.Unlock()
	if r != nil {
		<-r.child.Done()
	}
	if !s.backend.openOnEveryReplica() {
		s.shut()
	}
}

// supervise starts, restarts or leaves the child, with the lock held.
func (s *supervisor) supervise(ctx context.Context, w *wanted) time.Duration {
	now := time.Now()
	s.mu.Lock()
	since, r := s.held.since, s.running
	s.mu.Unlock()

	if r != nil {
		select {
		case <-r.child.Done():
			s.exited(r)
			r = nil
		default:
		}
	}
	if w.held {
		s.hold(ctx, r, w)
		return pollInterval
	}
	if r == nil {
		if wait := s.takeover - now.Sub(since); wait > 0 {
			s.set(StatusLeading, "starting", w.problems)
			return min(wait, pollInterval)
		}
		if s.refused != "" && s.refused == w.fingerprint {
			return pollInterval
		}
		s.refused = ""
		if wait := s.retryAt.Sub(now); wait > 0 {
			return min(wait, pollInterval)
		}
		s.launch(ctx, w)
		return pollInterval
	}

	if w.fingerprint == r.fingerprint {
		s.changed = ""
		s.mu.Lock()
		stuck := !r.connected && now.Sub(r.changedAt) > unconnectedLimit
		s.mu.Unlock()
		if stuck {
			log.Warn().Msg("The local runner has not been connected for a while; replacing it")
			s.stopChild(ctx, r)
			return 0
		}
		s.refresh(r, w.problems)
		return pollInterval
	}
	if s.changed == "" {
		s.changedSince = now
	}
	if s.changed != w.fingerprint {
		s.changed, s.changedAt = w.fingerprint, now
	}
	if wait := min(changeDebounce-now.Sub(s.changedAt), changeLimit-now.Sub(s.changedSince)); wait > 0 {
		return wait
	}
	log.Info().Msg("The pipelines with tools on changed; restarting the local runner")
	s.changed, s.backoff, s.retryAt = "", 0, time.Time{}
	s.stopChild(ctx, r)
	// Stopping can take minutes, so what to start is read again.
	return 0
}

// stoppedMessage is what the state says while every agent is stopped.
const stoppedMessage = "stopped with every agent; it starts again when they are resumed"

// hold stops the child, giving what it is running shutdownDrain to end, and keeps the lock, so nothing has to wait for it when the agents are resumed.
func (s *supervisor) hold(ctx context.Context, r *running, w *wanted) {
	if r != nil {
		log.Info().Msg("Every agent was stopped; stopping the local runner")
		short, cancel := context.WithCancel(ctx)
		cancel()
		s.stopChild(short, r)
	}
	s.changed, s.refused, s.backoff, s.retryAt = "", "", 0, time.Time{}
	s.set(StatusStopped, stoppedMessage, w.problems)
}

// launch starts a child, unless the lock has gone meanwhile.
func (s *supervisor) launch(ctx context.Context, w *wanted) {
	fail := func(err error) {
		s.later()
		s.set(StatusLeading, shown(err), w.problems)
		log.Error().Err(err).Msg("Could not start the local runner")
	}
	if err := s.open(ctx); err != nil {
		fail(err)
		return
	}
	s.mu.Lock()
	ok := s.held.fresh(time.Now())
	s.mu.Unlock()
	if !ok {
		s.poke()
		return
	}
	s.set(StatusLeading, "starting; it reads its audit log first, and no tool runs until that is done", w.problems)
	f, err := s.backend.prepare(ctx, w)
	if err != nil {
		fail(err)
		return
	}
	now := time.Now()
	r := &running{fingerprint: w.fingerprint, audit: f.Audit.Path, started: now, changedAt: now, message: "starting"}

	// Holding mu from the last look at the lock until the child is known to watch leaves no moment when a lost lock would miss it.
	s.mu.Lock()
	if !s.held.fresh(time.Now()) {
		s.mu.Unlock()
		s.poke()
		return
	}
	c, err := s.start(f, func(rep report) { s.report(r, rep) })
	if err != nil {
		s.mu.Unlock()
		fail(err)
		return
	}
	r.child = c
	s.running = r
	s.mu.Unlock()
	go func() { <-c.Done(); s.poke() }()
	s.set(StatusLeading, "starting", w.problems)
	log.Info().Int("pipelines", len(w.pipelines)).Msg("Started the local runner")
}

// report takes in what a child says.
func (s *supervisor) report(r *running, rep report) {
	if rep.Event == reportAudit {
		s.backend.auditHead(r.audit, rep.Head, rep.Lines)
		return
	}
	s.mu.Lock()
	switch rep.Event {
	case reportConnected:
		r.connected, r.message, r.changedAt = true, "", time.Now()
	case reportDisconnected:
		r.connected, r.message, r.changedAt = false, "reconnecting", time.Now()
	case reportProblem:
		r.problems = append(r.problems, Problem{Pipeline: rep.Pipeline, Message: rep.Message})
	case reportWatch:
		r.watches = slices.DeleteFunc(r.watches, func(p WatchProblem) bool { return p.Pipeline == rep.Pipeline && p.Trigger == rep.Trigger })
		if rep.Message != "" {
			r.watches = append(r.watches, WatchProblem{Pipeline: rep.Pipeline, Trigger: rep.Trigger, Message: rep.Message})
		}
	case reportPolicyInvalid:
		r.policyFault, r.message = true, rep.Message
	case reportFailed:
		r.message = rep.Message
	}
	s.mu.Unlock()
	s.poke()
}

// exited takes note of a child that ended on its own, and when to try again.
func (s *supervisor) exited(r *running) {
	s.mu.Lock()
	s.running = nil
	fault, message := r.policyFault, r.message
	if !fault {
		s.restarts++
	}
	s.mu.Unlock()
	s.backend.ended()
	if fault {
		s.refused = r.fingerprint
		s.set(StatusPolicyInvalid, message, r.problems)
		log.Error().Msg("No plugin tool runs until this is fixed: " + message)
		return
	}
	if time.Since(r.started) >= healthyAfter {
		s.backoff = 0
	}
	s.later()
	if message == "" || message == "starting" {
		message = "it ended unexpectedly"
	}
	s.set(StatusLeading, message, r.problems)
	log.Warn().Str("reason", message).Dur("retry_in", s.backoff).Msg("The local runner ended")
}

// later puts the next start off, twice as long each time.
func (s *supervisor) later() {
	s.backoff = min(max(s.backoff*2, minBackoff), maxBackoff)
	s.retryAt = time.Now().Add(s.backoff)
}

// finishingMessage is what the state says while the child ends what it runs, before it is replaced or stops for good.
const finishingMessage = "finishing what it is running before it stops"

// stopChild stops the child, once what it is running has ended, and takes its credential away. Its credential has to last until then, or Marmot would cut the connection its tools run over.
func (s *supervisor) stopChild(ctx context.Context, r *running) {
	s.mu.Lock()
	// It takes nothing new from here on.
	r.connected, r.message, r.changedAt = false, finishingMessage, time.Now()
	s.mu.Unlock()
	stopCtx, cut := context.WithCancel(ctx)
	// Unguarded: it ends the panics of what it calls, and cut only cancels a context
	go s.cutWhenHeld(stopCtx, cut)
	r.child.Stop(stopCtx)
	cut()
	s.mu.Lock()
	s.running = nil
	lost := s.held == nil || s.held.lost
	s.mu.Unlock()
	if !lost {
		s.backend.ended()
	}
}

// cutWhenHeld calls cut once every agent is stopped, so what is running gets shutdownDrain and no longer. The loop cannot look while it waits for a child to stop. When the switch cannot be read nothing is cut off.
func (s *supervisor) cutWhenHeld(ctx context.Context, cut context.CancelFunc) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(checkInterval):
		}
		readCtx, cancel := context.WithTimeout(ctx, checkTimeout)
		var held bool
		err := fault.Try(nil, "Looking whether every agent was stopped failed", func() (err error) { held, err = s.backend.held(readCtx); return err })
		cancel()
		if err == nil && held {
			log.Info().Msg("Every agent was stopped; the local runner ends what it is still running")
			cut()
			return
		}
	}
}

// standDown stops everything: the child first, then the lock, then what the child connects to, so nothing outlives the lock.
func (s *supervisor) standDown(ctx context.Context) {
	s.mu.Lock()
	h, r := s.held, s.running
	s.mu.Unlock()
	if r != nil {
		s.stopChild(ctx, r)
	}
	if h != nil {
		h.cancel()
		<-h.watched
		h.lease.Release()
		s.mu.Lock()
		s.held = nil
		s.mu.Unlock()
	}
	s.shut()
	s.changed, s.refused = "", ""
}

func (s *supervisor) open(ctx context.Context) error {
	if s.opened {
		return nil
	}
	if err := s.backend.open(ctx); err != nil {
		return fmt.Errorf("getting ready for the local runner: %w", err)
	}
	s.opened = true
	return nil
}

func (s *supervisor) shut() {
	if s.opened {
		s.backend.close()
		s.opened = false
	}
}

// refresh sets the state from what a running child last said.
func (s *supervisor) refresh(r *running, problems []Problem) {
	s.mu.Lock()
	message := r.message
	s.mu.Unlock()
	s.set(StatusLeading, message, problems)
}

// set records the state and reports whether the status or its message changed.
func (s *supervisor) set(status Status, message string, problems []Problem) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := s.state.Status != status || s.state.Message != message
	if s.state.Status != status {
		s.state.Since = time.Now()
	}
	s.state.Status, s.state.Message, s.state.Problems = status, message, problems
	return changed
}

// current is the state with what the running child said since the loop last looked.
func (s *supervisor) current() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.state
	out.Restarts = s.restarts
	out.Problems = append([]Problem(nil), s.state.Problems...)
	if s.running != nil && s.held != nil && !s.held.lost {
		out.Healthy = s.running.connected
		out.Message = s.running.message
		out.Problems = append(out.Problems, s.running.problems...)
		out.Watches = slices.Clone(s.running.watches)
	}
	return out
}

// mayRoute fails when this replica has a child but can no longer be sure it holds the lock, in which case another may be running by now.
func (s *supervisor) mayRoute() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != nil && !s.held.fresh(time.Now()) {
		return errors.New("this Marmot is no longer sure it runs the local runner")
	}
	return nil
}
