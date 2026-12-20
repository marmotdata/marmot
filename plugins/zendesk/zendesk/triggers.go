package zendesk

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Zendesk and report urgent tickets as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerUrgentTicket = "urgent_ticket"

	defaultPollSeconds = 60
	// maxSeen bounds the tickets remembered between polls; the oldest are forgotten first.
	maxSeen = 5000
	// maxExportPages bounds the export pages one poll reads; the rest are read at the next poll.
	maxExportPages  = 10
	incrementalPath = "/api/v2/incremental/tickets/cursor"
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerUrgentTicket,
		Version: 1,
		Title:   "Urgent ticket in a watched group",
		Description: "Fires once per ticket, the first time the watch sees it at urgent priority, unsolved and in one of the watched groups. " +
			"It reads Zendesk's incremental ticket export from the time the watch starts, so tickets the watch never sees change do not fire. The subject travels only as untrusted detail; the requester and comments are never read.",
		Targets:    []pluginsdk.TargetKind{kindTicket},
		Conditions: []string{"urgent"},
		Params: []pluginsdk.ToolParam{
			{Name: "groups", Description: "IDs of the groups to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 20, Pattern: idChars},
			{Name: "poll_seconds", Description: "How often to ask Zendesk. Defaults to 60", Type: pluginsdk.ParamInt, Min: 60, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Zendesk will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerUrgentTicket {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, acct, err := s.loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newUrgentWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	w.base = acct.base
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-zendesk/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// urgentWatch polls Zendesk's incremental ticket export for one urgent_ticket trigger.
type urgentWatch struct {
	c      *client
	base   *url.URL
	emit   func(pluginsdk.TriggerEvent) error
	now    func() time.Time
	groups []string
	poll   time.Duration
	// cursor is where the next export read starts; empty before the first poll.
	cursor string
	// fired holds the tickets already reported; order lists them oldest first, for forgetting.
	fired map[int64]bool
	order []int64
}

func newUrgentWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*urgentWatch, error) {
	groups, _ := params["groups"].([]string)
	if len(groups) == 0 {
		return nil, status.Error(codes.InvalidArgument, "groups: name at least one group to watch")
	}
	for _, g := range groups {
		if !digits.MatchString(g) {
			return nil, status.Errorf(codes.InvalidArgument, "groups: %q is not a group ID", g)
		}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &urgentWatch{
		emit: emit, now: now, groups: groups,
		poll:  time.Duration(pollSeconds) * time.Second,
		fired: map[int64]bool{},
	}, nil
}

func (w *urgentWatch) run(ctx context.Context) error {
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
			// A credential that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Zendesk poll failed; trying again at the next poll")
		}
	}
}

// exportQuery is the next export read: from a minute before the watch started on the first poll, since Zendesk refuses a start time less than a minute old, then from the cursor the last read returned.
func (w *urgentWatch) exportQuery() url.Values {
	if w.cursor != "" {
		return url.Values{"cursor": {w.cursor}}
	}
	return url.Values{"start_time": {strconv.FormatInt(w.now().Add(-time.Minute).Unix(), 10)}}
}

func (w *urgentWatch) pollOnce(ctx context.Context) error {
	now := w.now()
	for range maxExportPages {
		var out struct {
			Tickets     []ticket `json:"tickets"`
			AfterCursor string   `json:"after_cursor"`
			EndOfStream bool     `json:"end_of_stream"`
		}
		if err := w.c.get(ctx, endpoint(w.base, incrementalPath, w.exportQuery()), &out); err != nil {
			return fmt.Errorf("reading the incremental ticket export: %w", err)
		}
		for _, t := range out.Tickets {
			if !w.matches(t) || w.fired[t.ID] {
				continue
			}
			w.remember(t.ID)
			if err := w.emit(urgentEvent(t, now)); err != nil {
				return err
			}
		}
		if out.AfterCursor != "" {
			w.cursor = out.AfterCursor
		}
		if out.EndOfStream || out.AfterCursor == "" {
			return nil
		}
	}
	return nil
}

// matches reports whether a ticket is urgent, unsolved and in a watched group.
func (w *urgentWatch) matches(t ticket) bool {
	if t.ID == 0 || deref(t.Priority) != "urgent" {
		return false
	}
	switch t.Status {
	case "solved", "closed", "deleted":
		return false
	}
	return slices.Contains(w.groups, id(derefID(t.GroupID)))
}

func (w *urgentWatch) remember(tid int64) {
	w.fired[tid] = true
	w.order = append(w.order, tid)
	for len(w.order) > maxSeen {
		delete(w.fired, w.order[0])
		w.order = w.order[1:]
	}
}

func urgentEvent(t ticket, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition": "urgent",
		"ticket_id": id(t.ID),
		"priority":  deref(t.Priority),
		"status":    t.Status,
		"group_id":  id(derefID(t.GroupID)),
	}
	if t.BrandID != 0 {
		facts["brand_id"] = id(t.BrandID)
	}
	if v := deref(t.Type); v != "" {
		facts["type"] = capText(oneLine(v), pluginsdk.MaxTriggerFactLength)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerUrgentTicket,
		Target:      pluginsdk.TriggerTarget{Kind: kindTicket, Namespace: id(derefID(t.GroupID)), Name: id(t.ID)},
		Facts:       facts,
		ObservedAt:  at,
		Detail:      oneLine(t.Subject),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerUrgentTicket, "urgent", id(t.ID)),
	}
}
