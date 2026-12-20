package keycloak

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Keycloak and report changes as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMemberAdded = "group_member_added"

	defaultPollSeconds = 60
	// eventOverlap is how far back each read of the admin events reaches before the newest event already seen, so an event stored a little late is not missed.
	eventOverlap = 2 * time.Minute
	// maxEventsPerPoll bounds one poll of one realm.
	maxEventsPerPoll = 10000
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMemberAdded,
		Version: 1,
		Title:   "Person added to a watched group",
		Description: "Fires once for each person added to a watched Keycloak group, such as an admin or production-access group, read from the realm's admin events from when the watch starts. " +
			"The realm must save admin events, and the account needs the view-events role. Each event names the group, the user and who added them; the username travels only as untrusted detail.",
		Targets: []pluginsdk.TargetKind{kindGroup},
		Params: []pluginsdk.ToolParam{
			{Name: "groups", Description: "IDs of the groups to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 64, Pattern: idChars},
			{Name: "poll_seconds", Description: "How often to read the admin events. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters, access or the realm's event settings fails on the first poll, before any event, so a runner whose policy asks for something Keycloak will not give learns so when it starts rather than by silence.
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
	w.config = config
	w.login = func() (*api, error) { return newAPI(ctx, config, s.transport, "marmot-plugin-keycloak/triggers") }
	if err := w.checkRealms(ctx); err != nil {
		return err
	}
	return w.run(ctx)
}

// memberWatch polls the admin events of each configured realm for one group_member_added trigger.
type memberWatch struct {
	config *Config
	login  func() (*api, error)
	a      *api
	emit   func(pluginsdk.TriggerEvent) error
	now    func() time.Time
	groups []string
	poll   time.Duration
	// start is when the watch began; earlier events are never reported.
	start time.Time
	// newest is, per realm, the time of the newest event read; the next read starts eventOverlap before it.
	newest map[string]time.Time
	// seen holds the events already handled within the overlap, by key, with their times.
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
		start:  now().UTC().Truncate(time.Millisecond),
		newest: map[string]time.Time{},
		seen:   map[string]time.Time{},
	}, nil
}

// checkRealms signs in and refuses to start on a realm that does not save admin events, since the watch would otherwise never fire.
func (w *memberWatch) checkRealms(ctx context.Context) error {
	a, err := w.login()
	if err != nil {
		return err
	}
	w.a = a
	for _, realm := range w.config.Realms {
		var r realmRep
		if err := a.getJSON(ctx, "reading Keycloak realm "+realm, realm, nil, &r); err != nil {
			return err
		}
		if !r.AdminEventsEnabled {
			return status.Errorf(codes.FailedPrecondition, "realm %s does not save admin events: turn on Save events under Realm settings, Events, Admin events settings", realm)
		}
	}
	return w.pollOnce(ctx)
}

func (w *memberWatch) run(ctx context.Context) error {
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		err := w.pollOnce(ctx)
		// Access tokens are short-lived: sign in again once and retry.
		if statusOf(err) == http.StatusUnauthorized {
			if a, lerr := w.login(); lerr == nil {
				w.a = a
				err = w.pollOnce(ctx)
			} else {
				err = lerr
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A credential that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Keycloak admin events poll failed; trying again at the next poll")
		}
	}
}

// adminEvent holds what an admin event says about who did what to whom. Its representation, which can hold a full object, is never decoded.
type adminEvent struct {
	ID            string `json:"id"`
	Time          int64  `json:"time"`
	OperationType string `json:"operationType"`
	ResourceType  string `json:"resourceType"`
	ResourcePath  string `json:"resourcePath"`
	AuthDetails   struct {
		ClientID string `json:"clientId"`
		UserID   string `json:"userId"`
	} `json:"authDetails"`
	Details struct {
		Username string `json:"username"`
	} `json:"details"`
}

// key identifies an event: its ID, or on servers whose events have none its time, path and actor.
func (ev *adminEvent) key() string {
	if ev.ID != "" {
		return ev.ID
	}
	return strconv.FormatInt(ev.Time, 10) + " " + ev.ResourcePath + " " + ev.AuthDetails.UserID
}

func (w *memberWatch) pollOnce(ctx context.Context) error {
	for _, realm := range w.config.Realms {
		if err := w.pollRealm(ctx, realm); err != nil {
			return err
		}
	}
	// Events older than the overlap cannot be read again, so they need not be remembered.
	var oldest time.Time
	for _, realm := range w.config.Realms {
		t, ok := w.newest[realm]
		if !ok {
			t = w.start
		}
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	cutoff := oldest.Add(-eventOverlap - time.Minute)
	for k, at := range w.seen {
		if at.Before(cutoff) {
			delete(w.seen, k)
		}
	}
	return nil
}

func (w *memberWatch) pollRealm(ctx context.Context, realm string) error {
	newest, ok := w.newest[realm]
	if !ok {
		newest = w.start
	}
	from := newest.Add(-eventOverlap).UnixMilli()
	op := "reading the admin events of Keycloak realm " + realm
	var events []adminEvent
	err := pages(op, func(first, max int) (int, error) {
		var page []adminEvent
		q := url.Values{
			"resourceTypes":  {"GROUP_MEMBERSHIP"},
			"operationTypes": {"CREATE"},
			"dateFrom":       {strconv.FormatInt(from, 10)},
			"first":          {itoa(first)},
			"max":            {itoa(max)},
		}
		if err := w.a.getJSON(ctx, op, realm, q, &page, "admin-events"); err != nil {
			return 0, err
		}
		events = append(events, page...)
		if len(events) >= maxEventsPerPoll {
			return 0, fmt.Errorf("%s: more than %d events since the last poll", op, maxEventsPerPoll)
		}
		return len(page), nil
	})
	if err != nil {
		return err
	}
	// Keycloak sends the newest first; report oldest first.
	slices.SortStableFunc(events, func(x, y adminEvent) int {
		switch {
		case x.Time < y.Time:
			return -1
		case x.Time > y.Time:
			return 1
		}
		return 0
	})
	for i := range events {
		ev := &events[i]
		at := time.UnixMilli(ev.Time).UTC()
		key := realm + " " + ev.key()
		if _, done := w.seen[key]; done {
			continue
		}
		w.seen[key] = at
		if at.After(w.newest[realm]) {
			w.newest[realm] = at
		}
		if at.Before(w.start) || ev.OperationType != "CREATE" || ev.ResourceType != "GROUP_MEMBERSHIP" {
			continue
		}
		userID, groupID, ok := membershipPath(ev.ResourcePath)
		if !ok || !slices.Contains(w.groups, groupID) {
			continue
		}
		if err := w.emit(memberEvent(realm, ev, userID, groupID, at)); err != nil {
			return err
		}
	}
	return nil
}

// membershipPath reads users/{user}/groups/{group}, the resource path of a group membership event.
func membershipPath(p string) (userID, groupID string, ok bool) {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) != 4 || parts[0] != "users" || parts[2] != "groups" || !idPattern.MatchString(parts[1]) || !idPattern.MatchString(parts[3]) {
		return "", "", false
	}
	return parts[1], parts[3], true
}

func memberEvent(realm string, ev *adminEvent, userID, groupID string, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"realm":    capText(realm, pluginsdk.MaxTriggerFactLength),
		"group_id": groupID,
		"user_id":  userID,
	}
	if u := oneLine(ev.Details.Username); u != "" {
		facts["user_login"] = capText(u, pluginsdk.MaxTriggerFactLength)
	}
	if id := oneLine(ev.AuthDetails.UserID); id != "" {
		facts["actor_id"] = capText(id, pluginsdk.MaxTriggerFactLength)
	}
	if id := oneLine(ev.AuthDetails.ClientID); id != "" {
		facts["actor_client_id"] = capText(id, pluginsdk.MaxTriggerFactLength)
	}
	who := oneLine(ev.Details.Username)
	if who == "" {
		who = "user " + userID
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerMemberAdded,
		Target:      pluginsdk.TriggerTarget{Kind: kindGroup, Name: groupID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMemberAdded, realm, ev.key()),
		Detail:      fmt.Sprintf("%s added to group %s in realm %s", who, groupID, realm),
	}
}
