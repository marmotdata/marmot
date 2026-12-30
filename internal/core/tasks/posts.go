package tasks

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What an agent's channel may be shown. Data marked sensitive never goes there. Text written outside Marmot that started a run, or that says why a pipeline failed in a run an event started, goes there only when whoever saved the agent was told that it would: "Posts what it receives to #ops". That choice holds for the agent, its owner, what starts it and the channel, all as they were saved.

// receives reports whether what starts t can carry text written outside Marmot: a request, an alert, a plugin's event or why a pipeline failed.
func (t Trigger) receives() bool {
	if t.Type != TriggerEvent || t.On == nil {
		return false
	}
	switch t.On.SourceKind {
	case SourceCatalogue:
		return false
	case SourcePipelines:
		return t.On.Filter.Result != ResultSucceeded
	}
	return true
}

// PostsWhatItReceives reports whether an agent started by t that reports to to would post text from outside Marmot to a chat channel, which the person saving it is told first.
func PostsWhatItReceives(t Trigger, to *ReportsTo) bool {
	return to != nil && to.Type == ReportsToChannel && t.receives()
}

// choosePosts sets whether t may post what it receives once it is saved, from what the person said and, when they said nothing, what it was before. Nil said keeps the choice only while the owner, the channel and what starts it are the same.
func (t *Task) choosePosts(said *bool, was *Task) {
	t.PostsReceived, t.postsTo = false, ""
	if !PostsWhatItReceives(t.Trigger, t.ReportsTo) || t.ReportsTo.place == "" {
		return
	}
	if said != nil {
		t.PostsReceived = *said
	} else {
		t.PostsReceived = was != nil && was.PostsReceived && was.postsTo == t.ReportsTo.place && was.ReportsTo.ID == t.ReportsTo.ID &&
			was.Owner != nil && t.Owner != nil && was.Owner.Type == t.Owner.Type && was.Owner.ID == t.Owner.ID && sameStart(was.Trigger.On, t.Trigger.On)
	}
	if t.PostsReceived {
		t.postsTo = t.ReportsTo.place
	}
}

func sameStart(a, b *EventTrigger) bool {
	x, err := json.Marshal(a)
	if err != nil {
		return false
	}
	y, err := json.Marshal(b)
	return err == nil && string(x) == string(y)
}

// covers reports whether everything in d is what starts t as it is saved now. An event that waited while the agent was changed may not be.
func (t Trigger) covers(d *triggerDetail) bool {
	if d == nil || t.On == nil {
		return d == nil
	}
	for _, e := range d.Events {
		if isPipelineEvent(e.Type) && !t.On.matches(&incoming{kind: SourcePipelines, event: e.Type, catalog: &e, result: e.Result}) {
			return false
		}
	}
	return !slices.ContainsFunc(d.Alerts, func(a *AlertEvent) bool {
		if a == nil {
			return false
		}
		kind := SourceAlert
		if a.Origin == AlertOriginRunner {
			kind = SourcePlugin
		}
		return !t.On.matches(a.incoming(kind))
	})
}

func (t Trigger) coversPipeline(name string) bool {
	return t.On != nil && t.On.SourceKind == SourcePipelines && (len(t.On.Filter.Pipelines) == 0 || slices.Contains(t.On.Filter.Pipelines, name))
}

// Kept says what keeps a run's result out of the channel its agent reports to. The zero value is nothing.
type Kept string

const (
	// KeptSensitive is a run that read data marked sensitive, or one of which that cannot be told.
	KeptSensitive Kept = "sensitive"
	// KeptReceived is a run that was told text written outside Marmot, by an agent nobody saved to post that there.
	KeptReceived Kept = "received"
)

// KeptBack is what keeps a run's result out of the channel its agent reports to now. A run that did not record what it read counts as one that read sensitive data.
func (s *Service) KeptBack(ctx context.Context, runID string) (Kept, error) {
	m, err := s.store.readMark(ctx, runID)
	if err != nil || m == nil || m.Sensitive {
		return KeptSensitive, err
	}
	if !m.Received {
		return "", nil
	}
	r, err := s.store.getRun(ctx, runID, false)
	if err != nil {
		return KeptReceived, err
	}
	t, err := s.store.getTask(ctx, r.TaskID)
	if err != nil {
		return KeptReceived, err
	}
	if m.mayPost(t) {
		return "", nil
	}
	return KeptReceived, nil
}

// mayPost reports whether text from outside in the run m is of may go to the channel t reports to now: the choice held when it ran, for that channel, and holds still.
func (m *readMark) mayPost(t *Task) bool {
	return m.PostsTo != "" && t.PostsReceived && t.postsTo == m.PostsTo
}

// received is what a run was told that was written outside Marmot, for the channel its agent reports to. What the agent looked up itself is not part of it, such as logs, or why pipelines failed for one on a schedule. In a run an event started that last one is, since whoever caused the event can have written it.
type received struct {
	any bool
	// chosen is set when all of it is what the person who saved the agent said may be posted.
	chosen bool
}

func (g *governed) received(t *Task, told *triggerDetail, last *readMark) received {
	out := received{chosen: t.PostsReceived}
	if told.outside() {
		out.any, out.chosen = true, out.chosen && t.Trigger.covers(told)
	}
	if g.byEvent {
		for _, r := range g.readSoFar() {
			for _, p := range r.Failures {
				out.any, out.chosen = true, out.chosen && t.Trigger.coversPipeline(p)
			}
		}
	}
	// lastTold leaves out one that may not go to this channel
	out.any = out.any || (last != nil && last.Received)
	return out
}

// outside reports whether d holds text others wrote.
func (d *triggerDetail) outside() bool {
	if d == nil {
		return false
	}
	return slices.ContainsFunc(d.Events, func(e CatalogEvent) bool { return isPipelineEvent(e.Type) && e.Detail != "" }) ||
		slices.ContainsFunc(d.Alerts, func(a *AlertEvent) bool {
			if a == nil {
				return false
			}
			facts, target := a.doubtful()
			return a.Detail != "" || len(a.Labels) > 0 || a.Payload != "" || len(facts)+len(target) > 0
		})
}

// tellOwnerKept tells t's owner that a result was not posted because nobody chose that it may be, and where to read it. They are told once for as long as the agent stays as it was saved: every later one has the same cause, and its run says so.
func (s *Service) tellOwnerKept(ctx context.Context, t *Task, r *Run) {
	if t.ReportsTo == nil || t.ReportsTo.Type != ReportsToChannel || r.Result == nil || r.Outcome == agent.OutcomeNothingFound || r.Status != StatusSucceeded {
		return
	}
	kept, err := s.KeptBack(ctx, r.ID)
	if err != nil {
		log.Warn().Err(err).Str("run_id", r.ID).Msg("Reading whether a run's result may be posted failed")
		return
	}
	if kept != KeptReceived {
		return
	}
	if told, err := s.store.keptBefore(ctx, t, r); err != nil {
		log.Warn().Err(err).Str("run_id", r.ID).Msg("Reading whether an earlier result was not posted either failed; its owner is told")
	} else if told {
		return
	}
	body := "It holds text that came from outside Marmot, so " + t.ReportsTo.Name + " got a link and not the result. Open the run to read it."
	if !t.PostsReceived && PostsWhatItReceives(t.Trigger, t.ReportsTo) {
		body += " To have results posted, open the agent and save it again: the form says what will be posted."
	}
	s.reporter.NeedsYou(ctx, t, truncate(t.Name, maxTitleName)+" has a result that was not posted", body,
		map[string]any{"task_id": t.ID, "task_name": t.Name, "run_id": r.ID, "link": RunPath(t.ID, r.ID)})
}
