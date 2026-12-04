package grafana

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxAnnotation caps each annotation value, after redaction.
	maxAnnotation = 1 << 10
	// alertsBudget bounds the encoded alerts a read returns.
	alertsBudget = 192 << 10
)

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
		alerts, err = r.alertmanagerAlerts(ctx, grafanaAlertSource, req.BoolParam("include_silenced"))
	} else {
		var ds *datasource
		if ds, err = r.resolve(ctx, source, alertTypes); err != nil {
			return nil, err
		}
		ref, target, kind = refOf(ds), "datasource/"+ds.UID, kindDatasource
		if ds.Type == "alertmanager" {
			alerts, err = r.alertmanagerAlerts(ctx, ds.UID, req.BoolParam("include_silenced"))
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
func (r *reader) alertmanagerAlerts(ctx context.Context, uid string, includeSilenced bool) ([]alert, error) {
	query := url.Values{}
	query.Set("active", "true")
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
	alerts := make([]alert, 0, len(resp))
	for _, a := range resp {
		alerts = append(alerts, alert{
			Labels: a.Labels, Annotations: a.Annotations, State: a.Status.State,
			Since: a.StartsAt, Fingerprint: a.Fingerprint,
		})
	}
	return alerts, nil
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
