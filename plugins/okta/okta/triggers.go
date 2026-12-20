package okta

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	oktasdk "github.com/okta/okta-sdk-golang/v6/okta"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Okta and report changes as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMemberAdded = "group_member_added"

	// membershipAddEvent is the System Log event type Okta records when a user is added to a group, by an admin, a rule, an import or the API.
	membershipAddEvent = "group.user_membership.add"

	defaultPollSeconds = 60
	// logOverlap is how far back each read of the System Log reaches before the newest event already seen, since Okta can index an event a little after the time it records.
	logOverlap = 2 * time.Minute
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMemberAdded,
		Version: 1,
		Title:   "Person added to a watched group",
		Description: "Fires once for each person added to a watched Okta group, such as an admin or production-access group, read from the org's System Log from when the watch starts. " +
			"Each event names the group, the user and who added them; the display names travel only as untrusted detail.",
		Targets: []pluginsdk.TargetKind{kindGroup},
		Params: []pluginsdk.ToolParam{
			{Name: "groups", Description: "IDs of the groups to watch, such as 00g1emaKYZTWRYYRRTSK", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 33, Pattern: groupIDChars},
			{Name: "poll_seconds", Description: "How often to read the System Log. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Okta will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerMemberAdded {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newMemberWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.a, err = newAPI(config, s.transport, "marmot-plugin-okta/triggers", []string{scopeLogsRead}); err != nil {
		return err
	}
	return w.run(ctx)
}

// memberWatch polls the System Log for one group_member_added trigger.
type memberWatch struct {
	a      *api
	emit   func(pluginsdk.TriggerEvent) error
	now    func() time.Time
	groups []string
	poll   time.Duration
	// start is when the watch began; earlier events are never reported.
	start time.Time
	// newest is the publish time of the newest event read; the next read starts logOverlap before it.
	newest time.Time
	// seen holds the events already handled within the overlap, by UUID, with their publish times.
	seen map[string]time.Time
}

func newMemberWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*memberWatch, error) {
	groups, _ := params["groups"].([]string)
	if len(groups) == 0 {
		return nil, status.Error(codes.InvalidArgument, "groups: name at least one group to watch")
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &memberWatch{
		emit:   emit,
		now:    now,
		groups: groups,
		poll:   time.Duration(pollSeconds) * time.Second,
		start:  now().UTC().Truncate(time.Second),
		newest: now().UTC().Truncate(time.Second),
		seen:   map[string]time.Time{},
	}, nil
}

func (w *memberWatch) run(ctx context.Context) error {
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
			log.Warn().Err(err).Msg("Okta System Log poll failed; trying again at the next poll")
		}
	}
}

// logActor and logTarget hold what an event says about who did what to whom: an ID, a type, the sign-in name and a display name.
type logActor struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	AlternateID string `json:"alternateId"`
	DisplayName string `json:"displayName"`
}

type logEvent struct {
	UUID      string     `json:"uuid"`
	Published string     `json:"published"`
	EventType string     `json:"eventType"`
	Actor     logActor   `json:"actor"`
	Target    []logActor `json:"target"`
	Outcome   struct {
		Result string `json:"result"`
	} `json:"outcome"`
}

func (w *memberWatch) pollOnce(ctx context.Context) error {
	since := w.newest.Add(-logOverlap).UTC().Format(time.RFC3339)
	// An until makes the read bounded: without one Okta answers as a poll and always sends a next link.
	until := w.now().UTC().Truncate(time.Second).Format(time.RFC3339)
	events, err := listAll[logEvent]("reading the Okta System Log", func(after string) (*oktasdk.APIResponse, error) {
		req := w.a.sdk.SystemLogAPI.ListLogEvents(ctx).
			Since(since).
			Until(until).
			Filter(`eventType eq "` + membershipAddEvent + `"`).
			SortOrder("ASCENDING").
			Limit(1000)
		if after != "" {
			req = req.After(after)
		}
		_, resp, err := req.Execute()
		return resp, err
	})
	if err != nil {
		return err
	}
	for i := range events {
		ev := &events[i]
		at, err := time.Parse(time.RFC3339, ev.Published)
		if err != nil || ev.UUID == "" {
			continue
		}
		if _, done := w.seen[ev.UUID]; done {
			continue
		}
		w.seen[ev.UUID] = at
		if at.After(w.newest) {
			w.newest = at
		}
		if at.Before(w.start) || ev.EventType != membershipAddEvent || ev.Outcome.Result != "SUCCESS" {
			continue
		}
		var user, grp *logActor
		for j := range ev.Target {
			switch ev.Target[j].Type {
			case "User":
				user = &ev.Target[j]
			case "UserGroup":
				grp = &ev.Target[j]
			}
		}
		if user == nil || grp == nil || !slices.Contains(w.groups, grp.ID) {
			continue
		}
		if err := w.emit(memberEvent(ev, user, grp, at)); err != nil {
			return err
		}
	}
	// Events older than the overlap cannot be read again, so they need not be remembered.
	cutoff := w.newest.Add(-logOverlap - time.Minute)
	for id, at := range w.seen {
		if at.Before(cutoff) {
			delete(w.seen, id)
		}
	}
	return nil
}

func memberEvent(ev *logEvent, user, grp *logActor, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"group_id":   grp.ID,
		"user_id":    user.ID,
		"actor_type": capText(oneLine(ev.Actor.Type), pluginsdk.MaxTriggerFactLength),
	}
	if l := oneLine(user.AlternateID); l != "" {
		facts["user_login"] = capText(l, pluginsdk.MaxTriggerFactLength)
	}
	if ev.Actor.ID != "" {
		facts["actor_id"] = capText(oneLine(ev.Actor.ID), pluginsdk.MaxTriggerFactLength)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerMemberAdded,
		Target:      pluginsdk.TriggerTarget{Kind: kindGroup, Name: grp.ID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMemberAdded, ev.UUID),
		Detail:      fmt.Sprintf("%s added to %s by %s", oneLine(user.DisplayName), oneLine(grp.DisplayName), oneLine(ev.Actor.DisplayName)),
	}
}
