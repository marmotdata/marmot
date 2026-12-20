package googleworkspace

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Google Workspace and report changes as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMemberAdded = "group_member_added"

	// addMemberEvent is the Admin audit event Google records when a member is added to a group, from the Admin console or the API.
	addMemberEvent = "ADD_GROUP_MEMBER"

	defaultPollSeconds = 60
	// reportOverlap is how far back each read of the audit log reaches before the newest event already seen, since Google can make an event readable some minutes after the time it records.
	reportOverlap = 10 * time.Minute
	// activityFields keeps an audit event to who did it, when and the group and member it names.
	activityFields = "nextPageToken,items(id(time,uniqueQualifier),actor(email,callerType),events(name,parameters(name,value)))"
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMemberAdded,
		Version: 1,
		Title:   "Person added to a watched group",
		Description: "Fires once for each member added to a watched Google group, such as an admin or production-access group, read from the Admin audit log from when the watch starts. " +
			"Each event names the group, the member added and who added them.",
		Targets: []pluginsdk.TargetKind{kindGroup},
		Params: []pluginsdk.ToolParam{
			{Name: "groups", Description: "Email addresses of the groups to watch, such as admins@example.com", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 254, Pattern: emailChars},
			{Name: "poll_seconds", Description: "How often to read the audit log. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Google will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerMemberAdded {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newMemberWatch(params, config.Customer, emit, s.clock)
	if err != nil {
		return err
	}
	if w.svc, err = s.connect(ctx, config, []string{scopeReportsRead}, userAgent+"/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// memberWatch polls the audit log for one group_member_added trigger.
type memberWatch struct {
	svc      *services
	emit     func(pluginsdk.TriggerEvent) error
	now      func() time.Time
	customer string
	groups   []string
	poll     time.Duration
	// start is when the watch began; earlier events are never reported.
	start time.Time
	// newest is the time of the newest event read; the next read starts reportOverlap before it.
	newest time.Time
	// seen holds the events already handled within the overlap, by time and unique qualifier.
	seen map[string]time.Time
}

func newMemberWatch(params map[string]any, customer string, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*memberWatch, error) {
	raw, _ := params["groups"].([]string)
	var groups []string
	for _, g := range raw {
		g = strings.ToLower(strings.TrimSpace(g))
		if !emailPattern.MatchString(g) {
			return nil, status.Errorf(codes.InvalidArgument, "groups: %q is not a group email address", g)
		}
		groups = append(groups, g)
	}
	if len(groups) == 0 {
		return nil, status.Error(codes.InvalidArgument, "groups: name at least one group to watch")
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now().UTC().Truncate(time.Second)
	return &memberWatch{
		emit:     emit,
		now:      now,
		customer: customer,
		groups:   groups,
		poll:     time.Duration(pollSeconds) * time.Second,
		start:    start,
		newest:   start,
		seen:     map[string]time.Time{},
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
			log.Warn().Err(err).Msg("Google audit log poll failed; trying again at the next poll")
		}
	}
}

// added is one member added to a group, as an audit event records it.
type added struct {
	key        string
	at         time.Time
	group      string
	member     string
	actor      string
	callerType string
}

func (w *memberWatch) pollOnce(ctx context.Context) error {
	since := w.newest.Add(-reportOverlap).UTC().Format(time.RFC3339)
	until := w.now().UTC().Truncate(time.Second).Format(time.RFC3339)
	var found []added
	err := listPages("reading the Google Admin audit log", func(token string) (string, error) {
		call := w.svc.reports.Activities.List("all", "admin").Context(ctx).
			EventName(addMemberEvent).StartTime(since).EndTime(until).MaxResults(1000).Fields(activityFields)
		if w.customer != defaultCust {
			call = call.CustomerId(w.customer)
		}
		if token != "" {
			call = call.PageToken(token)
		}
		page, err := call.Do()
		if err != nil {
			return "", err
		}
		for _, a := range page.Items {
			if a == nil || a.Id == nil {
				continue
			}
			at, err := time.Parse(time.RFC3339, a.Id.Time)
			if err != nil {
				continue
			}
			actor, caller := "", ""
			if a.Actor != nil {
				actor, caller = a.Actor.Email, a.Actor.CallerType
			}
			for i, ev := range a.Events {
				if ev == nil || ev.Name != addMemberEvent {
					continue
				}
				x := added{key: a.Id.Time + "/" + strconv.FormatInt(a.Id.UniqueQualifier, 10) + "/" + strconv.Itoa(i), at: at, actor: actor, callerType: caller}
				for _, p := range ev.Parameters {
					if p == nil {
						continue
					}
					switch p.Name {
					case "GROUP_EMAIL":
						x.group = strings.ToLower(oneLine(p.Value))
					case "USER_EMAIL":
						x.member = strings.ToLower(oneLine(p.Value))
					}
				}
				found = append(found, x)
			}
		}
		return page.NextPageToken, nil
	})
	if err != nil {
		return err
	}
	// Google lists the newest event first; events are reported oldest first.
	slices.SortStableFunc(found, func(a, b added) int { return a.at.Compare(b.at) })
	for i := range found {
		x := &found[i]
		if _, done := w.seen[x.key]; done {
			continue
		}
		w.seen[x.key] = x.at
		if x.at.After(w.newest) {
			w.newest = x.at
		}
		if x.at.Before(w.start) || x.group == "" || x.member == "" || !slices.Contains(w.groups, x.group) {
			continue
		}
		if err := w.emit(memberEvent(x)); err != nil {
			return err
		}
	}
	// Events older than the overlap cannot be read again, so they need not be remembered.
	cutoff := w.newest.Add(-reportOverlap - time.Minute)
	for k, at := range w.seen {
		if at.Before(cutoff) {
			delete(w.seen, k)
		}
	}
	return nil
}

func memberEvent(x *added) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"group":  capText(x.group, pluginsdk.MaxTriggerFactLength),
		"member": capText(x.member, pluginsdk.MaxTriggerFactLength),
	}
	if a := oneLine(x.actor); a != "" {
		facts["actor"] = capText(a, pluginsdk.MaxTriggerFactLength)
	}
	if c := oneLine(x.callerType); c != "" {
		facts["actor_type"] = capText(c, pluginsdk.MaxTriggerFactLength)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerMemberAdded,
		Target:      pluginsdk.TriggerTarget{Kind: kindGroup, Name: x.group},
		Facts:       facts,
		ObservedAt:  x.at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMemberAdded, x.key),
		Detail:      fmt.Sprintf("%s added to %s by %s", x.member, x.group, oneLine(x.actor)),
	}
}
