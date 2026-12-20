package intercom

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Intercom and report conversations that need someone as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerConversation = "conversation_flagged"

	conditionPriority = "priority"
	conditionTagged   = "tagged"

	defaultPollSeconds = 60
	// lookBack bounds how old a conversation the watch still reports, and how long it remembers what it fired.
	lookBack = 7 * 24 * time.Hour
	// overlap is how far each search reaches back past the previous poll, so a conversation updated while a poll ran is not missed.
	overlap = time.Minute
	// maxSearchPages bounds one poll's search.
	maxSearchPages = 20
	searchPageSize = 50
)

var conversationConditions = []string{conditionPriority, conditionTagged}

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerConversation,
		Version: 1,
		Title:   "Priority or tagged conversation",
		Description: "Fires once per conversation and condition when a conversation created after the watch starts, and assigned to a watched team, is marked priority or carries one of the watched tags. " +
			"Conversations are read with Intercom's search every poll_seconds. The conversation title travels only as untrusted detail; the customer is never named.",
		Targets:    []pluginsdk.TargetKind{kindConversation},
		Conditions: conversationConditions,
		Params: []pluginsdk.ToolParam{
			{Name: "teams", Description: "IDs of the teams whose conversations to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 20, Pattern: idChars},
			{Name: "tags", Description: "Names or IDs of the tags that make a conversation fire the tagged condition", Type: pluginsdk.ParamStringList, MaxItems: 32, MaxLength: 255},
			{Name: "conditions", Description: "Conditions to report. Defaults to both; tagged needs tags", Type: pluginsdk.ParamEnumList, MaxItems: len(conversationConditions), Enum: conversationConditions},
			{Name: "poll_seconds", Description: "How often to ask Intercom. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Intercom will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerConversation {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newConversationWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-intercom/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// conversationWatch polls Intercom for one conversation_flagged trigger.
type conversationWatch struct {
	c          *client
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	teams      []string
	tags       []string
	conditions []string
	poll       time.Duration
	// started is when the watch began; only conversations created after it are reported.
	started time.Time
	// since is where the next search's updated_at window starts.
	since time.Time
	// fired holds each conversation and condition already reported, with when the conversation was created, until it falls out of lookBack.
	fired map[string]time.Time
}

func newConversationWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*conversationWatch, error) {
	teams, _ := params["teams"].([]string)
	if len(teams) == 0 {
		return nil, status.Error(codes.InvalidArgument, "teams: name at least one team to watch")
	}
	tags, _ := params["tags"].([]string)
	conditions := conversationConditions
	if l, ok := params["conditions"].([]string); ok && len(l) > 0 {
		conditions = l
	}
	if slices.Contains(conditions, conditionTagged) && len(tags) == 0 {
		if len(conditions) == 1 {
			return nil, status.Error(codes.InvalidArgument, "tags: the tagged condition needs at least one tag")
		}
		conditions = []string{conditionPriority}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now().UTC().Truncate(time.Second)
	return &conversationWatch{
		emit:       emit,
		now:        now,
		teams:      teams,
		tags:       tags,
		conditions: conditions,
		poll:       time.Duration(pollSeconds) * time.Second,
		started:    start,
		since:      start,
		fired:      map[string]time.Time{},
	}, nil
}

func (w *conversationWatch) run(ctx context.Context) error {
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
			// A token that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Intercom poll failed; trying again at the next poll")
		}
	}
}

// searchQuery is the conversation search for one poll: conversations of the watched teams, created after the watch started and within lookBack, updated since the last poll.
func (w *conversationWatch) searchQuery(now time.Time) map[string]any {
	created := w.started
	if floor := now.Add(-lookBack); created.Before(floor) {
		created = floor
	}
	return map[string]any{
		"operator": "AND",
		"value": []map[string]any{
			{"field": "created_at", "operator": ">", "value": created.Unix() - 1},
			{"field": "updated_at", "operator": ">", "value": w.since.Add(-overlap).Unix()},
			{"field": "team_assignee_id", "operator": "IN", "value": w.teams},
		},
	}
}

func (w *conversationWatch) pollOnce(ctx context.Context) error {
	now := w.now().UTC().Truncate(time.Second)
	query := w.searchQuery(now)
	var starting string
	for page := 0; ; page++ {
		if page == maxSearchPages {
			log.Warn().Int("pages", maxSearchPages).Msg("Intercom conversation search has more pages than one poll reads; the rest is read at the next poll")
			return nil
		}
		pagination := map[string]any{"per_page": searchPageSize}
		if starting != "" {
			pagination["starting_after"] = starting
		}
		var out struct {
			Conversations []conversation `json:"conversations"`
			Pages         *struct {
				Next *struct {
					StartingAfter *string `json:"starting_after"`
				} `json:"next"`
			} `json:"pages"`
		}
		if err := w.c.search(ctx, "/conversations/search", map[string]any{"query": query, "pagination": pagination}, &out); err != nil {
			return fmt.Errorf("searching conversations: %w", err)
		}
		for i := range out.Conversations {
			if err := w.consider(&out.Conversations[i], now); err != nil {
				return err
			}
		}
		if out.Pages == nil || out.Pages.Next == nil || out.Pages.Next.StartingAfter == nil || *out.Pages.Next.StartingAfter == "" || len(out.Conversations) == 0 {
			break
		}
		starting = *out.Pages.Next.StartingAfter
	}
	w.since = now
	for key, created := range w.fired {
		if now.Sub(created) > lookBack {
			delete(w.fired, key)
		}
	}
	return nil
}

// consider fires each watched condition a conversation meets that has not fired for it before. The search already narrows by team and time; both are checked again here, so a looser search cannot widen what fires.
func (w *conversationWatch) consider(conv *conversation, now time.Time) error {
	created := time.Unix(conv.CreatedAt, 0).UTC()
	if conv.ID == "" || !slices.Contains(w.teams, string(conv.TeamAssigneeID)) || !created.After(w.started.Add(-time.Second)) || now.Sub(created) > lookBack {
		return nil
	}
	for _, condition := range w.conditions {
		matched := ""
		switch condition {
		case conditionPriority:
			if conv.Priority != "priority" {
				continue
			}
		case conditionTagged:
			if matched = w.matchedTag(conv); matched == "" {
				continue
			}
		}
		key := string(conv.ID) + " " + condition
		if _, ok := w.fired[key]; ok {
			continue
		}
		ev := conversationEvent(conv, condition, matched, now)
		if err := w.emit(ev); err != nil {
			return err
		}
		w.fired[key] = created
	}
	return nil
}

// matchedTag returns the first watched tag on a conversation, matched by ID or by name ignoring case.
func (w *conversationWatch) matchedTag(conv *conversation) string {
	for _, t := range conv.Tags.Tags {
		name := oneLine(t.Name)
		for _, want := range w.tags {
			if want == string(t.ID) || strings.EqualFold(want, name) {
				return firstNonEmpty(name, string(t.ID))
			}
		}
	}
	return ""
}

func conversationEvent(conv *conversation, condition, tag string, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":       condition,
		"conversation_id": string(conv.ID),
		"team_id":         string(conv.TeamAssigneeID),
		"priority":        conv.Priority == "priority",
	}
	if conv.State != "" {
		facts["state"] = conv.State
	}
	if tag != "" {
		facts["tag"] = capText(tag, pluginsdk.MaxTriggerFactLength)
	}
	if conv.CreatedAt > 0 {
		facts["created_at"] = unixTime(conv.CreatedAt)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerConversation,
		Target:      pluginsdk.TriggerTarget{Kind: kindConversation, Namespace: string(conv.TeamAssigneeID), Name: string(conv.ID)},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerConversation, condition, string(conv.ID)),
		Detail:      oneLine(str(conv.Title)),
	}
}
