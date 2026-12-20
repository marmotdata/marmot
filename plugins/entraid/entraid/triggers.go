package entraid

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/microsoftgraph/msgraph-sdk-go/auditlogs"
	"github.com/microsoftgraph/msgraph-sdk-go/models"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Entra ID and report changes as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerMemberAdded = "group_member_added"

	// addMemberActivity is the directory audit activity Entra records when a member is added to a group, by an admin, an app or the API.
	addMemberActivity = "Add member to group"

	defaultPollSeconds = 120
	// auditOverlap is how far back each read of the audit log reaches before the newest event already seen, since Entra can take several minutes to make an event readable.
	auditOverlap = 15 * time.Minute
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerMemberAdded,
		Version: 1,
		Title:   "Person added to a watched group",
		Description: "Fires once for each person added to a watched Entra ID group, such as an admin or production-access group, read from the tenant's directory audit log from when the watch starts. " +
			"Each event names the group, the user and who added them; the display names travel only as untrusted detail. Needs the AuditLog.Read.All permission.",
		Targets: []pluginsdk.TargetKind{kindGroup},
		Params: []pluginsdk.ToolParam{
			{Name: "groups", Description: "Object IDs of the groups to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 36, Pattern: uuidChars},
			{Name: "poll_seconds", Description: "How often to read the audit log. Defaults to 120", Type: pluginsdk.ParamInt, Min: 60, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Entra ID will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerMemberAdded {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, _, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newMemberWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.g, err = newGraph(ctx, config, s, "marmot-plugin-entraid/triggers"); err != nil {
		return err
	}
	w.base = w.g.base(config)
	return w.run(ctx)
}

// memberWatch polls the directory audit log for one group_member_added trigger.
type memberWatch struct {
	g      *graphClient
	base   string
	emit   func(pluginsdk.TriggerEvent) error
	now    func() time.Time
	groups []string
	poll   time.Duration
	// start is when the watch began; earlier events are never reported.
	start time.Time
	// newest is the time of the newest event read; the next read starts auditOverlap before it.
	newest time.Time
	// seen holds the events already handled within the overlap, by ID, with their times.
	seen map[string]time.Time
}

func newMemberWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*memberWatch, error) {
	raw, _ := params["groups"].([]string)
	if len(raw) == 0 {
		return nil, status.Error(codes.InvalidArgument, "groups: name at least one group to watch")
	}
	var watched []string
	for _, id := range raw {
		watched = append(watched, strings.ToLower(id))
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now().UTC().Truncate(time.Second)
	return &memberWatch{
		emit:   emit,
		now:    now,
		groups: watched,
		poll:   time.Duration(pollSeconds) * time.Second,
		start:  start,
		newest: start,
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
			log.Warn().Err(err).Msg("Entra ID audit log poll failed; trying again at the next poll")
		}
	}
}

func (w *memberWatch) pollOnce(ctx context.Context) error {
	since := w.newest.Add(-auditOverlap).UTC().Format(time.RFC3339)
	filter := "activityDisplayName eq '" + addMemberActivity + "' and activityDateTime ge " + since
	b := w.g.sdk.AuditLogs().DirectoryAudits()
	q := &auditlogs.DirectoryAuditsRequestBuilderGetRequestConfiguration{QueryParameters: &auditlogs.DirectoryAuditsRequestBuilderGetQueryParameters{Filter: &filter, Top: ptr(int32(pageSize))}}
	events, err := listAll[models.DirectoryAuditable]("reading the Entra ID audit log", w.base,
		func() (models.DirectoryAuditCollectionResponseable, error) { return b.Get(ctx, q) },
		func(link string) (models.DirectoryAuditCollectionResponseable, error) {
			return b.WithUrl(link).Get(ctx, nil)
		})
	if err != nil {
		return err
	}
	for _, ev := range events {
		id := str(ev.GetId())
		at := ev.GetActivityDateTime()
		if id == "" || at == nil {
			continue
		}
		if _, done := w.seen[id]; done {
			continue
		}
		w.seen[id] = *at
		if at.After(w.newest) {
			w.newest = *at
		}
		if at.Before(w.start) || str(ev.GetActivityDisplayName()) != addMemberActivity || ev.GetResult() == nil || *ev.GetResult() != models.SUCCESS_OPERATIONRESULT {
			continue
		}
		user, groupID, groupName := targetsOf(ev)
		if user == nil || !containsFold(w.groups, groupID) {
			continue
		}
		if err := w.emit(memberEvent(ev, user, strings.ToLower(groupID), groupName, *at)); err != nil {
			return err
		}
	}
	// Events older than the overlap cannot be read again, so they need not be remembered.
	cutoff := w.newest.Add(-auditOverlap - time.Minute)
	for id, at := range w.seen {
		if at.Before(cutoff) {
			delete(w.seen, id)
		}
	}
	return nil
}

// targetsOf finds the user an event added and the group it added them to: the group target, or else the Group.ObjectID property Entra records on the user target.
func targetsOf(ev models.DirectoryAuditable) (user models.TargetResourceable, groupID, groupName string) {
	for _, t := range ev.GetTargetResources() {
		switch strings.ToLower(str(t.GetTypeEscaped())) {
		case "user":
			if user == nil {
				user = t
			}
			for _, p := range t.GetModifiedProperties() {
				switch str(p.GetDisplayName()) {
				case "Group.ObjectID":
					if groupID == "" {
						groupID = unquote(str(p.GetNewValue()))
					}
				case "Group.DisplayName":
					if groupName == "" {
						groupName = unquote(str(p.GetNewValue()))
					}
				}
			}
		case "group":
			groupID = str(t.GetId())
			if n := str(t.GetDisplayName()); n != "" {
				groupName = n
			}
		}
	}
	if !uuidPattern.MatchString(groupID) {
		groupID = ""
	}
	return user, groupID, groupName
}

// unquote drops the JSON quotes Entra puts around a modified property's value.
func unquote(s string) string {
	return strings.Trim(strings.TrimSpace(s), `"`)
}

func memberEvent(ev models.DirectoryAuditable, user models.TargetResourceable, groupID, groupName string, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{"group_id": groupID}
	if id := str(user.GetId()); uuidPattern.MatchString(id) {
		facts["user_id"] = strings.ToLower(id)
	}
	if upn := oneLine(str(user.GetUserPrincipalName())); upn != "" {
		facts["user_principal_name"] = capText(upn, pluginsdk.MaxTriggerFactLength)
	}
	actor := ""
	if by := ev.GetInitiatedBy(); by != nil {
		switch {
		case by.GetUser() != nil && str(by.GetUser().GetId()) != "":
			facts["actor_type"] = "user"
			facts["actor_id"] = capText(oneLine(str(by.GetUser().GetId())), pluginsdk.MaxTriggerFactLength)
			actor = oneLine(str(by.GetUser().GetUserPrincipalName()))
			if actor == "" {
				actor = oneLine(str(by.GetUser().GetDisplayName()))
			}
		case by.GetApp() != nil:
			facts["actor_type"] = "app"
			if id := oneLine(str(by.GetApp().GetServicePrincipalId())); id != "" {
				facts["actor_id"] = capText(id, pluginsdk.MaxTriggerFactLength)
			}
			actor = oneLine(str(by.GetApp().GetDisplayName()))
		}
	}
	who := oneLine(str(user.GetUserPrincipalName()))
	if who == "" {
		who = oneLine(str(user.GetDisplayName()))
	}
	if groupName == "" {
		groupName = groupID
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerMemberAdded,
		Target:      pluginsdk.TriggerTarget{Kind: kindGroup, Name: groupID},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerMemberAdded, str(ev.GetId())),
		Detail:      fmt.Sprintf("%s added to %s by %s", who, oneLine(groupName), actor),
	}
}
