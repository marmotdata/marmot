package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A task that events start has nothing to work from when a person runs it, so such a run is given the newest event that would have started it. Nothing is stored for it that was not stored already: the events the task was sent are kept for eventRetention, redacted and cut as they came in, and pipeline runs are kept by the pipelines. What a run is told of an event, and what its readers see of it, is decided when it starts, as for a run the event started itself.

// ErrNoEventYet is returned for running a task that events start while there has been none. The error that wraps it says what it waits for and what to do.
var ErrNoEventYet = errors.New("this agent has nothing to run on yet")

// maxEventsLooked bounds how many of a task's newest events are read to find one its trigger still matches.
const maxEventsLooked = 50

// noEventYet says what a trigger waits for, in terms of what the person can do about it.
func noEventYet(on *EventTrigger) error {
	why := "nothing it waits for has happened since it was saved. Its first run starts when something does"
	from := strings.Join(on.Sources, " or ")
	switch on.SourceKind {
	case SourcePipelines:
		run := "no pipeline"
		if len(on.Filter.Pipelines) > 0 {
			run = "no run of " + strings.Join(on.Filter.Pipelines, " or ")
		}
		how := "finished"
		switch on.Filter.Result {
		case ResultFailed:
			how = "failed"
		case ResultSucceeded:
			how = "succeeded"
		}
		why = fmt.Sprintf("%s has %s. Its first run starts when one does", run, how)
	case SourceCatalogue:
		why = "nothing it waits for has changed in the catalog since it was saved. Make such a change to try it"
	case SourceAlert:
		if slices.Contains(on.Events, EventWebhookReceived) {
			if from == "" {
				from = "its webhook"
			}
			why = fmt.Sprintf("no request has reached %s since it was saved. Send a signed test request to the webhook's URL, and the agent runs on it", from)
			break
		}
		if from == "" {
			from = "the alerting system"
		}
		why = fmt.Sprintf("no alert it waits for has come from %s since it was saved. Send a test alert to try it", from)
	}
	return fmt.Errorf("%w: %s", ErrNoEventYet, why)
}

// lastEvent is the newest event that would start t now, as the detail of a run on it, or an error that wraps ErrNoEventYet. It is nil for a task nothing starts but time or a person, and for one a plugin's events start that has had none, which can look at the system itself. Only what t itself was sent counts, while it ran as it does now, and an event nobody it runs as may see is none, so running it shows nobody an event that was not already theirs to see.
func (s *Service) lastEvent(ctx context.Context, t *Task) (*triggerDetail, error) {
	on := t.Trigger.On
	if t.Trigger.Type != TriggerEvent || on == nil {
		return nil, nil
	}
	id, err := s.access.Resolve(ctx, t.RunAs)
	if errors.Is(err, ErrRunAsUnavailable) {
		// The run says so and pauses the task
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolving who the agent runs as: %w", err)
	}
	ctx = id.Context(ctx)
	see := func(ev *incoming) *triggerDetail {
		if !on.matches(ev) {
			return nil
		}
		d := &triggerDetail{Events: []CatalogEvent{}}
		addEvent(d, ev)
		raw, err := json.Marshal(d)
		if err != nil {
			return nil
		}
		if seen := s.visibleEvents(ctx, id, raw); seen == nil || len(seen.Events)+len(seen.Alerts) == 0 {
			return nil
		}
		return d
	}
	if on.SourceKind == SourcePipelines && !id.Can("ingestion", "view") {
		return nil, fmt.Errorf("%w: it runs as %s, who may not see pipeline runs", ErrNoEventYet, t.RunAs.Name)
	}
	if on.SourceKind == SourcePipelines && s.runs != nil {
		ev, err := s.lastPipelineRun(ctx, on)
		if err != nil {
			return nil, err
		}
		if ev != nil {
			if d := see(ev); d != nil {
				return d, nil
			}
		}
	}
	events, err := s.store.eventsSent(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		if d := see(ev); d != nil {
			return d, nil
		}
	}
	if on.SourceKind == SourcePlugin {
		// A workload that failed before the agent was made is never reported to it, so a person runs it to look for themselves
		return nil, nil
	}
	return nil, noEventYet(on)
}

// lastPipelineRun is the newest finished run of a trigger's pipelines, as the event it was.
func (s *Service) lastPipelineRun(ctx context.Context, on *EventTrigger) (*incoming, error) {
	statuses := []string{string(plugin.StatusCompleted), string(plugin.StatusFailed)}
	switch on.Filter.Result {
	case ResultSucceeded:
		statuses = statuses[:1]
	case ResultFailed:
		statuses = statuses[1:]
	}
	runs, _, _, err := s.runs.ListRunsWithFilters(ctx, on.Filter.Pipelines, statuses, 1, 0)
	if err != nil {
		return nil, fmt.Errorf("reading the last pipeline run: %w", err)
	}
	if len(runs) == 0 {
		return nil, nil
	}
	at := runs[0].StartedAt
	if runs[0].CompletedAt != nil {
		at = *runs[0].CompletedAt
	}
	return pipelineEvent(runs[0], at), nil
}

// eventsSent are the newest events a task was sent, latest first: those a run of it had while it ran as it does now, those held for it, and those that came after it was last saved.
func (s *store) eventsSent(ctx context.Context, taskID string) ([]*incoming, error) {
	rows, err := s.db.Query(ctx, `
		SELECT e.id::text, e.kind, e.payload, e.asset_type, e.providers
		FROM task_trigger_matches m
		JOIN task_trigger_events e ON e.id = m.event_id
		JOIN tasks t ON t.id = m.task_id
		LEFT JOIN task_runs r ON r.id = m.run_id
		WHERE m.task_id = $1 AND (m.outcome = 'held' OR e.received_at >= t.updated_at OR (r.run_as_type = t.run_as_type AND r.run_as_id = t.run_as_id))
		ORDER BY e.received_at DESC, e.id LIMIT $2`, taskID, maxEventsLooked)
	if err != nil {
		return nil, fmt.Errorf("listing the events a task was sent: %w", err)
	}
	defer rows.Close()
	var out []*incoming
	for rows.Next() {
		var (
			id, kind, assetType string
			payload             []byte
			providers           []string
		)
		if err := rows.Scan(&id, &kind, &payload, &assetType, &providers); err != nil {
			return nil, fmt.Errorf("reading an event a task was sent: %w", err)
		}
		ev, err := storedEvent(kind, payload)
		if err != nil {
			log.Warn().Str("event_id", id).Msg("A stored event could not be read; an earlier one is looked for")
			continue
		}
		if ev.alert != nil {
			ev.alert.EventID = id
		}
		ev.assets = []assetKind{{typ: assetType, providers: providers}}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the events a task was sent: %w", err)
	}
	return out, s.resolveEnds(ctx, nil, out)
}

// queueManualRun queues a run a person asked for, on what is given of an event, or returns the one already waiting.
func queueManualRun(ctx context.Context, tx pgx.Tx, taskID, requestedBy string, on *triggerDetail) (string, error) {
	var detail []byte
	if on != nil {
		var err error
		if detail, err = json.Marshal(on); err != nil {
			return "", err
		}
	}
	return insertManualRun(ctx, tx, taskID, requestedBy, detail)
}
