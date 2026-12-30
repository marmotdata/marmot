package grafana

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxAnnotation caps each annotation value, after redaction.
	maxAnnotation = 1 << 10
	// alertsBudget bounds the encoded alerts a read returns.
	alertsBudget = 192 << 10
)

// errNoList is an answer that holds no list, such as null, which says nothing about what fires.
var errNoList = errors.New("the answer holds no list")

// alert is one firing alert, in the same shape whichever kind of source
// it came from.
type alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations,omitempty"`
	// State is active or suppressed from an Alertmanager, firing or
	// pending from Prometheus.
	State string `json:"state"`
	// Since is when the alert started (Alertmanager) or became active
	// (Prometheus).
	Since string `json:"since,omitempty"`
	// Value is the expression's value when the alert fired, from
	// Prometheus only.
	Value       string `json:"value,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

type alertsResult struct {
	Source resultRef `json:"source"`
	Alerts []alert   `json:"alerts"`
	// Total is how many alerts matched, before the limit.
	Total     int  `json:"total"`
	Redacted  bool `json:"redacted"`
	Truncated bool `json:"truncated"`
	Untrusted bool `json:"untrusted"`
}

func (r *reader) listAlerts(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	name, value := req.StringParam("label_name"), req.StringParam("label_value")
	if _, set := req.Params["label_value"]; set && name == "" {
		return nil, fmt.Errorf("%w: label_value needs label_name", ErrBadRequest)
	}
	_, filterByValue := req.Params["label_value"]
	limit := int64(defaultAlertLimit)
	if n, ok := req.IntParam("limit"); ok {
		limit = n
	}

	source := req.StringParam("source")
	if source == "" {
		source = r.config.Tools.alertSource()
	}

	var (
		ref    resultRef
		alerts []alert
		target string
		kind   pluginsdk.TargetKind
		err    error
	)
	if source == grafanaAlertSource {
		if !r.config.Tools.allows(grafanaAlertSource, grafanaAlertSource) {
			return nil, fmt.Errorf("the Grafana Alertmanager is %w: allow \"grafana\" in tools.datasources", ErrOutOfScope)
		}
		ref, target, kind = resultRef{UID: grafanaAlertSource, Name: "Grafana", Type: "grafana"}, "alertmanager/grafana", kindAlertmanager
		if req.BoolParam("from_rules") {
			alerts, err = r.ruleAlerts(ctx, req.BoolParam("include_silenced"))
		} else {
			alerts, err = r.alertmanagerAlerts(ctx, grafanaAlertSource, true, req.BoolParam("include_silenced"))
		}
	} else {
		var ds *datasource
		if ds, err = r.resolve(ctx, source, alertTypes); err != nil {
			return nil, err
		}
		ref, target, kind = refOf(ds), "datasource/"+ds.UID, kindDatasource
		if ds.Type == "alertmanager" {
			alerts, err = r.alertmanagerAlerts(ctx, ds.UID, true, req.BoolParam("include_silenced"))
		} else {
			alerts, err = r.prometheusAlerts(ctx, ds.UID, req.BoolParam("include_pending"))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("listing alerts from %s: %w", ref.Name, err)
	}

	// Filtered here rather than by the source, so both kinds of source
	// match the label the same way, exactly.
	if name != "" {
		kept := alerts[:0]
		for _, a := range alerts {
			v, has := a.Labels[name]
			if has && (!filterByValue || v == value) {
				kept = append(kept, a)
			}
		}
		alerts = kept
	}
	// Newest first, then by labels, so the same alerts list the same way.
	sort.SliceStable(alerts, func(i, j int) bool {
		// Parsed, since sources write different precisions and zones.
		ti, _ := time.Parse(time.RFC3339Nano, alerts[i].Since)
		tj, _ := time.Parse(time.RFC3339Nano, alerts[j].Since)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return labelKey(alerts[i].Labels) < labelKey(alerts[j].Labels)
	})

	out := &alertsResult{Source: ref, Alerts: []alert{}, Total: len(alerts), Untrusted: true}
	size := 0
	for _, a := range alerts {
		if int64(len(out.Alerts)) == limit {
			out.Truncated = true
			break
		}
		clean, redacted, cut := cleanAlert(a)
		out.Redacted = out.Redacted || redacted
		out.Truncated = out.Truncated || cut
		encoded, _ := json.Marshal(clean)
		if size += len(encoded); size > alertsBudget {
			out.Truncated = true
			break
		}
		out.Alerts = append(out.Alerts, clean)
	}

	summary := fmt.Sprintf("%d of %d alerts from %s", len(out.Alerts), out.Total, ref.Name)
	return readResult(target, kind, summary, out, nil)
}

// cleanAlert caps labels, and redacts and caps annotations, which rule
// authors write and templates fill from label values.
func cleanAlert(a alert) (alert, bool, bool) {
	a.Labels = cleanLabels(a.Labels)
	redacted, cut := false, false
	if len(a.Annotations) > 0 {
		annotations := make(map[string]string, len(a.Annotations))
		for k, v := range a.Annotations {
			text, r, c := cleanText(v, maxAnnotation)
			annotations[capText(stripControl(k), maxLabelValue)] = text
			redacted, cut = redacted || r, cut || c
		}
		a.Annotations = annotations
	}
	a.State = capText(stripControl(a.State), 32)
	a.Since = capText(stripControl(a.Since), 64)
	a.Value = capText(stripControl(a.Value), 64)
	a.Fingerprint = capText(stripControl(a.Fingerprint), 64)
	return a, redacted, cut
}

// alertmanagerAlerts reads Alertmanager's v2 API through Grafana, which
// serves its own Alertmanager as "grafana" and an Alertmanager data
// source, Mimir's included, by the data source's uid.
func (r *reader) alertmanagerAlerts(ctx context.Context, uid string, active, includeSilenced bool) ([]alert, error) {
	query := url.Values{}
	query.Set("active", strconv.FormatBool(active))
	query.Set("silenced", strconv.FormatBool(includeSilenced))
	query.Set("inhibited", strconv.FormatBool(includeSilenced))
	var resp []struct {
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		StartsAt    string            `json:"startsAt"`
		Fingerprint string            `json:"fingerprint"`
		Status      struct {
			State string `json:"state"`
		} `json:"status"`
	}
	path := "/api/alertmanager/" + url.PathEscape(uid) + "/api/v2/alerts"
	if _, err := r.client.getLimited(ctx, path, query, maxQueryBytes, &resp); err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoList
	}
	alerts := make([]alert, 0, len(resp))
	for _, a := range resp {
		alerts = append(alerts, alert{
			Labels: a.Labels, Annotations: a.Annotations, State: a.Status.State,
			Since: a.StartsAt, Fingerprint: a.Fingerprint,
		})
	}
	return alerts, nil
}

// ruleAlerts reads what Grafana's own rules fire, as its Alertmanager lists it. The rules don't know what is silenced, so when any fires that is read too.
func (r *reader) ruleAlerts(ctx context.Context, includeSilenced bool) ([]alert, error) {
	groups, err := r.ruleGroups(ctx)
	if err != nil {
		return nil, err
	}
	var alerts []alert
	for _, g := range groups {
		for _, rule := range g.Rules {
			for _, a := range rule.Alerts {
				labels, fires := sentLabels(rule.UID, a.State, a.Labels)
				if !fires {
					continue
				}
				if rule.UID == "" {
					return nil, errors.New("this Grafana doesn't say which rule an alert is of")
				}
				alerts = append(alerts, alert{
					Labels: labels, Annotations: a.Annotations, State: "firing", Since: a.ActiveAt, Value: a.Value, Fingerprint: labelsFingerprint(labels),
				})
			}
		}
	}
	if len(alerts) == 0 || includeSilenced {
		return alerts, nil
	}
	silenced, err := r.alertmanagerAlerts(ctx, grafanaAlertSource, false, true)
	if err != nil {
		return nil, err
	}
	quiet := map[string]bool{}
	for _, a := range silenced {
		quiet[a.Fingerprint] = a.State == "suppressed"
	}
	return slices.DeleteFunc(alerts, func(a alert) bool { return quiet[a.Fingerprint] }), nil
}

// sentLabels are the labels a rule's alert has in Grafana's Alertmanager, and whether it is there at all. A state may carry its reason, as in "Alerting (NoData)".
func sentLabels(ruleUID, state string, labels map[string]string) (map[string]string, bool) {
	state, _, _ = strings.Cut(state, " ")
	renamed := ""
	switch strings.ToLower(state) {
	case "alerting", "recovering":
	case "nodata":
		renamed = "DatasourceNoData"
	case "error":
		renamed = "DatasourceError"
	default:
		return nil, false
	}
	sent := maps.Clone(labels)
	if sent == nil {
		sent = map[string]string{}
	}
	sent[ruleUIDLabel] = ruleUID
	if renamed != "" {
		sent["rulename"], sent["alertname"] = labels["alertname"], renamed
	}
	maps.DeleteFunc(sent, func(_, v string) bool { return v == "" })
	return sent, true
}

// labelsFingerprint is the fingerprint an Alertmanager gives an alert: FNV-1a over its sorted labels.
func labelsFingerprint(labels map[string]string) string {
	h := fnv.New64a()
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		_, _ = h.Write([]byte(k + "\xff" + labels[k] + "\xff"))
	}
	return fmt.Sprintf("%016x", h.Sum64())
}

// prometheusAlerts reads the alerts API of a Prometheus-compatible data
// source (Prometheus, or Mimir's ruler) through the data source proxy.
func (r *reader) prometheusAlerts(ctx context.Context, uid string, includePending bool) ([]alert, error) {
	var resp struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Alerts []struct {
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
				State       string            `json:"state"`
				ActiveAt    string            `json:"activeAt"`
				Value       string            `json:"value"`
			} `json:"alerts"`
		} `json:"data"`
	}
	if _, err := r.client.getLimited(ctx, proxyPath(uid, "/api/v1/alerts"), nil, maxQueryBytes, &resp); err != nil {
		return nil, err
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("the data source answered %q: %s", resp.Status, resp.Error)
	}
	alerts := make([]alert, 0, len(resp.Data.Alerts))
	for _, a := range resp.Data.Alerts {
		if a.State != "firing" && !(includePending && a.State == "pending") {
			continue
		}
		alerts = append(alerts, alert{
			Labels: a.Labels, Annotations: a.Annotations, State: a.State, Since: a.ActiveAt, Value: a.Value,
		})
	}
	return alerts, nil
}
