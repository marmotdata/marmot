package grafana

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches Grafana-managed alerts and reports each one that
// starts firing. It only reads. Which folders and rules it watches comes
// from the runner's own local policy, which passes them to Watch: Marmot
// never sends a trigger or a parameter to the plugin, it only receives
// the events.

const (
	triggerAlertFiring = "alert_firing"
	conditionFiring    = "firing"

	defaultAlertPollSeconds = 60
	// alertsSeenFor is how long a reported alert is remembered after it
	// was last seen firing.
	alertsSeenFor = 24 * time.Hour
	// maxLabelFacts bounds the labels an event carries as facts, leaving
	// room for the fixed ones under pluginsdk.MaxTriggerFacts.
	maxLabelFacts = 16
	// folderLabel is the label Grafana adds to every alert with the title
	// of its rule's folder.
	folderLabel = "grafana_folder"
)

// labelFactPattern admits the label names that can travel as facts, whose
// keys are snake_case.
var labelFactPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,50}$`)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerAlertFiring,
		Version: 1,
		Title:   "Alert firing",
		Description: "Fires once for each Grafana-managed alert that is firing, unsilenced, in a watched folder or of a watched rule, including those already firing when the watch starts; an alert that resolves and fires again fires again. " +
			"Its rule, folder and labels travel as facts; its summary and description travel only as untrusted detail.",
		Targets:    []pluginsdk.TargetKind{kindAlertRule},
		Conditions: []string{conditionFiring},
		Params: []pluginsdk.ToolParam{
			{Name: "folders", Description: "Folders to watch, by uid or title", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 190, Pattern: datasourceRefExpr},
			{Name: "rules", Description: "Alert rules to watch, by uid", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: 40, Pattern: uidExpr},
			{Name: "poll_seconds", Description: "How often to ask Grafana. Defaults to 60", Type: pluginsdk.ParamInt, Min: 10, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs one trigger until ctx ends. A folder it cannot find fails the
// watch before any poll, so a runner whose policy names one learns so when
// it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerAlertFiring {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	w, err := newAlertWatch(params)
	if err != nil {
		return err
	}
	w.emit = emit
	w.now = time.Now
	if s.now != nil {
		w.now = s.now
	}
	if s.tick > 0 {
		w.poll = s.tick
	}
	c, err := newConfigClient(ctx, config)
	if err != nil {
		return wireError(err)
	}
	c.userAgent = "marmot-plugin-grafana/trigger"
	w.client = c
	if err := w.resolveFolders(ctx); err != nil {
		return wireError(err)
	}
	return w.run(ctx)
}

// alertWatch polls Grafana's Alertmanager for one alert_firing trigger.
type alertWatch struct {
	client *client
	emit   func(pluginsdk.TriggerEvent) error
	now    func() time.Time
	poll   time.Duration

	folderRefs []string
	rules      map[string]bool
	// folders holds the titles of the watched folders, which is what the
	// grafana_folder label carries.
	folders map[string]bool

	// seen holds each reported alert, by fingerprint and start time, with
	// when it was last seen firing.
	seen map[string]time.Time
}

func newAlertWatch(params map[string]any) (*alertWatch, error) {
	req := pluginsdk.ToolRequest{Params: params}
	folders, _ := params["folders"].([]string)
	rules, _ := params["rules"].([]string)
	if len(folders) == 0 && len(rules) == 0 {
		return nil, status.Error(codes.InvalidArgument, "name at least one folder or rule to watch")
	}
	w := &alertWatch{
		folderRefs: folders, rules: map[string]bool{}, folders: map[string]bool{},
		poll: defaultAlertPollSeconds * time.Second, seen: map[string]time.Time{},
	}
	for _, r := range rules {
		w.rules[r] = true
	}
	if n, ok := req.IntParam("poll_seconds"); ok {
		w.poll = time.Duration(n) * time.Second
	}
	return w, nil
}

// resolveFolders turns the watched folders into their titles.
func (w *alertWatch) resolveFolders(ctx context.Context) error {
	if len(w.folderRefs) == 0 {
		return nil
	}
	var list []struct {
		UID   string `json:"uid"`
		Title string `json:"title"`
	}
	if err := w.client.get(ctx, "/api/folders", url.Values{"limit": {"1000"}}, &list); err != nil {
		return fmt.Errorf("listing folders: %w", err)
	}
	for _, ref := range w.folderRefs {
		i := slices.IndexFunc(list, func(f struct {
			UID   string `json:"uid"`
			Title string `json:"title"`
		}) bool {
			return f.UID == ref || f.Title == ref
		})
		if i < 0 {
			return fmt.Errorf("folder %q: %w", ref, ErrNotFound)
		}
		w.folders[list[i].Title] = true
	}
	return nil
}

func endsAlertWatch(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden)
}

func (w *alertWatch) run(ctx context.Context) error {
	for {
		if err := w.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A token that stops working ends the watch; anything else is
			// retried on the next poll.
			if endsAlertWatch(err) {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Grafana alert poll failed; trying again at the next poll")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.poll):
		}
	}
}

// firingAlert is one alert of Alertmanager's v2 API.
type firingAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    string            `json:"startsAt"`
	Fingerprint string            `json:"fingerprint"`
	Status      struct {
		State string `json:"state"`
	} `json:"status"`
}

func (w *alertWatch) pollOnce(ctx context.Context) error {
	query := url.Values{"active": {"true"}, "silenced": {"false"}, "inhibited": {"false"}}
	var alerts []firingAlert
	if _, err := w.client.getLimited(ctx, "/api/alertmanager/grafana/api/v2/alerts", query, maxQueryBytes, &alerts); err != nil {
		return err
	}
	if alerts == nil {
		return errNoList
	}
	sort.SliceStable(alerts, func(i, j int) bool { return alerts[i].StartsAt < alerts[j].StartsAt })
	now := w.now()
	for _, a := range alerts {
		if a.Status.State != "active" || a.Fingerprint == "" || !w.watches(a) {
			continue
		}
		key := a.Fingerprint + "|" + a.StartsAt
		_, done := w.seen[key]
		w.seen[key] = now
		if done {
			continue
		}
		if err := w.report(a, now); err != nil {
			return err
		}
	}
	w.forget(now)
	return nil
}

func (w *alertWatch) watches(a firingAlert) bool {
	return w.rules[a.Labels[ruleUIDLabel]] || w.folders[a.Labels[folderLabel]]
}

// report emits one event. Labels are set by rule authors and filled from
// query results, so they travel as bounded facts; annotations are free text
// and travel only as untrusted detail.
func (w *alertWatch) report(a firingAlert, now time.Time) error {
	ruleUID := a.Labels[ruleUIDLabel]
	facts := map[string]any{
		"condition":   conditionFiring,
		"fingerprint": capText(stripControl(a.Fingerprint), 64),
		"starts_at":   capText(stripControl(a.StartsAt), 64),
	}
	if ruleUID != "" {
		facts["rule_uid"] = capText(stripControl(ruleUID), 64)
	}
	if v := a.Labels["alertname"]; v != "" {
		facts["alertname"] = capText(stripControl(v), pluginsdk.MaxTriggerFactLength)
	}
	if v := a.Labels[folderLabel]; v != "" {
		facts["folder"] = capText(stripControl(v), pluginsdk.MaxTriggerFactLength)
	}
	names := make([]string, 0, len(a.Labels))
	for k := range a.Labels {
		if k != "alertname" && k != folderLabel && labelFactPattern.MatchString(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, k := range names[:min(len(names), maxLabelFacts)] {
		facts["label_"+k] = capText(stripControl(a.Labels[k]), pluginsdk.MaxTriggerFactLength)
	}

	detail := ""
	for _, k := range []string{"summary", "description"} {
		if v := a.Annotations[k]; v != "" {
			text, _, _ := cleanText(v, pluginsdk.MaxTriggerDetail)
			if detail != "" {
				detail += "\n"
			}
			detail += text
		}
	}

	name := ruleUID
	if name == "" {
		name = capText(stripControl(a.Labels["alertname"]), 253)
	}
	observed := now
	if t, err := time.Parse(time.RFC3339Nano, a.StartsAt); err == nil {
		observed = t
	}
	return w.emit(pluginsdk.TriggerEvent{
		Target:      pluginsdk.TriggerTarget{Kind: kindAlertRule, Namespace: capText(stripControl(a.Labels[folderLabel]), 253), Name: name},
		Facts:       facts,
		ObservedAt:  observed,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerAlertFiring, a.Fingerprint, a.StartsAt),
		Detail:      detail,
	})
}

// forget drops alerts not seen firing for a day.
func (w *alertWatch) forget(now time.Time) {
	cutoff := now.Add(-alertsSeenFor)
	for k, at := range w.seen {
		if at.Before(cutoff) {
			delete(w.seen, k)
		}
	}
}
