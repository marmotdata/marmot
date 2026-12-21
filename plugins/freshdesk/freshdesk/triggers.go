package freshdesk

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

// Triggers watch Freshdesk and report new tickets as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerTicketCreated = "ticket_created"

	defaultPollSeconds = 60
	// maxSeen bounds the tickets remembered between polls; the oldest are forgotten first.
	maxSeen = 5000
	// maxPollPages bounds the pages one poll reads; the rest are read at the next poll.
	maxPollPages = 10
	// overlap is how far each poll reaches back before the last one started, so a ticket updated while a poll ran is not missed. Tickets already reported are remembered, so the overlap never reports one twice.
	overlap = time.Minute
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerTicketCreated,
		Version: 1,
		Title:   "New ticket in a watched group",
		Description: "Fires once per ticket created after the watch starts, the first time the watch sees it in one of the watched groups. " +
			"It polls Freshdesk's ticket list for tickets updated since the last poll. The subject travels only as untrusted detail; the requester, description and conversations are never read.",
		Targets:    []pluginsdk.TargetKind{kindTicket},
		Conditions: []string{"created"},
		Params: []pluginsdk.ToolParam{
			{Name: "groups", Description: "IDs of the groups to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 20, Pattern: idChars},
			{Name: "poll_seconds", Description: "How often to ask Freshdesk. Defaults to 60", Type: pluginsdk.ParamInt, Min: 60, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Freshdesk will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerTicketCreated {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, acct, err := s.loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newCreatedWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	w.base = acct.base
	w.c = s.newAPIClient(ctx, config, "marmot-plugin-freshdesk/triggers")
	return w.run(ctx)
}

// createdWatch polls Freshdesk's ticket list for one ticket_created trigger.
type createdWatch struct {
	c      *client
	base   *url.URL
	emit   func(pluginsdk.TriggerEvent) error
	now    func() time.Time
	groups []string
	poll   time.Duration
	// started is when the watch began; only tickets created from then on fire.
	started time.Time
	// since is where the next poll's updated_since starts.
	since time.Time
	// fired holds the tickets already reported; order lists them oldest first, for forgetting.
	fired map[int64]bool
	order []int64
}

func newCreatedWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*createdWatch, error) {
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
	start := now().UTC().Truncate(time.Second)
	return &createdWatch{
		emit: emit, now: now, groups: groups,
		poll:    time.Duration(pollSeconds) * time.Second,
		started: start,
		since:   start.Add(-overlap),
		fired:   map[int64]bool{},
	}, nil
}

func (w *createdWatch) run(ctx context.Context) error {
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
			// A key that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Freshdesk poll failed; trying again at the next poll")
		}
	}
}

func (w *createdWatch) pollOnce(ctx context.Context) error {
	started := w.now().UTC().Truncate(time.Second)
	q := url.Values{
		"updated_since": {w.since.Format(time.RFC3339)},
		"order_by":      {"updated_at"},
		"order_type":    {"asc"},
		"per_page":      {strconv.Itoa(pageSize)},
	}
	complete := false
	for page := 1; page <= maxPollPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var tickets []ticket
		if err := w.c.get(ctx, endpoint(w.base, "/api/v2/tickets", q), &tickets); err != nil {
			return fmt.Errorf("listing tickets updated since %s: %w", w.since.Format(time.RFC3339), err)
		}
		for _, t := range tickets {
			if !w.matches(t) || w.fired[t.ID] {
				continue
			}
			w.remember(t.ID)
			if err := w.emit(createdEvent(t, started)); err != nil {
				return err
			}
		}
		if len(tickets) < pageSize {
			complete = true
			break
		}
	}
	// A poll that read every page moves on; one cut short starts from the same place next time, and the tickets already reported are skipped.
	if complete {
		w.since = started.Add(-overlap)
	}
	return nil
}

// matches reports whether a ticket was created since the watch started and is in a watched group.
func (w *createdWatch) matches(t ticket) bool {
	if t.ID == 0 {
		return false
	}
	created, err := time.Parse(time.RFC3339, t.CreatedAt)
	if err != nil || created.Before(w.started) {
		return false
	}
	return slices.Contains(w.groups, id(derefID(t.GroupID)))
}

func (w *createdWatch) remember(tid int64) {
	w.fired[tid] = true
	w.order = append(w.order, tid)
	for len(w.order) > maxSeen {
		delete(w.fired, w.order[0])
		w.order = w.order[1:]
	}
}

var priorityNames = map[int]string{1: "low", 2: "medium", 3: "high", 4: "urgent"}
var statusNames = map[int]string{2: "open", 3: "pending", 4: "resolved", 5: "closed"}

func createdEvent(t ticket, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":  "created",
		"ticket_id":  id(t.ID),
		"group_id":   id(derefID(t.GroupID)),
		"created_at": t.CreatedAt,
	}
	if p := priorityNames[t.Priority]; p != "" {
		facts["priority"] = p
	}
	if s := statusNames[t.Status]; s != "" {
		facts["status"] = s
	}
	if v := oneLine(t.Type); v != "" {
		facts["type"] = capText(v, pluginsdk.MaxTriggerFactLength)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerTicketCreated,
		Target:      pluginsdk.TriggerTarget{Kind: kindTicket, Namespace: id(derefID(t.GroupID)), Name: id(t.ID)},
		Facts:       facts,
		ObservedAt:  at,
		Detail:      oneLine(t.Subject),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerTicketCreated, "created", id(t.ID)),
	}
}
