package tasks

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/plugin"
)

const (
	// eventRefresh is how often the list of event tasks is reread, so a change made on another replica is picked up.
	eventRefresh = 30 * time.Second
	eventBuffer  = 1024
)

// eventRouter matches catalogue and pipeline events against event tasks in memory and hands the matches to dispatch off the caller's path. Observers run inside catalogue writes, so a match never blocks or fails one, and an event no task listens for costs nothing more.
type eventRouter struct {
	svc   *Service
	queue chan *incoming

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
	go func() {
		defer r.svc.wg.Done()
		ticker := time.NewTicker(eventRefresh)
		defer ticker.Stop()
		r.reload(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.reload(ctx)
			case c := <-r.queue:
				r.record(ctx, c)
			}
		}
	}()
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

// publish queues an event. It never blocks: when the queue is full the event is dropped with a warning.
func (r *eventRouter) publish(ev *incoming) {
	r.mu.RLock()
	none := !r.stale && !slices.ContainsFunc(r.tasks, func(t *Task) bool { return t.Trigger.On.SourceKind == ev.kind })
	r.mu.RUnlock()
	if none {
		return
	}
	select {
	case r.queue <- ev:
	default:
		log.Warn().Str("event", ev.event).Msg("Task event queue full; event dropped")
	}
}

func (r *eventRouter) record(ctx context.Context, ev *incoming) {
	err := again(ctx, func() error {
		// Without the list nobody knows that no task listens
		if err := r.refreshIfStale(ctx); err != nil {
			return err
		}
		r.mu.RLock()
		tasks := r.tasks
		r.mu.RUnlock()
		_, err := r.svc.deliverTo(ctx, tasks, ev, "")
		return err
	})
	if err != nil {
		log.Warn().Err(err).Str("event", ev.event).Msg("An event could not be recorded and is lost")
	}
}

func assetCandidate(eventType string, a *asset.Asset, at time.Time) *incoming {
	ev := CatalogEvent{Type: eventType, At: at.UTC()}
	if a.MRN != nil {
		ev.MRN = *a.MRN
	}
	if a.Name != nil {
		ev.Name = *a.Name
	}
	return &incoming{kind: SourceCatalogue, event: eventType, catalog: &ev, assetType: a.Type, providers: a.Providers}
}

// The assets that stand for tasks are left out of every event: they change because a task did, so a task woken by one would wake itself.

// AssetCreated is called when an asset is created.
func (s *Service) AssetCreated(_ context.Context, a *asset.Asset) {
	if a != nil && !a.IsStub && asset.MarmotAgentID(a) == "" {
		s.events.publish(assetCandidate(EventAssetCreated, a, s.now()))
	}
}

// AssetUpdated is called when an asset changes. changeType is the asset service's: schema_change or asset_change.
func (s *Service) AssetUpdated(_ context.Context, a *asset.Asset, changeType string, changedFields []string) {
	if a == nil || asset.MarmotAgentID(a) != "" {
		return
	}
	eventType := EventAssetUpdated
	if changeType == "schema_change" {
		eventType = EventAssetSchemaChanged
	}
	c := assetCandidate(eventType, a, s.now())
	if len(changedFields) > 0 {
		c.catalog.Detail = truncate("changed: "+joinFields(changedFields), 300)
	}
	s.events.publish(c)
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
	var result string
	switch run.Status {
	case plugin.StatusCompleted:
		result = ResultSucceeded
	case plugin.StatusFailed:
		result = ResultFailed
	default:
		return
	}
	ev := CatalogEvent{Type: EventIngestionFinished, Pipeline: run.PipelineName, Name: run.SourceName, Result: result, At: s.now().UTC()}
	if run.Status == plugin.StatusFailed && run.ErrorMessage != "" {
		ev.Detail = truncate(llm.RedactSecrets(run.ErrorMessage), 300)
		// The run's config is gone by the time a task reads the event, so the redacted error is worked out now and chosen per principal then.
		ev.ViewerDetail = truncate(llm.RedactSecrets(viewerRunError(run)), 300)
	}
	s.events.publish(&incoming{kind: SourcePipelines, event: EventIngestionFinished, catalog: &ev, result: result})
}

func joinFields(fields []string) string {
	out := ""
	for i, f := range fields {
		if i > 0 {
			out += ", "
		}
		out += f
	}
	return out
}
