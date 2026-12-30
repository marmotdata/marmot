package tasks

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

const (
	// eventRefresh is how often the list of event tasks is reread, so a change made on another replica is picked up.
	eventRefresh = 30 * time.Second
	// eventBuffer is how many events may wait to be recorded. It holds a large ingestion's changes while the database is slow.
	eventBuffer = 16384
	// eventBatch and eventBatchWait bound the events recorded together, so an ingestion that changes thousands of assets costs a few statements a second.
	eventBatch     = 500
	eventBatchWait = time.Second
	// eventFlush is how long stopping waits for the events still queued to be recorded.
	eventFlush = 5 * time.Second
)

// eventRouter matches catalogue and pipeline events against event tasks in memory and hands the matches to dispatch off the caller's path. Observers run inside catalogue writes, so a match never blocks or fails one, and an event no task listens for costs nothing more.
type eventRouter struct {
	svc   *Service
	queue chan *incoming
	// dropped counts the events that found the queue full since it was last logged.
	dropped atomic.Int64

	mu    sync.RWMutex
	tasks []*Task
	stale bool
}

func newEventRouter(s *Service) *eventRouter {
	return &eventRouter{svc: s, queue: make(chan *incoming, eventBuffer), stale: true}
}

func (r *eventRouter) invalidate() {
	r.mu.Lock()
	r.stale = true
	r.mu.Unlock()
}

func (r *eventRouter) start(ctx context.Context) {
	if r.svc.store.db == nil {
		return
	}
	r.svc.wg.Add(1)
	// Unguarded: reload and record end their own panics
	go func() {
		defer r.svc.wg.Done()
		ticker := time.NewTicker(eventRefresh)
		defer ticker.Stop()
		r.reload(ctx)
		for {
			select {
			case <-ctx.Done():
				r.flush(ctx)
				return
			case <-ticker.C:
				r.reload(ctx)
			case first := <-r.queue:
				batch := r.gather(ctx, first)
				if ctx.Err() != nil {
					r.flush(ctx, batch...)
					return
				}
				r.record(ctx, batch...)
			}
		}
	}()
}

// gather waits a moment for the events that come with first.
func (r *eventRouter) gather(ctx context.Context, first *incoming) []*incoming {
	batch := []*incoming{first}
	timer := time.NewTimer(eventBatchWait)
	defer timer.Stop()
	for len(batch) < eventBatch {
		select {
		case ev := <-r.queue:
			batch = append(batch, ev)
		case <-timer.C:
			return batch
		case <-ctx.Done():
			return batch
		}
	}
	return batch
}

// flush records what is still queued when Marmot stops, since nothing else knows of it.
func (r *eventRouter) flush(ctx context.Context, batch ...*incoming) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), eventFlush)
	defer cancel()
	r.drain(ctx, batch...)
}

// drain records batch and all that is queued, until ctx ends.
func (r *eventRouter) drain(ctx context.Context, batch ...*incoming) {
	for {
		select {
		case ev := <-r.queue:
			batch = append(batch, ev)
			continue
		default:
		}
		break
	}
	for some := range slices.Chunk(batch, eventBatch) {
		r.record(ctx, some...)
	}
}

func (r *eventRouter) refreshIfStale(ctx context.Context) error {
	r.mu.RLock()
	stale := r.stale
	r.mu.RUnlock()
	if stale {
		return r.refresh(ctx)
	}
	return nil
}

// reload refreshes the list on its timer. When it cannot, the list it has stands until the next time.
func (r *eventRouter) reload(ctx context.Context) {
	defer fault.Caught(nil, "Reading event tasks failed")
	if err := r.refresh(ctx); err != nil && ctx.Err() == nil {
		log.Warn().Err(err).Msg("Reading event tasks failed")
	}
}

func (r *eventRouter) refresh(ctx context.Context) error {
	tasks, err := r.svc.store.eventTasks(ctx, "")
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.tasks, r.stale = tasks, false
	r.mu.Unlock()
	return nil
}

// publish queues an event. It never blocks: when the queue is full the event is dropped, which record logs.
func (r *eventRouter) publish(ev *incoming) {
	if !r.mayMatch(ev) {
		return
	}
	select {
	case r.queue <- ev:
	default:
		r.dropped.Add(1)
	}
}

// mayMatch reports whether a task may listen for ev.
func (r *eventRouter) mayMatch(ev *incoming) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.stale || slices.ContainsFunc(r.tasks, func(t *Task) bool {
		return t.Trigger.On.SourceKind == ev.kind && slices.Contains(t.Trigger.On.Events, ev.event)
	})
}

// record stores events for the tasks they match and decides them.
func (r *eventRouter) record(ctx context.Context, batch ...*incoming) {
	defer fault.Caught(fault.About{"events": len(batch)}, "Events could not be recorded and are lost")
	if n := r.dropped.Swap(0); n > 0 {
		log.Warn().Int64("events", n).Msg("Events came faster than they could be recorded; some are lost")
	}
	var recorded []recordedEvent
	err := again(ctx, func() error {
		// Without the list nobody knows that no task listens
		if err := r.refreshIfStale(ctx); err != nil {
			return err
		}
		r.mu.RLock()
		tasks := r.tasks
		r.mu.RUnlock()
		var err error
		recorded, err = r.svc.recordOwn(ctx, tasks, batch)
		return err
	})
	if err != nil {
		log.Warn().Err(err).Int("events", len(batch)).Msg("Events could not be recorded and are lost")
		return
	}
	r.svc.decideOwn(ctx, recorded)
}

// recordedEvent is one of Marmot's own events, stored and waiting to be decided for the tasks it matched.
type recordedEvent struct {
	id      string
	ev      *incoming
	matched []*Task
}

// recordOwn stores the events any of tasks listens to, all or none of them.
func (s *Service) recordOwn(ctx context.Context, tasks []*Task, batch []*incoming) ([]recordedEvent, error) {
	if err := s.store.resolveEnds(ctx, tasks, batch); err != nil {
		return nil, err
	}
	var out []recordedEvent
	for _, ev := range batch {
		if matched := listening(tasks, ev); len(matched) > 0 {
			out = append(out, recordedEvent{ev: ev, matched: matched})
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	now := s.now()
	_, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) {
		b := &pgx.Batch{}
		for i := range out {
			out[i].id = uuid.NewString()
			args, err := eventArgs(out[i].id, out[i].ev, "", now)
			if err != nil {
				return "", err
			}
			b.Queue(insertEvent, args...)
			b.Queue(insertMatches, matchArgs(out[i].id, out[i].matched, now)...)
		}
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return "", fmt.Errorf("recording events: %w", err)
		}
		return "", nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// decideOwn decides stored events one by one for each task, in the order they came. From the first one a flood holds, the rest for that task is held in one go.
func (s *Service) decideOwn(ctx context.Context, events []recordedEvent) {
	perTask := map[string][]recordedEvent{}
	var order []string
	for _, e := range events {
		for _, t := range e.matched {
			if _, ok := perTask[t.ID]; !ok {
				order = append(order, t.ID)
			}
			perTask[t.ID] = append(perTask[t.ID], e)
		}
	}
	for _, id := range order {
		waiting := perTask[id]
		for i, e := range waiting {
			if s.decide(ctx, id, e.ev, e.id) != matchHeld || i == len(waiting)-1 {
				continue
			}
			held, err := s.holdRest(ctx, id, waiting[i+1:])
			if err != nil {
				log.Warn().Err(err).Str("task_id", id).Msg("Events of a flood could not be held together; they are decided one by one")
			} else if held {
				break
			}
		}
	}
}

// holdRest holds the events after one a flood held, as dispatch would each of them. It reports false, having done nothing, when the task has changed so that they need deciding one by one.
func (s *Service) holdRest(ctx context.Context, taskID string, rest []recordedEvent) (bool, error) {
	now := s.now()
	out, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) {
		if err := lockTaskEvents(ctx, tx, taskID); err != nil {
			return "", err
		}
		cur, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1 FOR SHARE OF t`, taskID))
		if err != nil {
			return "", err
		}
		if !cur.Enabled || cur.ActionsPaused || cur.Trigger.Type != TriggerEvent || slices.ContainsFunc(rest, func(e recordedEvent) bool { return !cur.Trigger.On.matches(e.ev) }) {
			return "", nil
		}
		ids, keys := make([]string, len(rest)), make([]string, len(rest))
		for i, e := range rest {
			ids[i], keys[i] = e.id, truncate(e.ev.repeatKey(), 1000)
		}
		_, err = tx.Exec(ctx, `
			UPDATE task_trigger_matches m SET target_key = x.key, created_at = $4, reason = '', next_try_at = NULL,
				outcome = CASE WHEN EXISTS (SELECT 1 FROM task_trigger_matches r
					WHERE r.task_id = $1 AND r.target_key = x.key AND r.outcome IN ('started', 'coalesced') AND r.created_at > $5) THEN 'cooldown' ELSE 'held' END
			FROM unnest($2::uuid[], $3::text[]) AS x(id, key)
			WHERE m.task_id = $1 AND m.event_id = x.id AND m.outcome = 'waiting'`,
			taskID, ids, keys, now, now.Add(-time.Duration(cur.Trigger.CooldownSeconds)*time.Second))
		if err != nil {
			return "", fmt.Errorf("holding events: %w", err)
		}
		return matchHeld, nil
	})
	return out != "", err
}

// resolveEnds looks up what the two ends of each changed edge are, for the tasks that narrow lineage events to some assets. An end that is gone by now stays unknown and matches no such task.
func (s *store) resolveEnds(ctx context.Context, tasks []*Task, batch []*incoming) error {
	if tasks != nil && !slices.ContainsFunc(tasks, func(t *Task) bool {
		on := t.Trigger.On
		return slices.Contains(on.Events, EventLineageChanged) && len(on.Filter.AssetTypes)+len(on.Filter.Providers) > 0
	}) {
		return nil
	}
	var mrns []string
	for _, ev := range batch {
		if ev.event == EventLineageChanged {
			mrns = append(mrns, ev.catalog.MRN, ev.catalog.SourceMRN)
		}
	}
	if len(mrns) == 0 {
		return nil
	}
	rows, err := s.db.Query(ctx, `SELECT mrn, type, providers FROM assets WHERE mrn = ANY($1)`, mrns)
	if err != nil {
		return fmt.Errorf("reading the ends of an edge: %w", err)
	}
	ends := map[string]assetKind{}
	var (
		mrn  string
		kind assetKind
	)
	if _, err := pgx.ForEachRow(rows, []any{&mrn, &kind.typ, &kind.providers}, func() error {
		ends[mrn] = assetKind{typ: kind.typ, providers: slices.Clone(kind.providers)}
		return nil
	}); err != nil {
		return fmt.Errorf("reading the ends of an edge: %w", err)
	}
	for _, ev := range batch {
		if ev.event != EventLineageChanged {
			continue
		}
		ev.assets = nil
		for _, m := range []string{ev.catalog.MRN, ev.catalog.SourceMRN} {
			if k, ok := ends[m]; ok {
				ev.assets = append(ev.assets, k)
			}
		}
	}
	return nil
}

func assetCandidate(eventType string, a *asset.Asset, at time.Time) *incoming {
	ev := CatalogEvent{Type: eventType, At: at.UTC()}
	if a.MRN != nil {
		ev.MRN = *a.MRN
	}
	if a.Name != nil {
		ev.Name = *a.Name
	}
	return &incoming{kind: SourceCatalogue, event: eventType, catalog: &ev, assets: []assetKind{{typ: a.Type, providers: a.Providers}}}
}

// The assets that stand for tasks are left out of every event: they change because a task did, so a task woken by one would wake itself.

// AssetCreated is called when an asset is created.
func (s *Service) AssetCreated(_ context.Context, a *asset.Asset) {
	if a != nil && asset.MarmotAgentID(a) == "" {
		s.events.publish(assetCandidate(EventAssetCreated, a, s.now()))
	}
}

// AssetUpdated is called when an asset changes. A change of the schema and of something else is both a schema change and an edit.
func (s *Service) AssetUpdated(_ context.Context, a *asset.Asset, changedFields []string) {
	if a == nil || asset.MarmotAgentID(a) != "" {
		return
	}
	tell := func(event string, fields []string) {
		if len(fields) == 0 {
			return
		}
		c := assetCandidate(event, a, s.now())
		c.catalog.Detail = truncate("changed: "+strings.Join(fields, ", "), 300)
		s.events.publish(c)
	}
	var schema, rest []string
	for _, f := range changedFields {
		if f == asset.FieldSchema {
			schema = append(schema, f)
		} else {
			rest = append(rest, f)
		}
	}
	tell(EventAssetSchemaChanged, schema)
	tell(EventAssetUpdated, rest)
}

// AssetDeleted is called when an asset is deleted.
func (s *Service) AssetDeleted(_ context.Context, a *asset.Asset) {
	if a != nil && asset.MarmotAgentID(a) == "" {
		s.events.publish(assetCandidate(EventAssetDeleted, a, s.now()))
	}
}

// LineageChanged is called when a lineage edge is created or removed.
func (s *Service) LineageChanged(_ context.Context, sourceMRN, targetMRN string, created bool) {
	if asset.MarmotAgentIDOf(sourceMRN) != "" || asset.MarmotAgentIDOf(targetMRN) != "" {
		return
	}
	detail := "edge removed"
	if created {
		detail = "edge added"
	}
	s.events.publish(&incoming{kind: SourceCatalogue, event: EventLineageChanged, catalog: &CatalogEvent{
		Type: EventLineageChanged, MRN: targetMRN, SourceMRN: sourceMRN, Detail: detail, At: s.now().UTC(),
	}})
}

// IngestionFinished is called when an ingestion run ends.
func (s *Service) IngestionFinished(_ context.Context, run *plugin.Run) {
	if run == nil {
		return
	}
	if ev := pipelineEvent(run, s.now()); ev != nil {
		s.events.publish(ev)
	}
}

// pipelineEvent is a finished ingestion run as an event, and nil for one that did not finish by itself.
func pipelineEvent(run *plugin.Run, at time.Time) *incoming {
	var result string
	switch run.Status {
	case plugin.StatusCompleted:
		result = ResultSucceeded
	case plugin.StatusFailed:
		result = ResultFailed
	default:
		return nil
	}
	ev := CatalogEvent{Type: EventIngestionFinished, Pipeline: run.PipelineName, Name: run.SourceName, Result: result, At: at.UTC()}
	if run.Summary != nil {
		ev.Warnings = len(run.Summary.Warnings)
	}
	if run.Status == plugin.StatusFailed && run.ErrorMessage != "" {
		ev.Detail = truncate(llm.RedactSecrets(run.ErrorMessage), 300)
		// The run's config is gone by the time a task reads the event, so the redacted error is worked out now and chosen per principal then.
		ev.ViewerDetail = truncate(llm.RedactSecrets(viewerRunError(run)), 300)
	}
	return &incoming{kind: SourcePipelines, event: EventIngestionFinished, catalog: &ev, result: result}
}
