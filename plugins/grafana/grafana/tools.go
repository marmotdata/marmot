package grafana

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The tools only read. They query metrics, logs and alerts through
// Grafana, the same system the plugin catalogues: a task diagnosing an
// alert reaches every data source Grafana already has, with the
// credentials, tenant headers and TLS settings Grafana keeps for it, and
// the runner holds one Grafana token rather than one per backend. They are
// risk 0, so the runner still has to name each in its policy, but they
// never need a plan, a precondition or an approval.

// ToolsConfig bounds what the tools may read, on top of what the token
// itself may query. It is the runner's own config, so a caller choosing
// a tool cannot widen it. Zero means the default for every number.
type ToolsConfig struct {
	Datasources    []string `json:"datasources,omitempty" description:"Data sources, by uid or name, the tools may query, \"grafana\" standing for Grafana's own Alertmanager. Empty allows every Prometheus, Loki and Alertmanager data source the token can query"`
	AlertSource    string   `json:"alert_source,omitempty" description:"Data source list_alerts reads when the task names none: an Alertmanager or Prometheus data source by uid or name, or \"grafana\" for Grafana-managed alerts" default:"grafana"`
	MaxRangeHours  int      `json:"max_range_hours,omitempty" description:"Longest time range one query may cover, from 1 to 168 hours" default:"24"`
	MaxSeries      int      `json:"max_series,omitempty" description:"Most series query_metrics returns, from 1 to 200" default:"20"`
	MaxPoints      int      `json:"max_points,omitempty" description:"Most points per series in a range query, from 10 to 11000. The step is raised to keep under it" default:"300"`
	MinStepSeconds int      `json:"min_step_seconds,omitempty" description:"Smallest step of a range query, from 1 to 3600 seconds" default:"15"`
	MaxLogLines    int      `json:"max_log_lines,omitempty" description:"Most log lines query_logs returns, from 1 to 500" default:"100"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" description:"How long one tool call may take, from 1 to 120 seconds" default:"30"`
	// Folders bounds the alerting tools. It is set with the pipeline, so a
	// caller choosing a tool cannot widen it.
	Folders []string `json:"folders,omitempty" description:"Folders, by uid or title, whose alert rules and dashboards get_alert_state, silence_alert, expire_silence, annotate_dashboard and delete_annotation may act on, General standing for dashboards at the root. Empty allows none"`
	// ReceiptKey keys annotation receipts when the pipeline signs in
	// without a service account token.
	ReceiptKey string `json:"receipt_key,omitempty" label:"Annotation receipt key" sensitive:"true" description:"Secret that keys the receipts annotate_dashboard returns, so delete_annotation removes only annotations the tools added. Needed only when the pipeline signs in without a service account token"`
}

// Ceilings are the manifest's static bounds, so its digest is too; the
// runner's tools config narrows them.
const (
	maxRangeHoursCeiling  = 168
	maxSeriesCeiling      = 200
	maxPointsCeiling      = 11000 // Prometheus refuses more per series.
	minStepCeiling        = 3600
	maxLogLinesCeiling    = 500
	timeoutCeiling        = 120
	maxAlertsCeiling      = 200
	maxLookbackMinutes    = 30 * 24 * 60
	maxRangeMinutes       = maxRangeHoursCeiling * 60
	defaultMaxRangeHours  = 24
	defaultMaxSeries      = 20
	defaultMaxPoints      = 300
	defaultMinStepSeconds = 15
	defaultMaxLogLines    = 100
	defaultTimeoutSeconds = 30
	defaultAlertLimit     = 50
	defaultLogSince       = 60
	// defaultPoints is how many points a range query aims for when the
	// task names no step: enough to see a shape, small enough to read.
	defaultPoints = 120
)

// grafanaAlertSource names Grafana's own Alertmanager, as Grafana's API
// itself does.
const grafanaAlertSource = "grafana"

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, ds := range c.Datasources {
		if !datasourceRefPattern.MatchString(ds) {
			return fmt.Errorf("tools.datasources: %q is not a data source uid or name", ds)
		}
	}
	for _, f := range c.Folders {
		if !datasourceRefPattern.MatchString(f) {
			return fmt.Errorf("tools.folders: %q is not a folder uid or title", f)
		}
	}
	if c.AlertSource != "" && !datasourceRefPattern.MatchString(c.AlertSource) {
		return fmt.Errorf("tools.alert_source: %q is not a data source uid or name", c.AlertSource)
	}
	bounds := []struct {
		name      string
		v, lo, hi int
	}{
		{"max_range_hours", c.MaxRangeHours, 1, maxRangeHoursCeiling},
		{"max_series", c.MaxSeries, 1, maxSeriesCeiling},
		{"max_points", c.MaxPoints, 10, maxPointsCeiling},
		{"min_step_seconds", c.MinStepSeconds, 1, minStepCeiling},
		{"max_log_lines", c.MaxLogLines, 1, maxLogLinesCeiling},
		{"timeout_seconds", c.TimeoutSeconds, 1, timeoutCeiling},
	}
	for _, b := range bounds {
		// Zero is unset, which takes the default.
		if b.v != 0 && (b.v < b.lo || b.v > b.hi) {
			return fmt.Errorf("tools.%s must be between %d and %d", b.name, b.lo, b.hi)
		}
	}
	return nil
}

// The nested tools section gets no defaults from the SDK, so zero means
// the default here.
func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func (c *ToolsConfig) maxRange() time.Duration {
	return time.Duration(orDefault(c.MaxRangeHours, defaultMaxRangeHours)) * time.Hour
}
func (c *ToolsConfig) maxSeries() int { return orDefault(c.MaxSeries, defaultMaxSeries) }
func (c *ToolsConfig) maxPoints() int { return orDefault(c.MaxPoints, defaultMaxPoints) }
func (c *ToolsConfig) minStep() time.Duration {
	return time.Duration(orDefault(c.MinStepSeconds, defaultMinStepSeconds)) * time.Second
}
func (c *ToolsConfig) maxLogLines() int { return orDefault(c.MaxLogLines, defaultMaxLogLines) }
func (c *ToolsConfig) timeout() time.Duration {
	return time.Duration(orDefault(c.TimeoutSeconds, defaultTimeoutSeconds)) * time.Second
}
func (c *ToolsConfig) alertSource() string {
	if c.AlertSource == "" {
		return grafanaAlertSource
	}
	return c.AlertSource
}

// allows reports whether the allowlist admits a data source. Either its
// uid or its name may be listed, since the README and provisioning files
// name data sources both ways.
func (c *ToolsConfig) allows(uid, name string) bool {
	return len(c.Datasources) == 0 || slices.Contains(c.Datasources, uid) || slices.Contains(c.Datasources, name)
}

// Target kinds, for policy to scope tools by what they read.
const (
	kindDatasource   pluginsdk.TargetKind = "grafana/datasource"
	kindAlertmanager pluginsdk.TargetKind = "grafana/alertmanager"
)

// Tool names.
const (
	toolQueryMetrics    = "query_metrics"
	toolQueryLogs       = "query_logs"
	toolListAlerts      = "list_alerts"
	toolListDatasources = "list_datasources"
)

// datasourceRefPattern admits Grafana uids and the names people give data
// sources. A reference is only ever compared with Grafana's own listing,
// never put into a URL, so it cannot smuggle a path.
const datasourceRefExpr = `[A-Za-z0-9][A-Za-z0-9 ._:()/+-]{0,189}`

var datasourceRefPattern = mustAnchored(datasourceRefExpr)

var (
	datasourceParam = func(kind string) pluginsdk.ToolParam {
		return pluginsdk.ToolParam{
			Name: "datasource", Description: "uid or name of the " + kind + " data source to query, as list_datasources returns it",
			Type: pluginsdk.ParamString, Required: true, MaxLength: 190, Pattern: datasourceRefExpr,
		}
	}
	endParam = pluginsdk.ToolParam{
		Name: "end_minutes_ago", Description: "End of the time range, in minutes before now. Defaults to now",
		Type: pluginsdk.ParamInt, Min: 0, Max: maxLookbackMinutes,
	}
	stepParam = pluginsdk.ToolParam{
		Name: "step_seconds", Description: "Step of a range query. Raised to tools.min_step_seconds, and as far as keeps each series under its point cap",
		Type: pluginsdk.ParamInt, Min: 1, Max: 86400,
	}
)

// ToolSpecs is the plugin's tool manifest: the metric, log and alert reads,
// then the alerting tools, which act only in tools.folders.
func ToolSpecs() []pluginsdk.ToolSpec {
	return append(readToolSpecs(), alertingToolSpecs()...)
}

// readToolSpecs are the reads of metrics, logs and alerts.
func readToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolListDatasources,
			Version:     1,
			Title:       "List data sources",
			Description: "Lists the Prometheus-compatible, Loki and Alertmanager data sources the tools may query, with each one's uid, name, type, whether it is Grafana's default and which tools read it, so a task can pick the data source for query_metrics, query_logs or list_alerts rather than guess. Names are chosen by Grafana's administrators, so the result is marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindDatasource},
			Params: []pluginsdk.ToolParam{
				{Name: "type", Description: "Only data sources of this type", Type: pluginsdk.ParamEnum, Enum: []string{"prometheus", "loki", "alertmanager"}},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolQueryMetrics,
			Version:     1,
			Title:       "Query metrics",
			Description: "Runs a PromQL query against a Prometheus-compatible data source (Prometheus, Mimir, Thanos) through Grafana: an instant query at the end time, or a range query when range_minutes is set. The settings under tools cap the range, step, series and points. Labels are written by whatever exports the metrics, so the result is marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindDatasource},
			Params: []pluginsdk.ToolParam{
				datasourceParam("Prometheus"),
				{Name: "query", Description: "PromQL expression", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength},
				{Name: "range_minutes", Description: "Length of a range query, ending at the end time. Unset or 0 runs an instant query", Type: pluginsdk.ParamInt, Min: 0, Max: maxRangeMinutes},
				endParam, stepParam,
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolQueryLogs,
			Version:     1,
			Title:       "Query logs",
			Description: "Runs a LogQL query against a Loki data source through Grafana and returns the newest matching lines, with credentials redacted and each line capped at 2 KiB, or the series of a metric query. Log text is written by the workloads, so it is marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindDatasource},
			Params: []pluginsdk.ToolParam{
				datasourceParam("Loki"),
				{Name: "query", Description: "LogQL expression, such as {namespace=\"payments\"} |= \"error\"", Type: pluginsdk.ParamString, Required: true, MaxLength: pluginsdk.MaxStringParamLength},
				{Name: "since_minutes", Description: "Length of the time range, ending at the end time. Defaults to 60", Type: pluginsdk.ParamInt, Min: 1, Max: maxRangeMinutes},
				endParam,
				{Name: "limit", Description: "Most lines to return, capped by the tools.max_log_lines setting, which is also the default", Type: pluginsdk.ParamInt, Min: 1, Max: maxLogLinesCeiling},
				stepParam,
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListAlerts,
			Version:     1,
			Title:       "List firing alerts",
			Description: "Returns the alerts firing now, with their labels and annotations, from Grafana's own Alertmanager, an Alertmanager data source, or a Prometheus-compatible data source's rules. Annotations are free text written by rule authors and templated from labels, so the result is marked untrusted.",
			Targets:     []pluginsdk.TargetKind{kindAlertmanager, kindDatasource},
			Params: []pluginsdk.ToolParam{
				{Name: "source", Description: "uid or name of an Alertmanager or Prometheus data source, or \"grafana\". Defaults to the tools.alert_source setting", Type: pluginsdk.ParamString, MaxLength: 190, Pattern: datasourceRefExpr},
				{Name: "label_name", Description: "Only alerts with this label, such as namespace", Type: pluginsdk.ParamString, MaxLength: 128, Pattern: `[a-zA-Z_][a-zA-Z0-9_]*`},
				{Name: "label_value", Description: "The value label_name must have; needs label_name", Type: pluginsdk.ParamString, MaxLength: 256},
				{Name: "include_silenced", Description: "Include silenced and inhibited alerts (Alertmanager sources)", Type: pluginsdk.ParamBool},
				{Name: "include_pending", Description: "Include alerts still pending (Prometheus sources)", Type: pluginsdk.ParamBool},
				{Name: "from_rules", Description: "Read Grafana's own alerts from its alert rules, which still know them right after a restart, when its Alertmanager lists none yet. Has no effect on data sources", Type: pluginsdk.ParamBool},
				{Name: "limit", Description: "Most alerts to return. Defaults to 50", Type: pluginsdk.ParamInt, Min: 1, Max: maxAlertsCeiling},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything. A read has nothing
// to plan, which Serve refuses before this is reached.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false)
	if err != nil {
		if spec.ReadOnly() {
			return nil, status.Error(codes.FailedPrecondition, err.Error())
		}
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	r, cancel, err := s.toolReader(ctx, rawConfig, req)
	if err != nil {
		return nil, err
	}
	defer cancel()
	st, err := r.lookWrite(r.ctx, req)
	if err != nil {
		return nil, r.fail(err)
	}
	return st.plan, nil
}

// toolReader is a reader for one tool call, with the call's timeout.
func (s *Source) toolReader(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*reader, context.CancelFunc, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, nil, status.Error(codes.InvalidArgument, fmt.Sprintf("validating config: %v", err))
	}
	r, err := s.newReader(ctx, config, req.Origin)
	if err != nil {
		return nil, nil, wireError(err)
	}
	callCtx, cancel := context.WithTimeout(ctx, config.Tools.timeout())
	r.ctx = callCtx
	return r, cancel, nil
}

// fail turns an error into a wire error, naming the timeout when the call
// ran out of time.
func (r *reader) fail(err error) error {
	if r.ctx.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("%w: the call took longer than tools.timeout_seconds (%s)", ErrTimeout, r.config.Tools.timeout())
	}
	return wireError(err)
}

// ExecuteTool runs a read, or a write after checking nothing changed since
// its plan.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	// Checked here as well as in Serve, so a test or a host calling the
	// Source directly gets the same refusals.
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	r, cancel, err := s.toolReader(ctx, rawConfig, req)
	if err != nil {
		return nil, err
	}
	defer cancel()
	ctx = r.ctx

	if !spec.ReadOnly() {
		st, err := r.lookWrite(ctx, req)
		if err != nil {
			return nil, r.fail(err)
		}
		if st.plan.Precondition != req.Precondition {
			return nil, wireError(ErrStale)
		}
		result, err := r.executeWrite(ctx, st, req.Origin)
		if err != nil {
			return nil, r.fail(err)
		}
		return result, nil
	}

	var result *pluginsdk.ToolResult
	switch req.Tool {
	case toolGetAlertState:
		result, err = r.getAlertState(ctx, req)
	case toolQueryMetrics:
		result, err = r.queryMetrics(ctx, req)
	case toolQueryLogs:
		result, err = r.queryLogs(ctx, req)
	case toolListAlerts:
		result, err = r.listAlerts(ctx, req)
	case toolListDatasources:
		result, err = r.listDatasources(ctx, req)
	default:
		err = fmt.Errorf("unknown tool %q", req.Tool)
	}
	if err != nil {
		return nil, r.fail(err)
	}
	return result, nil
}

// reader runs the tools against one Grafana.
type reader struct {
	client *client
	config *Config
	now    time.Time
	// ctx bounds one tool call by tools.timeout_seconds.
	ctx context.Context
}

func (s *Source) newReader(ctx context.Context, config *Config, origin string) (*reader, error) {
	if err := toolsHostAllowed(config.Host); err != nil {
		return nil, err
	}
	c, err := newConfigClient(ctx, config)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII
	// without spaces, so it cannot split the header.
	c.userAgent = fmt.Sprintf("marmot-plugin-grafana/tools (origin %s)", origin)
	c.http.Timeout = config.Tools.timeout()

	now := time.Now
	if s.now != nil {
		now = s.now
	}
	return &reader{client: c, config: config, now: now().UTC()}, nil
}

// toolsHostAllowed refuses to send the token over plain http to anything
// but this machine or a Kubernetes service, whose traffic stays inside
// the cluster. Discovery keeps accepting any host, as it always has; the
// tools carry logs back, so they hold to the stricter rule other plugins
// use.
func toolsHostAllowed(host string) error {
	u, err := url.Parse(host)
	if err != nil || u.Host == "" {
		return fmt.Errorf("host %q is not a URL", host)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("host %q must not carry credentials, a query or a fragment", host)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		name := strings.ToLower(u.Hostname())
		ip := net.ParseIP(name)
		if name == "localhost" || (ip != nil && ip.IsLoopback()) ||
			strings.HasSuffix(name, ".svc") || strings.HasSuffix(name, ".svc.cluster.local") {
			return nil
		}
		return fmt.Errorf("%w: host %q uses plain http, which the tools allow only for localhost and Kubernetes service names (*.svc, *.svc.cluster.local)", ErrOutOfScope, host)
	}
	return fmt.Errorf("host %q must use https", host)
}

// Errors a refusal is classified by, for wireError.
var (
	// ErrOutOfScope is a data source or host the runner's config does not
	// allow.
	ErrOutOfScope = errors.New("out of scope")
	// ErrNotFound is a data source Grafana does not list.
	ErrNotFound = errors.New("not found")
	// ErrBadRequest is a request the plugin's own limits refuse, such as
	// a range over tools.max_range_hours.
	ErrBadRequest = errors.New("bad request")
	// ErrTimeout is a call that ran past tools.timeout_seconds.
	ErrTimeout = errors.New("timed out")
)

// datasourceTypes are the data source types each tool queries.
var (
	metricTypes = []string{"prometheus"}
	logTypes    = []string{"loki"}
	alertTypes  = []string{"alertmanager", "prometheus"}
)

// maxListingBytes bounds the data source listing.
const maxListingBytes = 4 << 20

// resolve finds a data source by uid, then by name, in Grafana's listing,
// and checks its type and the allowlist. Matching against the listing,
// rather than building a path from the reference, means the uid that
// reaches a URL is always one Grafana itself returned.
func (r *reader) resolve(ctx context.Context, ref string, types []string) (*datasource, error) {
	var list []datasource
	if _, err := r.client.getLimited(ctx, "/api/datasources", nil, maxListingBytes, &list); err != nil {
		return nil, fmt.Errorf("listing data sources to find %q (the token needs to list them): %w", ref, err)
	}
	i := slices.IndexFunc(list, func(d datasource) bool { return d.UID == ref })
	if i < 0 {
		i = slices.IndexFunc(list, func(d datasource) bool { return d.Name == ref })
	}
	if i < 0 {
		return nil, fmt.Errorf("data source %q: %w; list_datasources lists the ones the tools may query", ref, ErrNotFound)
	}
	ds := list[i]
	if !slices.Contains(types, ds.Type) {
		return nil, fmt.Errorf("data source %q is of type %s, and this tool reads %s: %w", ref, ds.Type, strings.Join(types, " or "), ErrBadRequest)
	}
	if !r.config.Tools.allows(ds.UID, ds.Name) {
		return nil, fmt.Errorf("data source %q is %w: allow it in tools.datasources", ref, ErrOutOfScope)
	}
	return &ds, nil
}

// listedDatasource is one data source list_datasources returns.
type listedDatasource struct {
	UID       string   `json:"uid"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	IsDefault bool     `json:"is_default"`
	Tools     []string `json:"tools"`
}

type datasourceListing struct {
	Datasources []listedDatasource `json:"datasources"`
	// AlertSource is what list_alerts reads when the task names no source.
	AlertSource string `json:"alert_source"`
}

// listDatasources lists the data sources the tools can query: of a type
// some tool reads and admitted by tools.datasources.
func (r *reader) listDatasources(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var list []datasource
	if _, err := r.client.getLimited(ctx, "/api/datasources", nil, maxListingBytes, &list); err != nil {
		return nil, fmt.Errorf("listing data sources (the token needs to list them): %w", err)
	}
	only := req.StringParam("type")
	out := datasourceListing{Datasources: []listedDatasource{}, AlertSource: r.config.Tools.alertSource()}
	for _, ds := range list {
		if (only != "" && ds.Type != only) || !r.config.Tools.allows(ds.UID, ds.Name) {
			continue
		}
		var tools []string
		if slices.Contains(metricTypes, ds.Type) {
			tools = append(tools, toolQueryMetrics)
		}
		if slices.Contains(logTypes, ds.Type) {
			tools = append(tools, toolQueryLogs)
		}
		if slices.Contains(alertTypes, ds.Type) {
			tools = append(tools, toolListAlerts)
		}
		if len(tools) == 0 {
			continue
		}
		out.Datasources = append(out.Datasources, listedDatasource{
			UID: stripControl(ds.UID), Name: stripControl(ds.Name), Type: stripControl(ds.Type), IsDefault: ds.IsDefault, Tools: tools,
		})
	}
	slices.SortStableFunc(out.Datasources, func(a, b listedDatasource) int {
		if a.IsDefault != b.IsDefault {
			if a.IsDefault {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return readResult("datasources", kindDatasource, fmt.Sprintf("%d data sources the tools may query", len(out.Datasources)), out, nil)
}

// proxyPath is a path on the data source, reached through Grafana's data
// source proxy, which adds the credentials and headers (a Mimir or Loki
// tenant's X-Scope-OrgID among them) configured on the data source.
// Grafana refuses everything but GET to Prometheus and Loki through it
// unless a plugin route allows more, and the tools only ever GET.
func proxyPath(uid, path string) string {
	return "/api/datasources/proxy/uid/" + url.PathEscape(uid) + path
}

// resultRef names the data source a result came from.
type resultRef struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
	Type string `json:"type"`
}

func refOf(ds *datasource) resultRef {
	return resultRef{UID: ds.UID, Name: ds.Name, Type: ds.Type}
}

// readResult wraps a read's output. Every read is untrusted: label
// values, log lines and annotations are all written by someone other
// than the runner.
func readResult(target string, kind pluginsdk.TargetKind, summary string, out any, warnings []string) (*pluginsdk.ToolResult, error) {
	data, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	if len(data) > pluginsdk.MaxReadOutputBytes {
		// The per-tool budgets keep well under this; reaching it means
		// one of them is wrong, and the SDK would refuse it anyway.
		return nil, fmt.Errorf("%w: the result is %d bytes, over the %d a read may return; narrow the query", ErrBadRequest, len(data), pluginsdk.MaxReadOutputBytes)
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true, Warnings: warnings}, nil
}

// maxErrorText caps an upstream error message passed back to the host.
// Prometheus and Loki echo parts of the query in theirs.
const maxErrorText = 512

// wireError gives a refusal the gRPC code that says what to do about it,
// so Marmot can tell a bad query from a refused token from a fault
// without parsing messages.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	msg := capText(stripControl(err.Error()), maxErrorText)
	var apiErr *apiError
	switch {
	case errors.Is(err, ErrStale):
		return status.Error(codes.FailedPrecondition, msg)
	case errors.Is(err, ErrOutOfScope), errors.Is(err, ErrNotOurs):
		return status.Error(codes.PermissionDenied, msg)
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, msg)
	case errors.Is(err, ErrBadRequest), errors.Is(err, errTooLarge):
		return status.Error(codes.InvalidArgument, msg)
	case errors.Is(err, ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, msg)
	case errors.As(err, &apiErr):
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return status.Error(codes.PermissionDenied, msg)
		case http.StatusNotFound:
			return status.Error(codes.NotFound, msg)
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return status.Error(codes.InvalidArgument, msg)
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return status.Error(codes.Unavailable, msg)
		}
	}
	return status.Error(codes.Unknown, msg)
}
