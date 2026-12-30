package grafana

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The alerting tools read a rule's state, silence its alerts and annotate
// dashboards, only in the folders the runner's tools.folders lists: an
// empty list allows none of them. A silence matches one rule by the
// __alert_rule_uid__ label Grafana puts on every alert a rule fires, so it
// never mutes anything else, and expire_silence only ends silences of
// that one shape. An annotation is deleted only with the receipt
// annotate_dashboard returned, which nothing without the runner's key can
// make.

// Target kinds of the alerting tools.
const (
	kindAlertRule  pluginsdk.TargetKind = "grafana/alertrule"
	kindSilence    pluginsdk.TargetKind = "grafana/silence"
	kindAnnotation pluginsdk.TargetKind = "grafana/annotation"
)

// Names of the alerting tools.
const (
	toolGetAlertState     = "get_alert_state"
	toolSilenceAlert      = "silence_alert"
	toolExpireSilence     = "expire_silence"
	toolAnnotateDashboard = "annotate_dashboard"
	toolDeleteAnnotation  = "delete_annotation"
)

const (
	// ruleUIDLabel is the label Grafana adds to every alert a rule fires.
	ruleUIDLabel = "__alert_rule_uid__"
	// maxSilenceMinutes is a week, the longest silence a task may set.
	maxSilenceMinutes = 7 * 24 * 60
	maxCommentLength  = 256
	maxAnnotationText = pluginsdk.MaxStringParamLength
	receiptHexLen     = 32
	// annotationTag marks the annotations the tools add.
	annotationTag = "marmot"
	// maxAnnotationLookup bounds the annotations read to find the one a
	// delete names.
	maxAnnotationLookup = 1000
	uidExpr             = `[A-Za-z0-9][A-Za-z0-9_-]{0,39}`
	silenceIDExpr       = `[A-Za-z0-9][A-Za-z0-9-]{0,63}`
)

// alertingToolSpecs are the tools that act on alert rules, silences and
// annotations.
func alertingToolSpecs() []pluginsdk.ToolSpec {
	ruleParam := pluginsdk.ToolParam{
		Name: "rule_uid", Description: "uid of a Grafana-managed alert rule, as its AlertRule asset in Marmot records it",
		Type: pluginsdk.ParamString, Required: true, MaxLength: 40, Pattern: uidExpr,
	}
	dashboardParam := pluginsdk.ToolParam{
		Name: "dashboard_uid", Description: "uid of the dashboard, as its Dashboard asset in Marmot records it",
		Type: pluginsdk.ParamString, Required: true, MaxLength: 40, Pattern: uidExpr,
	}
	return []pluginsdk.ToolSpec{
		{
			Name:          toolGetAlertState,
			Version:       1,
			Title:         "Get an alert rule's state",
			Description:   "Returns the state and health of a Grafana-managed alert rule in a folder listed in tools.folders, when it was last evaluated, the alerts it is firing with their labels and annotations, and the silences that mute it. Annotations are written by rule authors and filled in from labels, so the result is marked untrusted.",
			Targets:       []pluginsdk.TargetKind{kindAlertRule},
			Params:        []pluginsdk.ToolParam{ruleParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:    toolSilenceAlert,
			Version: 1,
			Title:   "Silence an alert rule",
			Description: "Creates a silence in Grafana's Alertmanager that mutes every alert of one alert rule, in a folder listed in tools.folders, for up to a week, matching only the rule's own uid. The rule keeps being evaluated; only its notifications stop. " +
				"Undone by expiring the silence.",
			Targets: []pluginsdk.TargetKind{kindSilence},
			Params: []pluginsdk.ToolParam{
				ruleParam,
				{Name: "duration_minutes", Description: "How long the silence lasts, from now, in minutes", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxSilenceMinutes},
				{Name: "comment", Description: "Why the rule is silenced, shown on the silence in Grafana", Type: pluginsdk.ParamString, MaxLength: maxCommentLength},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolExpireSilence,
		},
		{
			Name:    toolExpireSilence,
			Version: 1,
			Title:   "Expire a silence",
			Description: "Ends a silence of one alert rule in a folder listed in tools.folders, such as one silence_alert created, so the rule's alerts notify again. Only a silence that matches a single rule by its uid can be expired. " +
				"Undone by silencing the rule again for the time the silence had left.",
			Targets: []pluginsdk.TargetKind{kindSilence},
			Params: []pluginsdk.ToolParam{
				{Name: "silence_id", Description: "id of the silence, as silence_alert or get_alert_state returned it", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: silenceIDExpr},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSilenceAlert,
		},
		{
			Name:    toolAnnotateDashboard,
			Version: 1,
			Title:   "Annotate a dashboard",
			Description: "Adds an annotation at the current time to a dashboard in a folder listed in tools.folders, or to one of its panels, tagged marmot and ending with a line naming the task run, such as a note on what a task found. " +
				"Undone by deleting the annotation, though people may already have seen it.",
			Targets: []pluginsdk.TargetKind{kindAnnotation},
			Params: []pluginsdk.ToolParam{
				dashboardParam,
				{Name: "text", Description: "The annotation's text. Short and specific", Type: pluginsdk.ParamString, Required: true, MaxLength: maxAnnotationText, Multiline: true},
				{Name: "panel_id", Description: "id of the panel to annotate. Unset annotates the whole dashboard", Type: pluginsdk.ParamInt, Min: 1, Max: math.MaxInt32},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolDeleteAnnotation,
		},
		{
			// Here as the inverse of annotate_dashboard. It deletes only an
			// annotation that tool added, proven by the receipt it returned.
			Name:        toolDeleteAnnotation,
			Version:     1,
			Title:       "Delete an added annotation",
			Description: "Deletes an annotation annotate_dashboard added, named by the dashboard, annotation and receipt it returned, so it cannot delete anyone else's annotation. Undone by adding the annotation's text again, at the time of the undo.",
			Targets:     []pluginsdk.TargetKind{kindAnnotation},
			Params: []pluginsdk.ToolParam{
				dashboardParam,
				{Name: "annotation_id", Description: "id of the annotation", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: math.MaxInt32},
				{Name: "receipt", Description: "The receipt annotate_dashboard returned", Type: pluginsdk.ParamString, Required: true, MaxLength: receiptHexLen, Pattern: `[0-9a-f]{32}`},
			},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAnnotateDashboard,
		},
	}
}

var (
	// ErrStale is a target that changed after the tool was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrNotOurs is an annotation or silence the tools may not touch.
	ErrNotOurs = errors.New("not one the tools may change")
)

// allowsFolder reports whether tools.folders lists a folder, by uid or
// title. An empty list allows none. A dashboard at Grafana's root is in
// the folder "General".
func (c *ToolsConfig) allowsFolder(uid, title string) bool {
	if uid == "" && title == "" {
		title = "General"
	}
	for _, f := range c.Folders {
		if (uid != "" && f == uid) || (title != "" && f == title) {
			return true
		}
	}
	return false
}

func (r *reader) checkFolder(uid, title, what string) error {
	if len(r.config.Tools.Folders) == 0 {
		return fmt.Errorf("%s is %w: tools.folders is empty, which allows no folder", what, ErrOutOfScope)
	}
	if !r.config.Tools.allowsFolder(uid, title) {
		label := title
		if label == "" {
			label = uid
		}
		return fmt.Errorf("%s is in folder %q, which is %w: allow it in tools.folders", what, capText(stripControl(label), 190), ErrOutOfScope)
	}
	return nil
}

// foundRule is one Grafana-managed alert rule found by uid.
type foundRule struct {
	UID       string
	Title     string
	Folder    string
	FolderUID string
	Group     string
}

// findRule finds a rule in the ruler listing and checks its folder.
func (r *reader) findRule(ctx context.Context, uid string) (*foundRule, error) {
	folders, err := r.client.alertRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing alert rules: %w", err)
	}
	for folder, groups := range folders {
		for _, g := range groups {
			for _, rule := range g.Rules {
				ga := rule.GrafanaAlert
				if ga == nil || ga.UID != uid {
					continue
				}
				found := &foundRule{UID: ga.UID, Title: stripControl(ga.Title), Folder: folder, FolderUID: ga.NamespaceUID, Group: firstNonEmpty(ga.RuleGroup, g.Name)}
				if err := r.checkFolder(found.FolderUID, found.Folder, "alert rule "+uid); err != nil {
					return nil, err
				}
				return found, nil
			}
		}
	}
	return nil, fmt.Errorf("alert rule %q: %w", uid, ErrNotFound)
}

func (f *foundRule) label() string {
	return fmt.Sprintf("%q in %s", capText(f.Title, 120), capText(stripControl(f.Folder), 120))
}

// silence is one silence of Grafana's Alertmanager.
type silence struct {
	ID       string    `json:"id"`
	Matchers []matcher `json:"matchers"`
	StartsAt string    `json:"startsAt"`
	EndsAt   string    `json:"endsAt"`
	Updated  string    `json:"updatedAt"`
	Comment  string    `json:"comment"`
	Status   struct {
		State string `json:"state"`
	} `json:"status"`
}

type matcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"isRegex"`
	IsEqual *bool  `json:"isEqual,omitempty"`
}

const silencesPath = "/api/alertmanager/grafana/api/v2/silences"

// ruleOf returns the rule uid a silence mutes, when it mutes exactly one
// rule by its uid and nothing else.
func (s *silence) ruleOf() string {
	if len(s.Matchers) != 1 {
		return ""
	}
	m := s.Matchers[0]
	if m.Name != ruleUIDLabel || m.IsRegex || (m.IsEqual != nil && !*m.IsEqual) {
		return ""
	}
	return m.Value
}

func (s *silence) live() bool {
	return s.Status.State == "active" || s.Status.State == "pending"
}

// ruleSilences returns the live silences that mute exactly one rule.
func (r *reader) ruleSilences(ctx context.Context, uid string) ([]silence, error) {
	var all []silence
	if _, err := r.client.getLimited(ctx, silencesPath, url.Values{"filter": {ruleUIDLabel + "=" + strconv.Quote(uid)}}, maxQueryBytes, &all); err != nil {
		return nil, fmt.Errorf("listing silences: %w", err)
	}
	var out []silence
	for _, s := range all {
		if s.live() && s.ruleOf() == uid {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func silenceIDs(list []silence) string {
	ids := make([]string, 0, len(list))
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, ",")
}

// ruleState is one rule of Grafana's Prometheus-style rules listing.
type ruleState struct {
	UID            string            `json:"uid"`
	Name           string            `json:"name"`
	State          string            `json:"state"`
	Health         string            `json:"health"`
	LastError      string            `json:"lastError"`
	LastEvaluation string            `json:"lastEvaluation"`
	IsPaused       bool              `json:"isPaused"`
	Labels         map[string]string `json:"labels"`
	Alerts         []struct {
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		State       string            `json:"state"`
		ActiveAt    string            `json:"activeAt"`
		Value       string            `json:"value"`
	} `json:"alerts"`
}

type evaluatedGroup struct {
	Name  string      `json:"name"`
	File  string      `json:"file"`
	Rules []ruleState `json:"rules"`
}

// ruleGroups reads the state of every rule Grafana evaluates.
func (r *reader) ruleGroups(ctx context.Context) ([]evaluatedGroup, error) {
	var resp struct {
		Data struct {
			Groups []evaluatedGroup `json:"groups"`
		} `json:"data"`
	}
	if _, err := r.client.getLimited(ctx, "/api/prometheus/grafana/api/v1/rules", nil, maxQueryBytes, &resp); err != nil {
		return nil, fmt.Errorf("reading rule states: %w", err)
	}
	if resp.Data.Groups == nil {
		return nil, fmt.Errorf("reading rule states: %w", errNoList)
	}
	return resp.Data.Groups, nil
}

// ruleStateOf reads a rule's evaluation state, matched by uid, or by
// folder, group and title on a Grafana that leaves the uid out.
func (r *reader) ruleStateOf(ctx context.Context, rule *foundRule) (*ruleState, error) {
	groups, err := r.ruleGroups(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		for i := range g.Rules {
			rs := &g.Rules[i]
			if rs.UID == rule.UID || (rs.UID == "" && g.File == rule.Folder && g.Name == rule.Group && rs.Name == rule.Title) {
				return rs, nil
			}
		}
	}
	return nil, fmt.Errorf("alert rule %q has not been evaluated yet: %w", rule.UID, ErrNotFound)
}

type alertStateResult struct {
	Rule struct {
		UID       string `json:"uid"`
		Title     string `json:"title"`
		Folder    string `json:"folder"`
		FolderUID string `json:"folder_uid"`
		Group     string `json:"rule_group"`
	} `json:"rule"`
	State          string          `json:"state"`
	Health         string          `json:"health"`
	LastEvaluation string          `json:"last_evaluation,omitempty"`
	LastError      string          `json:"last_error,omitempty"`
	Paused         bool            `json:"paused"`
	Alerts         []alert         `json:"alerts"`
	Silences       []silenceResult `json:"silences"`
	Redacted       bool            `json:"redacted"`
	Truncated      bool            `json:"truncated"`
	Untrusted      bool            `json:"untrusted"`
}

type silenceResult struct {
	ID     string `json:"id"`
	EndsAt string `json:"ends_at"`
	State  string `json:"state"`
}

func (r *reader) getAlertState(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	rule, err := r.findRule(ctx, req.StringParam("rule_uid"))
	if err != nil {
		return nil, err
	}
	rs, err := r.ruleStateOf(ctx, rule)
	if err != nil {
		return nil, err
	}
	silences, err := r.ruleSilences(ctx, rule.UID)
	if err != nil {
		return nil, err
	}
	out := &alertStateResult{
		State: capText(stripControl(rs.State), 32), Health: capText(stripControl(rs.Health), 32),
		LastEvaluation: capText(stripControl(rs.LastEvaluation), 64), Paused: rs.IsPaused,
		Alerts: []alert{}, Silences: []silenceResult{}, Untrusted: true,
	}
	out.Rule.UID, out.Rule.Title, out.Rule.Folder, out.Rule.FolderUID, out.Rule.Group = rule.UID, capText(rule.Title, 190), capText(stripControl(rule.Folder), 190), rule.FolderUID, capText(stripControl(rule.Group), 190)
	if rs.LastError != "" {
		text, redacted, cut := cleanText(rs.LastError, maxAnnotation)
		out.LastError, out.Redacted, out.Truncated = text, redacted, cut
	}
	size := 0
	for _, a := range rs.Alerts {
		if len(out.Alerts) == defaultAlertLimit {
			out.Truncated = true
			break
		}
		clean, redacted, cut := cleanAlert(alert{Labels: a.Labels, Annotations: a.Annotations, State: a.State, Since: a.ActiveAt, Value: a.Value})
		out.Redacted, out.Truncated = out.Redacted || redacted, out.Truncated || cut
		encoded, _ := json.Marshal(clean)
		if size += len(encoded); size > alertsBudget {
			out.Truncated = true
			break
		}
		out.Alerts = append(out.Alerts, clean)
	}
	for _, s := range silences {
		out.Silences = append(out.Silences, silenceResult{ID: capText(stripControl(s.ID), 64), EndsAt: capText(stripControl(s.EndsAt), 64), State: s.Status.State})
	}
	summary := fmt.Sprintf("Alert rule %s is %s with %d alerts", rule.label(), out.State, len(rs.Alerts))
	return readResult("alertrule/"+rule.UID, kindAlertRule, summary, out, nil)
}

// writeState is what a write looked at, and the plan made from it.
type writeState struct {
	req  pluginsdk.ToolRequest
	plan *pluginsdk.ToolPlan

	rule     *foundRule
	silence  *silence
	dash     *dashboardResponse
	panelID  int64
	text     string
	original string
	// done is the summary of the change once made.
	done string
}

// lookWrite reads what a write would change and plans it. PlanTool and
// ExecuteTool both call it, so what runs is what was planned.
func (r *reader) lookWrite(ctx context.Context, req pluginsdk.ToolRequest) (*writeState, error) {
	switch req.Tool {
	case toolSilenceAlert:
		return r.lookSilence(ctx, req)
	case toolExpireSilence:
		return r.lookExpire(ctx, req)
	case toolAnnotateDashboard:
		return r.lookAnnotate(ctx, req)
	case toolDeleteAnnotation:
		return r.lookDeleteAnnotation(ctx, req)
	}
	return nil, fmt.Errorf("%w: unknown tool %q", ErrBadRequest, req.Tool)
}

func (r *reader) lookSilence(ctx context.Context, req pluginsdk.ToolRequest) (*writeState, error) {
	rule, err := r.findRule(ctx, req.StringParam("rule_uid"))
	if err != nil {
		return nil, err
	}
	existing, err := r.ruleSilences(ctx, rule.UID)
	if err != nil {
		return nil, err
	}
	minutes, _ := req.IntParam("duration_minutes")
	after, _ := json.Marshal(map[string]any{"matchers": []string{ruleUIDLabel + "=" + rule.UID}, "duration_minutes": minutes}) // always encodes
	st := &writeState{req: req, rule: rule}
	st.plan = &pluginsdk.ToolPlan{
		Target:       "alertrule/" + rule.UID,
		TargetKind:   kindSilence,
		Summary:      fmt.Sprintf("Silence alert rule %s for %d minutes", rule.label(), minutes),
		After:        after,
		Precondition: "silences:" + rule.UID + ":" + rule.FolderUID + ":" + silenceIDs(existing),
	}
	if len(existing) > 0 {
		st.plan.Warnings = append(st.plan.Warnings, fmt.Sprintf("the rule already has %d live silences; this adds another", len(existing)))
	}
	return st, nil
}

func (r *reader) lookExpire(ctx context.Context, req pluginsdk.ToolRequest) (*writeState, error) {
	id := req.StringParam("silence_id")
	var s silence
	if _, err := r.client.getLimited(ctx, "/api/alertmanager/grafana/api/v2/silence/"+url.PathEscape(id), nil, maxWriteResponseBytes, &s); err != nil {
		return nil, fmt.Errorf("reading silence %s: %w", id, err)
	}
	if s.ID != id {
		return nil, fmt.Errorf("silence %q: %w", id, ErrNotFound)
	}
	if !s.live() {
		return nil, fmt.Errorf("%w: silence %s has already expired", ErrBadRequest, id)
	}
	uid := s.ruleOf()
	if uid == "" {
		return nil, fmt.Errorf("silence %s matches more than one alert rule by its uid, so it is %w", id, ErrNotOurs)
	}
	rule, err := r.findRule(ctx, uid)
	if err != nil {
		return nil, err
	}
	before, _ := json.Marshal(map[string]string{"silence_id": id, "ends_at": s.EndsAt}) // strings always encode
	st := &writeState{req: req, rule: rule, silence: &s}
	st.plan = &pluginsdk.ToolPlan{
		Target:       "silence/" + id,
		TargetKind:   kindSilence,
		Summary:      "Expire the silence of alert rule " + rule.label(),
		Before:       before,
		Precondition: "silence:" + id + ":" + s.Updated + ":" + s.EndsAt,
	}
	return st, nil
}

func (r *reader) lookAnnotate(ctx context.Context, req pluginsdk.ToolRequest) (*writeState, error) {
	if _, err := r.receiptKey(); err != nil {
		return nil, err
	}
	dash, err := r.readDashboard(ctx, req.StringParam("dashboard_uid"))
	if err != nil {
		return nil, err
	}
	text := req.StringParam("text")
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("%w: text is empty", ErrBadRequest)
	}
	st := &writeState{req: req, dash: dash, text: text}
	target := "dashboard " + capText(stripControl(dash.Dashboard.Title), 120)
	if id, ok := req.IntParam("panel_id"); ok {
		if !hasPanel(dash.Dashboard, id) {
			return nil, fmt.Errorf("dashboard %s has no panel %d: %w", dash.Dashboard.UID, id, ErrNotFound)
		}
		st.panelID = id
		target += fmt.Sprintf(", panel %d", id)
	}
	st.done = "Annotated " + target
	after, _ := json.Marshal(map[string]any{"text": text, "tags": []string{annotationTag}}) // always encodes
	st.plan = &pluginsdk.ToolPlan{
		Target:       "dashboard/" + dash.Dashboard.UID,
		TargetKind:   kindAnnotation,
		Summary:      "Annotate " + target,
		After:        after,
		Diff:         "+ " + strings.ReplaceAll(text, "\n", "\n+ "),
		Precondition: fmt.Sprintf("dashboard:%s:%d:%d", dash.Dashboard.UID, dash.Dashboard.Version, st.panelID),
	}
	return st, nil
}

// readDashboard reads a dashboard and checks its folder.
func (r *reader) readDashboard(ctx context.Context, uid string) (*dashboardResponse, error) {
	dash, err := r.client.dashboard(ctx, uid)
	if err != nil {
		return nil, fmt.Errorf("reading dashboard %s: %w", uid, err)
	}
	if err := r.checkFolder(dash.Meta.FolderUID, dash.Meta.FolderTitle, "dashboard "+uid); err != nil {
		return nil, err
	}
	return dash, nil
}

func hasPanel(d dashboard, id int64) bool {
	raw := d.Panels
	for _, row := range d.Rows {
		raw = append(raw, row.Panels...)
	}
	return slices.ContainsFunc(flattenPanels(raw), func(p panel) bool { return p.ID == id })
}

// annotation is one entry of Grafana's annotation search.
type annotation struct {
	ID           int64    `json:"id"`
	DashboardUID string   `json:"dashboardUID"`
	PanelID      int64    `json:"panelId"`
	Text         string   `json:"text"`
	Tags         []string `json:"tags"`
	Updated      int64    `json:"updated"`
}

func (r *reader) lookDeleteAnnotation(ctx context.Context, req pluginsdk.ToolRequest) (*writeState, error) {
	uid := req.StringParam("dashboard_uid")
	id, _ := req.IntParam("annotation_id")
	key, err := r.receiptKey()
	if err != nil {
		return nil, err
	}
	if !hmac.Equal([]byte(req.StringParam("receipt")), []byte(annotationReceipt(key, r.config.Host, uid, id))) {
		return nil, fmt.Errorf("%w: the receipt does not match the annotation", ErrNotOurs)
	}
	dash, err := r.readDashboard(ctx, uid)
	if err != nil {
		return nil, err
	}
	var list []annotation
	query := url.Values{"dashboardUID": {uid}, "tags": {annotationTag}, "type": {"annotation"}, "limit": {strconv.Itoa(maxAnnotationLookup)}}
	if _, err := r.client.getLimited(ctx, "/api/annotations", query, maxQueryBytes, &list); err != nil {
		return nil, fmt.Errorf("finding the annotation: %w", err)
	}
	i := slices.IndexFunc(list, func(a annotation) bool { return a.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("annotation %d on dashboard %s is no longer there: %w", id, uid, ErrNotFound)
	}
	a := list[i]
	st := &writeState{req: req, dash: dash, panelID: a.PanelID}
	var warnings []string
	if text, ok := withoutFooter(a.Text); ok {
		st.original = text
	} else {
		warnings = append(warnings, "the annotation was edited, so deleting it cannot be undone by adding it again")
	}
	title := capText(stripControl(dash.Dashboard.Title), 120)
	st.done = fmt.Sprintf("Deleted annotation %d from dashboard %s", id, title)
	st.plan = &pluginsdk.ToolPlan{
		Target:       "dashboard/" + uid,
		TargetKind:   kindAnnotation,
		Summary:      fmt.Sprintf("Delete annotation %d from dashboard %s", id, title),
		Precondition: fmt.Sprintf("annotation:%d:%d", id, a.Updated),
		Warnings:     warnings,
	}
	if st.original != "" {
		st.plan.Before, _ = json.Marshal(map[string]string{"text": st.original}) // strings always encode
		st.plan.Diff = "- " + strings.ReplaceAll(st.original, "\n", "\n- ")
	}
	return st, nil
}

// receiptKey is what annotation receipts are keyed by: the service
// account token when there is one, which only the runner holds, otherwise
// the runner's tools.receipt_key. A token minted per call cannot key a
// receipt that must outlive it.
func (r *reader) receiptKey() (string, error) {
	if r.config.APIKey != "" {
		return r.config.APIKey, nil
	}
	if r.config.Tools.ReceiptKey != "" {
		return r.config.Tools.ReceiptKey, nil
	}
	return "", fmt.Errorf("%w: annotations need a key for their receipts: set tools.receipt_key in the pipeline's settings, or sign in with a service account token", ErrOutOfScope)
}

// annotationReceipt proves an annotation was added by these tools with this
// key: an HMAC over the Grafana, the dashboard and the annotation. A
// changed key makes older receipts unusable, which only means an old
// annotation must be deleted in Grafana.
func annotationReceipt(key, host, dashboardUID string, id int64) string {
	k := hmac.New(sha256.New, []byte(key))
	k.Write([]byte("marmot-plugin-grafana annotation receipt v1"))
	m := hmac.New(sha256.New, k.Sum(nil))
	m.Write([]byte(host + "\x00" + dashboardUID + "\x00" + strconv.FormatInt(id, 10)))
	return hex.EncodeToString(m.Sum(nil))[:receiptHexLen]
}

// annotationFooter is the line every annotation the tools add ends with.
func annotationFooter(origin string) string {
	by, _ := pluginsdk.ParseOrigin(origin) // an origin that can't be read is worded as Marmot alone
	return "\n\nAdded by " + by.Label()
}

// withoutFooter recovers the text annotate_dashboard was given from an
// annotation it added, whatever asked for it.
func withoutFooter(text string) (string, bool) {
	i := -1
	for _, by := range []string{"a Marmot task (run ", "Ask Marmot (turn ", "a Marmot MCP client (call "} {
		i = max(i, strings.LastIndex(text, "\n\nAdded by "+by))
	}
	if i < 0 || !strings.HasSuffix(text, ")") || strings.Contains(text[i+2:], "\n") {
		return "", false
	}
	return text[:i], strings.TrimSpace(text[:i]) != ""
}

// silencedBy is who a silence says made it.
func silencedBy(origin string) string {
	if run, ok := strings.CutPrefix(origin, pluginsdk.TaskRunOrigin); ok {
		return "Marmot task run " + capText(run, 64)
	}
	return "Marmot " + capText(origin, 64)
}

// executeWrite makes the change a plan described.
func (r *reader) executeWrite(ctx context.Context, st *writeState, origin string) (*pluginsdk.ToolResult, error) {
	switch st.req.Tool {
	case toolSilenceAlert:
		minutes, _ := st.req.IntParam("duration_minutes")
		comment := strings.TrimSpace(stripControl(st.req.StringParam("comment")))
		if comment == "" {
			comment = "Silenced by Marmot"
		}
		by := silencedBy(origin)
		yes := true
		body := map[string]any{
			"matchers":  []matcher{{Name: ruleUIDLabel, Value: st.rule.UID, IsEqual: &yes}},
			"startsAt":  r.now.Format(time.RFC3339),
			"endsAt":    r.now.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339),
			"createdBy": by,
			"comment":   comment + " (" + by + ")",
		}
		var made struct {
			SilenceID string `json:"silenceID"`
		}
		if err := r.client.send(ctx, http.MethodPost, silencesPath, body, &made); err != nil {
			return nil, fmt.Errorf("creating the silence: %w", err)
		}
		if made.SilenceID == "" {
			return nil, errors.New("creating the silence: Grafana returned no silence id")
		}
		after, _ := json.Marshal(map[string]string{"silence_id": made.SilenceID, "ends_at": body["endsAt"].(string)}) // strings always encode
		return &pluginsdk.ToolResult{
			Target: "silence/" + made.SilenceID, TargetKind: kindSilence,
			Summary: fmt.Sprintf("Silenced alert rule %s for %d minutes", st.rule.label(), minutes),
			After:   after,
			Undo:    &pluginsdk.ToolRequest{Tool: toolExpireSilence, Params: map[string]any{"silence_id": made.SilenceID}},
		}, nil

	case toolExpireSilence:
		id := st.silence.ID
		if err := r.client.send(ctx, http.MethodDelete, "/api/alertmanager/grafana/api/v2/silence/"+url.PathEscape(id), nil, nil); err != nil {
			return nil, fmt.Errorf("expiring the silence: %w", err)
		}
		result := &pluginsdk.ToolResult{
			Target: "silence/" + id, TargetKind: kindSilence,
			Summary: "Expired the silence of alert rule " + st.rule.label(),
			Before:  st.plan.Before,
		}
		if ends, err := time.Parse(time.RFC3339Nano, st.silence.EndsAt); err == nil && ends.After(r.now) {
			left := int64(math.Ceil(ends.Sub(r.now).Minutes()))
			result.Undo = &pluginsdk.ToolRequest{Tool: toolSilenceAlert, Params: map[string]any{
				"rule_uid": st.rule.UID, "duration_minutes": min(max(left, 1), maxSilenceMinutes),
			}}
		}
		return result, nil

	case toolAnnotateDashboard:
		key, err := r.receiptKey()
		if err != nil {
			return nil, err
		}
		uid := st.dash.Dashboard.UID
		body := map[string]any{
			"dashboardUID": uid,
			"time":         r.now.UnixMilli(),
			"tags":         []string{annotationTag},
			"text":         st.text + annotationFooter(origin),
		}
		if st.panelID != 0 {
			body["panelId"] = st.panelID
		}
		var made struct {
			ID int64 `json:"id"`
		}
		if err := r.client.send(ctx, http.MethodPost, "/api/annotations", body, &made); err != nil {
			return nil, fmt.Errorf("adding the annotation: %w", err)
		}
		if made.ID == 0 {
			return nil, errors.New("adding the annotation: Grafana returned no annotation id")
		}
		after, _ := json.Marshal(map[string]any{"dashboard_uid": uid, "annotation_id": made.ID}) // always encodes
		return &pluginsdk.ToolResult{
			Target: "dashboard/" + uid, TargetKind: kindAnnotation,
			Summary: st.done,
			After:   after,
			Undo: &pluginsdk.ToolRequest{Tool: toolDeleteAnnotation, Params: map[string]any{
				"dashboard_uid": uid, "annotation_id": made.ID, "receipt": annotationReceipt(key, r.config.Host, uid, made.ID),
			}},
		}, nil

	case toolDeleteAnnotation:
		uid := st.dash.Dashboard.UID
		id, _ := st.req.IntParam("annotation_id")
		if err := r.client.send(ctx, http.MethodDelete, "/api/annotations/"+strconv.FormatInt(id, 10), nil, nil); err != nil {
			return nil, fmt.Errorf("deleting the annotation: %w", err)
		}
		result := &pluginsdk.ToolResult{
			Target: "dashboard/" + uid, TargetKind: kindAnnotation,
			Summary: st.done,
			Before:  st.plan.Before,
		}
		if st.original != "" && len(st.original) <= maxAnnotationText {
			params := map[string]any{"dashboard_uid": uid, "text": st.original}
			if st.panelID != 0 {
				params["panel_id"] = st.panelID
			}
			result.Undo = &pluginsdk.ToolRequest{Tool: toolAnnotateDashboard, Params: params}
		}
		return result, nil
	}
	return nil, fmt.Errorf("%w: unknown tool %q", ErrBadRequest, st.req.Tool)
}
