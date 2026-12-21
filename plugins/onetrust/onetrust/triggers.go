package onetrust

import (
	"context"
	"net/http"
	"sort"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches the record of processing and reports changes to processing activities as typed events. It only reads. Which triggers run, and every parameter they take, comes from the runner's own local policy: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerActivityChanged = "processing_activity_changed"
	kindActivity           = pluginsdk.TargetKind("onetrust/processingactivity")
	defaultPollSeconds     = 900

	conditionAdded   = "added"
	conditionUpdated = "updated"
	conditionRemoved = "removed"
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerActivityChanged,
		Version: 1,
		Title:   "Processing activity changed",
		Description: "Fires when a processing activity is added to OneTrust's record of processing, removed from it, or changed, as its last-updated time shows, compared with the record when the watch starts. " +
			"Each change fires once, however many polls see it, with the activity's ID, status and sequence number. The activity's name travels only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{kindActivity},
		Conditions: []string{conditionAdded, conditionUpdated, conditionRemoved},
		Params: []pluginsdk.ToolParam{
			{Name: "poll_seconds", Description: "How often to read the record of processing. Defaults to 900", Type: pluginsdk.ParamInt, Min: 300, Max: 86400},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with the config or access fails on the first poll, before any event, so a runner whose policy asks for something OneTrust will not allow learns so when it starts.
func (s *Source) Watch(ctx context.Context, raw pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerActivityChanged {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	cfg, err := loadConfig(raw)
	if err != nil {
		return err
	}
	c, err := s.client(ctx, cfg)
	if err != nil {
		return err
	}
	w := newActivityWatch(c, params, emit, s.clock())
	return w.run(ctx)
}

func (s *Source) clock() func() time.Time {
	if s.now != nil {
		return s.now
	}
	return time.Now
}

// activity is what a watch remembers about one processing activity between polls.
type activity struct {
	name, status, number, updated string
}

type activityWatch struct {
	c     *client
	emit  func(pluginsdk.TriggerEvent) error
	now   func() time.Time
	poll  time.Duration
	known bool
	state map[string]activity
}

func newActivityWatch(c *client, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) *activityWatch {
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &activityWatch{c: c, emit: emit, now: now, poll: time.Duration(pollSeconds) * time.Second, state: map[string]activity{}}
}

func (w *activityWatch) run(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// Credentials that stop working end the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("OneTrust poll failed; trying again at the next poll")
		}
	}
}

// pollOnce reads every processing activity and fires for each one added, removed or updated since the last poll. The first poll only sets the baseline.
func (w *activityWatch) pollOnce(ctx context.Context) error {
	list, err := w.c.listInventories(ctx, schemaProcessingActivities)
	if err != nil {
		return err
	}
	now := map[string]activity{}
	for _, s := range list {
		if s.ID == "" {
			continue
		}
		rec, err := w.c.getInventory(ctx, schemaProcessingActivities, s.ID)
		if err != nil {
			return err
		}
		now[s.ID] = activity{name: rec.str("name"), status: rec.key("status"), number: rec.str("number"), updated: rec.str("updatedDate")}
	}
	prev, wasKnown := w.state, w.known
	w.state, w.known = now, true
	if !wasKnown {
		return nil
	}
	ids := make([]string, 0, len(now)+len(prev))
	for id := range now {
		ids = append(ids, id)
	}
	for id := range prev {
		if _, ok := now[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		cur, inNow := now[id]
		old, inPrev := prev[id]
		var cond string
		a := cur
		switch {
		case inNow && !inPrev:
			cond = conditionAdded
		case !inNow && inPrev:
			cond, a = conditionRemoved, old
		case cur.updated != old.updated || cur.status != old.status || cur.name != old.name:
			cond = conditionUpdated
		default:
			continue
		}
		facts := map[string]any{"processing_activity_id": id, "condition": cond}
		if a.status != "" {
			facts["status"] = a.status
		}
		if a.number != "" {
			facts["number"] = a.number
		}
		if err := w.emit(pluginsdk.TriggerEvent{
			Trigger:     triggerActivityChanged,
			Target:      pluginsdk.TriggerTarget{Kind: kindActivity, Name: id},
			Facts:       facts,
			ObservedAt:  w.now(),
			Fingerprint: pluginsdk.TriggerFingerprint(triggerActivityChanged, id, cond, a.updated, a.status, a.name),
			Detail:      a.name,
		}); err != nil {
			return err
		}
	}
	return nil
}
