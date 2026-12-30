package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// How an event becomes a run. Every event that matches a task is recorded once and then decided for that task under a lock on the task, so replicas handling different events for the same task decide one at a time and the rate controls hold exactly: a repeat of the same problem within the cooldown is recorded and not run, a flood is held for a person, and what arrives while a run waits or runs is coalesced into it, queued behind it or ignored, as the task says.

// Alert origins, as a run's alerts record them.
const (
	AlertOriginRunner  = "runner"
	AlertOriginWebhook = "webhook"
)

const (
	// alertWindow is the dedupe window: the same fingerprint within this long of the event last recorded for it is that event again, however many replicas or runners deliver it. It is also the width of the bucket in the table's unique key.
	alertWindow = 5 * time.Minute
	// breakerWindow is how far back the circuit breaker counts refires.
	breakerWindow = 24 * time.Hour
	// eventGather is how long a run started by Marmot's own events waits for more: an ingestion changes many assets at once.
	eventGather = 30 * time.Second
	// maxHeldReleased bounds the held events one release reads; the rest are counted.
	maxHeldReleased = 200
)

// Match outcomes.
const (
	matchStarted   = "started"
	matchCoalesced = "coalesced"
	matchCooldown  = "cooldown"
	matchBusy      = "busy"
	matchQueueFull = "queue_full"
	matchHeld      = "held"
	matchPaused    = "paused"
	matchBreaker   = "breaker"
	matchDisabled  = "disabled"
	// matchFailed is an event Marmot could not decide in time. Until it is decided one is waiting.
	matchFailed = "failed"
)

// ErrNoHeldEvents is returned when a task has no held events to run or discard.
var ErrNoHeldEvents = errors.New("this agent has no held events")

// AlertEvent is a cluster problem or an alert as a run sees it: where it came from, what it is about and, apart from that, what untrusted text came with it.
type AlertEvent struct {
	EventID string `json:"event_id"`
	// Origin is runner, for a plugin's trigger, or webhook, for an alerting system.
	Origin string `json:"origin"`
	// Plugin is the runner's plugin or the alerting system.
	Plugin string `json:"plugin,omitempty"`
	// Source is the runner source or alert source it came through.
	Source string `json:"source,omitempty"`
	// Trigger is the runner's trigger; Event is the event as a task chooses it, such as workload_unhealthy, alert.resolved or webhook.received.
	Trigger     string             `json:"trigger,omitempty"`
	Event       string             `json:"event,omitempty"`
	Target      *agent.AlertTarget `json:"target,omitempty"`
	Facts       map[string]any     `json:"facts,omitempty"`
	ObservedAt  time.Time          `json:"observed_at"`
	Fingerprint string             `json:"fingerprint"`
	// Detail and Labels are untrusted text.
	Detail string            `json:"detail,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	// Payload is the body of a request to a generic webhook, untrusted text without its credentials, and PayloadCut says that only its start was kept.
	Payload    string `json:"payload,omitempty"`
	PayloadCut bool   `json:"payload_cut,omitempty"`
} // @name TaskAlertEvent

// fromWebhook reports whether whoever can send to a webhook wrote the event. e may be nil.
func (e *AlertEvent) fromWebhook() bool {
	return e != nil && (e.Origin == AlertOriginWebhook || e.Event == EventWebhookReceived)
}

// fetched reports whether the event is an alert Marmot read from an alerting system, whose labels and summary whoever can raise one writes. Anything that is not from a plugin or a webhook counts. e may be nil.
func (e *AlertEvent) fetched() bool {
	return e != nil && e.Origin != AlertOriginRunner && !e.fromWebhook()
}

func (e *AlertEvent) context() *agent.AlertContext {
	if e == nil {
		return nil
	}
	trigger := e.Trigger
	if trigger == "" {
		trigger = e.Event
	}
	facts, target := e.doubtful()
	return &agent.AlertContext{
		NamesOnly: len(facts)+len(target) == 0, DoubtfulFacts: facts, DoubtfulTarget: target,
		Origin: e.Origin, Source: e.Source, Trigger: trigger, Target: e.Target, Facts: e.Facts,
		ObservedAt: e.ObservedAt, Detail: e.Detail, Labels: e.Labels,
		Webhook: e.Event == EventWebhookReceived, Payload: e.Payload, PayloadCut: e.PayloadCut,
	}
}

func (e *AlertEvent) incoming(kind string) *incoming {
	condition, _ := e.Facts["condition"].(string)
	event := e.Event
	if kind == SourcePlugin {
		event = e.Trigger
	}
	return &incoming{
		kind: kind, plugin: e.Plugin, source: e.Source, event: event, condition: condition,
		target: e.Target, labels: e.Labels, alert: e, fingerprint: e.Fingerprint,
	}
}

// startTriggers subscribes to the runners' trigger events, when this instance serves plugins. Events reach only the replica holding a runner's session; deduplication across replicas is in the database.
func (s *Service) startTriggers(ctx context.Context) {
	if s.triggers == nil || s.store.db == nil {
		return
	}
	s.unsubscribe = s.triggers.SubscribeTriggers(func(_ context.Context, ev pluginserve.VerifiedTriggerEvent) {
		// The handler's context ends with the hub; the service's with Stop.
		hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := again(hctx, func() error { return s.HandleTriggerEvent(hctx, ev) }); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Str("source", ev.Source).Str("trigger", ev.Trigger).Msg("A trigger event could not be recorded and is lost")
		}
	})
}

// HandleTriggerEvent records a verified runner event and starts the tasks it matches. It returns nil for an event another replica handled, and for one whose trigger was switched off after its runner sent it.
func (s *Service) HandleTriggerEvent(ctx context.Context, ev pluginserve.VerifiedTriggerEvent) error {
	if on, err := triggerOn(ctx, s.store.db, ev.Source, ev.Trigger); err != nil || !on {
		return err
	}
	plugin, err := s.store.sourcePlugin(ctx, ev.Source)
	if err != nil {
		return err
	}
	alert := &AlertEvent{
		Origin: AlertOriginRunner, Plugin: plugin, Source: ev.Source, Trigger: ev.Trigger, Event: ev.Trigger,
		Facts: ev.Facts, ObservedAt: ev.ObservedAt.UTC(), Fingerprint: ev.Fingerprint, Detail: untrustedDetail(ev.Detail),
	}
	if ev.Target.Name != "" {
		alert.Target = &agent.AlertTarget{Kind: string(ev.Target.Kind), Namespace: ev.Target.Namespace, Name: ev.Target.Name}
	}
	_, err = s.deliver(ctx, alert.incoming(SourcePlugin), ev.Enrolment)
	return err
}

// deliver records an event once and decides it for every task it matches. It reports how many tasks it matched: zero, with no error, for an event another replica already recorded.
func (s *Service) deliver(ctx context.Context, ev *incoming, enrolment string) (int, error) {
	tasks, err := s.store.eventTasks(ctx, ev.kind)
	if err != nil {
		return 0, err
	}
	return s.deliverTo(ctx, tasks, ev, enrolment)
}

func (s *Service) deliverTo(ctx context.Context, tasks []*Task, ev *incoming, enrolment string) (int, error) {
	matched := listening(tasks, ev)
	if len(matched) == 0 {
		return 0, nil
	}
	id, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) { return recordEvent(ctx, tx, ev, enrolment, matched, s.now()) })
	if err != nil || id == "" {
		return 0, err
	}
	s.decideAll(ctx, matched, ev, id)
	return len(matched), nil
}

// listening returns the tasks an event matches.
func listening(tasks []*Task, ev *incoming) []*Task {
	var matched []*Task
	for _, t := range tasks {
		if t.Trigger.On.matches(ev) {
			matched = append(matched, t)
		}
	}
	return matched
}

// decideAll decides a recorded event for each task it matched.
func (s *Service) decideAll(ctx context.Context, matched []*Task, ev *incoming, id string) {
	if ev.alert != nil {
		ev.alert.EventID = id
	}
	for _, t := range matched {
		s.decide(ctx, t.ID, ev, id)
	}
}

// dispatch decides what one waiting event does for one task, records it and returns the outcome. An event decided already, or whose task is gone, is left as it is.
func (s *Service) dispatch(ctx context.Context, taskID string, ev *incoming, eventID string) (string, error) {
	now := s.now()
	key := truncate(ev.repeatKey(), 1000)
	tripped, flooded := false, false
	var t *Task
	// Read before the transaction, which would otherwise hold its connection while this waits for another
	off := s.actionsAllowed(ctx, nil)
	outcome, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) {
		if err := lockTaskEvents(ctx, tx, taskID); err != nil {
			return "", err
		}
		var waits bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_trigger_matches WHERE event_id = $1 AND task_id = $2 AND outcome = 'waiting')`, eventID, taskID).Scan(&waits); err != nil || !waits {
			return "", err
		}
		// Held until this is decided, so whoever pauses the task or takes it over finds the run this may start and cancels it
		cur, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1 FOR SHARE OF t`, taskID))
		if err != nil {
			return "", err
		}
		t = cur
		record := func(outcome, runID string) (string, error) {
			_, err := tx.Exec(ctx, `
				UPDATE task_trigger_matches SET target_key = $3, outcome = $4, run_id = $5, created_at = $6, reason = '', next_try_at = NULL
				WHERE event_id = $1 AND task_id = $2`,
				eventID, taskID, key, outcome, nullUUID(runID), now)
			return outcome, err
		}
		if !cur.Enabled || cur.Trigger.Type != TriggerEvent || !cur.Trigger.On.matches(ev) || s.models == nil || cur.resting(now) {
			return record(matchDisabled, "")
		}
		if ev.kind == SourcePlugin {
			// It can have waited here since it was recorded.
			if on, err := triggerOn(ctx, tx, ev.source, ev.event); err != nil {
				return "", err
			} else if !on {
				return record(matchDisabled, "")
			}
		}
		cooldown := time.Duration(cur.Trigger.CooldownSeconds) * time.Second

		if ev.target != nil {
			window := cooldown
			if window == 0 {
				window = defaultEventCooldownSeconds * time.Second
			}
			hit, err := s.checkBreaker(ctx, tx, cur, ev, window, now)
			if err != nil {
				return "", err
			}
			if hit {
				tripped = true
				return record(matchBreaker, "")
			}
		}
		if errors.Is(off, actions.ErrPaused) {
			// Every agent is stopped, also one that only reads
			return record(matchPaused, "")
		}
		if off != nil || cur.ActionsPaused {
			acts, err := cur.hasBindings(ctx, tx)
			if err != nil {
				return "", err
			}
			switch {
			case !acts:
			case cur.ActionsPaused || isDecision(off):
				// A task that acts does not start on an event while its actions are switched off: the event is recorded and nothing runs.
				return record(matchPaused, "")
			default:
				return "", fmt.Errorf("%w: %w", errPauseUnknown, off)
			}
		}
		if cooldown > 0 {
			var recent bool
			err := tx.QueryRow(ctx, `
				SELECT EXISTS (SELECT 1 FROM task_trigger_matches
					WHERE task_id = $1 AND target_key = $2 AND outcome IN ('started', 'coalesced') AND created_at > $3)`,
				taskID, key, now.Add(-cooldown)).Scan(&recent)
			if err != nil {
				return "", fmt.Errorf("checking the repeat control: %w", err)
			}
			if recent {
				return record(matchCooldown, "")
			}
		}
		// A flood is counted over what would have run or waited, so the same problem repeating within its cooldown never holds a task.
		var lately int
		err = tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM task_trigger_matches
			WHERE task_id = $1 AND created_at > $2 AND outcome IN ('started', 'coalesced', 'busy', 'queue_full', 'held')`,
			taskID, now.Add(-floodWindow*time.Second)).Scan(&lately)
		if err != nil {
			return "", fmt.Errorf("counting recent events: %w", err)
		}
		if lately >= FloodThreshold {
			flooded = cur.HeldEvents == 0
			return record(matchHeld, "")
		}

		pending, err := pendingEventRuns(ctx, tx, taskID)
		if err != nil {
			return "", err
		}
		switch cur.Trigger.Concurrency {
		case ConcurrencyIgnore:
			var running bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_runs WHERE task_id = $1 AND status = 'running')`, taskID).Scan(&running); err != nil {
				return "", fmt.Errorf("checking for a run in progress: %w", err)
			}
			if running || len(pending) > 0 {
				return record(matchBusy, "")
			}
		case ConcurrencyQueue:
			if len(pending) >= cur.Trigger.QueueLimit {
				return record(matchQueueFull, "")
			}
		default:
			if len(pending) > 0 {
				if err := appendToRun(ctx, tx, pending[0], ev); err != nil {
					return "", err
				}
				return record(matchCoalesced, pending[0])
			}
		}
		detail := &triggerDetail{Events: []CatalogEvent{}}
		addEvent(detail, ev)
		runID, err := insertEventRun(ctx, tx, taskID, detail, now.Add(gatherFor(ev.kind, cur.Trigger.Concurrency)))
		if err != nil {
			return "", err
		}
		return record(matchStarted, runID)
	})
	if err != nil || outcome == "" {
		return "", err
	}
	if tripped {
		s.events.invalidate()
		s.needsYou(ctx, t, "Agent tools paused",
			fmt.Sprintf("The tools of %s were paused: %s kept firing after changes it made to it succeeded.", t.Name, describeTarget(ev.target)),
			map[string]any{"task_id": t.ID, "reason": "circuit_breaker", "link": TaskPath(t.ID)})
	}
	if flooded {
		s.needsYou(ctx, t, "Agent events held",
			fmt.Sprintf("%s received more than %d events in a minute. They are held: run them or discard them from the agent's page.", t.Name, FloodThreshold),
			map[string]any{"task_id": t.ID, "reason": "flood", "link": TaskPath(t.ID)})
	}
	log.Debug().Str("task_id", t.ID).Str("outcome", outcome).Msg("An event matched a task")
	return outcome, nil
}

// gatherFor is how long a new event run waits before it may start. Marmot's own events come in bursts, so a run coalescing them waits for the rest; a cluster problem or an alert, or a queued run, may start at once.
func gatherFor(kind, concurrency string) time.Duration {
	if concurrency == ConcurrencyCoalesce && (kind == SourceCatalogue || kind == SourcePipelines) {
		return eventGather
	}
	return 0
}

// checkBreaker is the circuit breaker: the target fired again within the window after an action on it succeeded. That action did not fix it, and doing it again is unlikely to; after enough of those the task's actions pause until a person looks. It reports whether this event tripped it.
func (s *Service) checkBreaker(ctx context.Context, tx pgx.Tx, cur *Task, ev *incoming, window time.Duration, now time.Time) (bool, error) {
	refired, err := actions.MarkRefired(ctx, tx, cur.ID, ev.target.Kind, ev.target.Name, window, now)
	if err != nil || !refired {
		return false, err
	}
	var refires int
	err = tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM task_action_proposals
		WHERE task_id = $1 AND target_kind = $2
		  AND split_part(target, '/', array_length(string_to_array(target, '/'), 1)) = $3
		  AND refired_at >= $4`,
		cur.ID, ev.target.Kind, ev.target.Name, now.Add(-breakerWindow)).Scan(&refires)
	if err != nil {
		return false, fmt.Errorf("counting refires: %w", err)
	}
	if refires < s.cfg.Actions.BreakerThreshold || cur.ActionsPaused {
		return false, nil
	}
	reason := fmt.Sprintf("Paused by the circuit breaker: %s fired again soon after a change to it succeeded, %d times. Look at it before resuming.",
		describeTarget(ev.target), refires)
	if _, err := tx.Exec(ctx, `
		UPDATE tasks SET actions_paused = true, actions_paused_reason = $2, actions_paused_by = 'marmot', actions_paused_at = $3
		WHERE id = $1`, cur.ID, reason, now); err != nil {
		return false, err
	}
	detail := map[string]any{"target": ev.target, "refires": refires}
	if ev.alert != nil {
		detail["event_id"] = ev.alert.EventID
	}
	if err := actions.Append(ctx, tx, now, actions.Entry{TaskID: cur.ID, Kind: EventBreakerTripped, Actor: "marmot", Detail: detail}); err != nil {
		return false, err
	}
	return true, nil
}

// pendingEventRuns lists a task's event runs waiting to start, oldest first.
func pendingEventRuns(ctx context.Context, tx pgx.Tx, taskID string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT id FROM task_runs WHERE task_id = $1 AND status = 'pending' AND triggered_by = 'event'
		ORDER BY created_at FOR UPDATE`, taskID)
	if err != nil {
		return nil, fmt.Errorf("reading waiting runs: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// addEvent puts an event into a run's detail, or counts it once the run keeps as many as it may.
func addEvent(d *triggerDetail, ev *incoming) {
	d.Webhook = d.Webhook || ev.alert.fromWebhook()
	d.Fetched = d.Fetched || ev.alert.fetched()
	if len(d.Events)+len(d.Alerts) >= maxEventsPerRun {
		d.Dropped++
		return
	}
	if ev.alert != nil {
		d.Alerts = append(d.Alerts, ev.alert)
	} else if ev.catalog != nil {
		d.Events = append(d.Events, *ev.catalog)
	}
}

func appendToRun(ctx context.Context, tx pgx.Tx, runID string, ev *incoming) error {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT trigger_detail FROM task_runs WHERE id = $1`, runID).Scan(&raw); err != nil {
		return fmt.Errorf("reading the waiting run: %w", err)
	}
	d := &triggerDetail{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, d); err != nil {
			return fmt.Errorf("decoding the waiting run: %w", err)
		}
	}
	if d.Events == nil {
		d.Events = []CatalogEvent{}
	}
	addEvent(d, ev)
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE task_runs SET trigger_detail = $2 WHERE id = $1`, runID, data)
	return err
}

func insertEventRun(ctx context.Context, tx pgx.Tx, taskID string, d *triggerDetail, at time.Time) (string, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO task_runs (task_id, status, triggered_by, trigger_detail, scheduled_for)
		VALUES ($1, 'pending', 'event', $2, $3) RETURNING id`, taskID, data, at).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("queueing the event run: %w", err)
	}
	return id, nil
}

// hasBindings reports whether the task is bound to any action.
func (t *Task) hasBindings(ctx context.Context, tx pgx.Tx) (bool, error) {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_action_bindings WHERE task_id = $1)`, t.ID).Scan(&ok); err != nil {
		return false, fmt.Errorf("reading whether the task acts: %w", err)
	}
	return ok, nil
}

func (s *store) inTx(ctx context.Context, fn func(pgx.Tx) (string, error)) (string, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	out, err := fn(tx)
	if err != nil {
		return "", err
	}
	return out, tx.Commit(ctx)
}

// recordEvent inserts an event unless the same fingerprint was recorded within alertWindow, waiting to be decided for each task it matched, and returns its id, or nothing when it was there already. Buckets alone would count an event twice when it is delivered on both sides of an edge, so the last one is looked up under a lock on the fingerprint and the unique key stays as the backstop.
func recordEvent(ctx context.Context, tx pgx.Tx, ev *incoming, enrolment string, matched []*Task, now time.Time) (string, error) {
	id := uuid.NewString()
	args, err := eventArgs(id, ev, enrolment, now)
	if err != nil {
		return "", err
	}
	if ev.fingerprint != "" {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('task_trigger:' || $1))`, ev.fingerprint); err != nil {
			return "", fmt.Errorf("locking an event: %w", err)
		}
		var seen bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_trigger_events WHERE fingerprint = $1 AND received_at > $2)`,
			ev.fingerprint, now.Add(-alertWindow)).Scan(&seen); err != nil {
			return "", fmt.Errorf("looking for the same event: %w", err)
		}
		if seen {
			return "", nil
		}
	}
	err = tx.QueryRow(ctx, insertEvent, args...).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("recording an event: %w", err)
	}
	if _, err := tx.Exec(ctx, insertMatches, matchArgs(id, matched, now)...); err != nil {
		return "", fmt.Errorf("recording whom an event is for: %w", err)
	}
	return id, nil
}

const (
	insertEvent = `
		INSERT INTO task_trigger_events (id, kind, plugin, event, fingerprint, bucket, source, trigger,
			target_kind, target_namespace, target_name, facts, detail, labels, observed_at, received_at, enrolment, payload, asset_type, providers)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
		ON CONFLICT (fingerprint, bucket) DO NOTHING
		RETURNING id`
	// One deleted since the list was read has nothing left to start
	insertMatches = `
		INSERT INTO task_trigger_matches (event_id, task_id, target_key, outcome, created_at, next_try_at)
		SELECT $1, t.id, '', 'waiting', $3, $4 FROM tasks t WHERE t.id = ANY($2::uuid[])`
)

func matchArgs(eventID string, matched []*Task, now time.Time) []any {
	ids := make([]string, 0, len(matched))
	for _, t := range matched {
		ids = append(ids, t.ID)
	}
	return []any{eventID, ids, now, now.Add(eventRetryEvery)}
}

// eventArgs are insertEvent's.
func eventArgs(id string, ev *incoming, enrolment string, now time.Time) ([]any, error) {
	var (
		payload []byte
		facts   = []byte("{}")
		labels  = []byte("{}")
		detail  string
		trigger string
		at      = now
		err     error
	)
	switch {
	case ev.alert != nil:
		a := ev.alert
		if payload, err = json.Marshal(a); err != nil {
			return nil, err
		}
		if a.Facts != nil {
			if facts, err = json.Marshal(a.Facts); err != nil {
				return nil, err
			}
		}
		if a.Labels != nil {
			if labels, err = json.Marshal(a.Labels); err != nil {
				return nil, err
			}
		}
		detail, trigger, at = a.Detail, a.Trigger, a.ObservedAt
	case ev.catalog != nil:
		if payload, err = json.Marshal(ev.catalog); err != nil {
			return nil, err
		}
		at = ev.catalog.At
	}
	fingerprint := ev.fingerprint
	if fingerprint == "" {
		// Marmot's own events happen once, on the replica that made the change, so there is nothing to deduplicate.
		fingerprint = ev.kind + ":" + uuid.NewString()
	}
	var kind, ns, name string
	if ev.target != nil {
		kind, ns, name = ev.target.Kind, ev.target.Namespace, ev.target.Name
	}
	event := ev.event
	if ev.condition != "" {
		event += "/" + ev.condition
	}
	var about assetKind
	if len(ev.assets) > 0 {
		about = ev.assets[0]
	}
	return []any{
		id, ev.kind, truncate(ev.plugin, 100), truncate(event, 160), fingerprint, now.UTC().Truncate(alertWindow),
		truncate(ev.source, 255), truncate(trigger, 100), truncate(kind, 100), truncate(ns, 253), truncate(name, 253),
		facts, truncate(detail, 2000), labels, at, now, enrolment, payload, about.typ, append([]string{}, about.providers...),
	}, nil
}

// eventTasks returns the enabled event tasks listening to one kind of source, or to any when kind is empty.
func (s *store) eventTasks(ctx context.Context, kind string) ([]*Task, error) {
	rows, err := s.db.Query(ctx, `
		SELECT `+taskColumns+` FROM tasks t
		WHERE t.enabled AND t.trigger_type = 'event' AND t.on_event IS NOT NULL
		  AND ($1 = '' OR t.on_event->>'source_kind' = $1)`, kind)
	if err != nil {
		return nil, fmt.Errorf("listing event tasks: %w", err)
	}
	defer rows.Close()
	var out []*Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("reading task: %w", err)
		}
		if t.Trigger.On != nil {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

// sourcePlugin is the plugin a served source runs, or empty when Marmot has no pipeline of that name.
func (s *store) sourcePlugin(ctx context.Context, source string) (string, error) {
	var plugin string
	err := s.db.QueryRow(ctx, `SELECT plugin_id FROM ingestion_schedules WHERE name = $1 LIMIT 1`, source).Scan(&plugin)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the plugin of %s: %w", source, err)
	}
	return plugin, nil
}

// RunHeldEvents runs a task once on every event a flood held, and releases them. Only the principal the task runs as may: the run reads with its access.
func (s *Service) RunHeldEvents(ctx context.Context, actor Actor, taskID string) (*Run, error) {
	t, err := s.toChange(ctx, actor, taskID)
	if err != nil {
		return nil, err
	}
	// The run takes the events with it, so one that is sure to fail would lose them
	if err := s.mayRun(ctx, actor, t, false); err != nil {
		return nil, err
	}
	if err := s.checkPlan(ctx); err != nil {
		return nil, err
	}
	if err := s.checkBudget(ctx, t); err != nil {
		return nil, err
	}
	now := s.now()
	runID, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) {
		if err := lockTaskEvents(ctx, tx, taskID); err != nil {
			return "", err
		}
		if err := stillRuns(ctx, tx, t); err != nil {
			return "", err
		}
		d, n, err := heldDetail(ctx, tx, taskID)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", ErrNoHeldEvents
		}
		runID, err := insertEventRun(ctx, tx, taskID, d, now)
		if err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE task_trigger_matches SET outcome = 'released', run_id = $2
			WHERE task_id = $1 AND outcome = 'held'`, taskID, runID); err != nil {
			return "", fmt.Errorf("releasing held events: %w", err)
		}
		return runID, nil
	})
	if err != nil {
		return nil, err
	}
	return s.store.getRun(ctx, runID, false)
}

// heldDetail builds the detail of a run on a task's held events, oldest first, and says how many there were.
func heldDetail(ctx context.Context, tx pgx.Tx, taskID string) (*triggerDetail, int, error) {
	rows, err := tx.Query(ctx, `
		SELECT e.kind, e.payload FROM task_trigger_matches m JOIN task_trigger_events e ON e.id = m.event_id
		WHERE m.task_id = $1 AND m.outcome = 'held' ORDER BY m.created_at`, taskID)
	if err != nil {
		return nil, 0, fmt.Errorf("reading held events: %w", err)
	}
	defer rows.Close()
	d := &triggerDetail{Events: []CatalogEvent{}}
	n := 0
	for rows.Next() {
		var (
			kind    string
			payload []byte
		)
		if err := rows.Scan(&kind, &payload); err != nil {
			return nil, 0, err
		}
		n++
		ev, err := storedEvent(kind, payload)
		if err != nil || n > maxHeldReleased {
			// One only counted still says what the run was started by, and an alert nobody can read may have come to a webhook.
			d.Webhook = d.Webhook || ev.alert.fromWebhook() || (err != nil && kind == SourceAlert)
			d.Fetched = d.Fetched || ev.alert.fetched()
			d.Dropped++
			continue
		}
		addEvent(d, ev)
	}
	return d, n, rows.Err()
}

// DiscardHeldEvents drops the events a flood held, without running them.
func (s *Service) DiscardHeldEvents(ctx context.Context, actor Actor, taskID string) (*Task, error) {
	if _, err := s.toChange(ctx, actor, taskID); err != nil {
		return nil, err
	}
	tag, err := s.store.db.Exec(ctx, `UPDATE task_trigger_matches SET outcome = 'discarded' WHERE task_id = $1 AND outcome = 'held'`, taskID)
	if err != nil {
		return nil, fmt.Errorf("discarding held events: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNoHeldEvents
	}
	return s.Get(ctx, taskID)
}

// needsYou tells the task's owner that it waits for them, with what the notification links to.
func (s *Service) needsYou(ctx context.Context, t *Task, title, message string, data map[string]any) {
	if s.reporter == nil {
		return
	}
	data["task_name"] = t.Name
	s.reporter.NeedsYou(context.WithoutCancel(ctx), t, title, message, data)
}
