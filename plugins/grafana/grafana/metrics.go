package grafana

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxQueryBytes bounds what is read of one query's response. A query
	// matching far more than the caps let through fails here instead of
	// being decoded only to be cut.
	maxQueryBytes = 16 << 20
	// seriesBudget bounds the encoded series a read returns, well under
	// the SDK's cap on a read, so the JSON around them always fits.
	seriesBudget = 192 << 10
	// maxLabelValue caps each label value returned.
	maxLabelValue = 256
)

func mustAnchored(expr string) *regexp.Regexp {
	return regexp.MustCompile(`^(?:` + expr + `)$`)
}

// queryWindow is the time range a query covers, and its step.
type queryWindow struct {
	start, end time.Time
	step       time.Duration
}

// window works out a query's time range from its parameters, refusing a
// range over tools.max_range_hours. sinceParam names the range parameter
// and def is its default; zero means an instant query.
func (r *reader) window(req pluginsdk.ToolRequest, sinceParam string, def int64) (queryWindow, []string, error) {
	ago, _ := req.IntParam("end_minutes_ago")
	end := r.now.Add(-time.Duration(ago) * time.Minute)
	minutes, ok := req.IntParam(sinceParam)
	if !ok {
		minutes = def
	}
	span := time.Duration(minutes) * time.Minute
	if span > r.config.Tools.maxRange() {
		return queryWindow{}, nil, fmt.Errorf("%w: %s %d is over tools.max_range_hours (%s)", ErrBadRequest, sinceParam, minutes, r.config.Tools.maxRange())
	}
	tr := queryWindow{start: end.Add(-span), end: end}
	if span == 0 {
		return tr, nil, nil
	}

	// The step is the largest of what was asked (or what gives a readable
	// number of points), the runner's floor, and what keeps each series
	// under its point cap.
	var warnings []string
	step := span / defaultPoints
	if s, ok := req.IntParam("step_seconds"); ok {
		step = time.Duration(s) * time.Second
	}
	if floor := r.config.Tools.minStep(); step < floor {
		if _, asked := req.IntParam("step_seconds"); asked {
			warnings = append(warnings, fmt.Sprintf("step raised to %s, the least tools.min_step_seconds allows", floor))
		}
		step = floor
	}
	// A range query returns both ends, so span/step+1 points.
	maxPoints := int64(r.config.Tools.maxPoints())
	spanSecs := int64(span / time.Second)
	if fit := time.Duration((spanSecs+maxPoints-2)/(maxPoints-1)) * time.Second; step < fit {
		warnings = append(warnings, fmt.Sprintf("step raised to %s to keep each series under %d points", fit, maxPoints))
		step = fit
	}
	// Whole seconds, so what is reported is exactly what was asked for.
	tr.step = max(step.Truncate(time.Second), time.Second)
	return tr, warnings, nil
}

// promResponse is the envelope of Prometheus' and Loki's query APIs.
type promResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	} `json:"data"`
	Error    string   `json:"error"`
	Warnings []string `json:"warnings"`
	Infos    []string `json:"infos"`
}

// series is one returned time series. Values are [unix seconds, "value"]
// pairs exactly as Prometheus writes them, so no precision is lost.
type series struct {
	Labels map[string]string `json:"labels"`
	Values []json.RawMessage `json:"values"`
}

type metricsResult struct {
	Datasource  resultRef `json:"datasource"`
	Query       string    `json:"query"`
	ResultType  string    `json:"result_type"`
	Start       string    `json:"start,omitempty"`
	End         string    `json:"end"`
	StepSeconds int64     `json:"step_seconds,omitempty"`
	Series      []series  `json:"series"`
	// Scalar holds a scalar or string result, which has no series.
	Scalar json.RawMessage `json:"scalar,omitempty"`
	// SeriesTotal is how many series matched, before the caps.
	SeriesTotal int `json:"series_total"`
	// Truncated says series were dropped to keep under tools.max_series or
	// the size of a read.
	Truncated bool `json:"truncated"`
	Untrusted bool `json:"untrusted"`
}

func (r *reader) queryMetrics(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ds, err := r.resolve(ctx, req.StringParam("datasource"), metricTypes)
	if err != nil {
		return nil, err
	}
	tr, warnings, err := r.window(req, "range_minutes", 0)
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	query.Set("query", req.StringParam("query"))
	// Prometheus stops evaluating at its own timeout too, so an expensive
	// query does not keep running after the plugin has given up on it.
	query.Set("timeout", strconv.Itoa(int(r.config.Tools.timeout().Seconds()))+"s")
	path := "/api/v1/query"
	if tr.step == 0 {
		query.Set("time", formatUnix(tr.end))
	} else {
		path = "/api/v1/query_range"
		query.Set("start", formatUnix(tr.start))
		query.Set("end", formatUnix(tr.end))
		query.Set("step", strconv.FormatFloat(tr.step.Seconds(), 'f', -1, 64))
	}

	var resp promResponse
	if _, err := r.client.getLimited(ctx, proxyPath(ds.UID, path), query, maxQueryBytes, &resp); err != nil {
		return nil, fmt.Errorf("querying %s: %w", ds.Name, err)
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("%w: querying %s: %s", ErrBadRequest, ds.Name, resp.Error)
	}

	out := &metricsResult{
		Datasource: refOf(ds), Query: req.StringParam("query"), ResultType: resp.Data.ResultType,
		End: tr.end.Format(time.RFC3339), Series: []series{}, Untrusted: true,
	}
	if tr.step > 0 {
		out.Start, out.StepSeconds = tr.start.Format(time.RFC3339), int64(tr.step.Seconds())
	}
	if err := r.fillSeries(out, resp.Data.ResultType, resp.Data.Result); err != nil {
		return nil, fmt.Errorf("decoding the result from %s: %w", ds.Name, err)
	}
	warnings = append(warnings, upstreamNotes(resp)...)

	summary := fmt.Sprintf("%d of %d series from %s", len(out.Series), out.SeriesTotal, ds.Name)
	return readResult("datasource/"+ds.UID, kindDatasource, summary, out, warnings)
}

// fillSeries decodes a vector, matrix, scalar or string result into out,
// keeping at most tools.max_series series and seriesBudget bytes of them.
func (r *reader) fillSeries(out *metricsResult, resultType string, raw json.RawMessage) error {
	switch resultType {
	case "scalar", "string":
		out.Scalar = raw
		return nil
	case "vector", "matrix":
	default:
		return fmt.Errorf("unexpected result type %q", resultType)
	}

	var items []struct {
		Metric map[string]string `json:"metric"`
		Value  json.RawMessage   `json:"value"`
		Values []json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	all := make([]series, 0, len(items))
	for _, it := range items {
		s := series{Labels: cleanLabels(it.Metric), Values: it.Values}
		if it.Value != nil {
			s.Values = []json.RawMessage{it.Value}
		}
		all = append(all, s)
	}
	out.SeriesTotal = len(all)
	out.Series, out.Truncated = capSeries(all, r.config.Tools.maxSeries())
	return nil
}

// capSeries keeps the first n series in label order, so the same query
// returns the same series, and stops at seriesBudget bytes.
func capSeries(all []series, n int) ([]series, bool) {
	sort.SliceStable(all, func(i, j int) bool { return labelKey(all[i].Labels) < labelKey(all[j].Labels) })
	kept := make([]series, 0, min(len(all), n))
	size := 0
	for _, s := range all {
		if len(kept) == n {
			return kept, true
		}
		b, _ := json.Marshal(s)
		if size += len(b); size > seriesBudget {
			return kept, true
		}
		kept = append(kept, s)
	}
	return kept, false
}

// cleanLabels caps label values and strips control characters from
// names and values, which anything exporting metrics can set.
func cleanLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[capText(stripControl(k), maxLabelValue)] = capText(stripControl(v), maxLabelValue)
	}
	return out
}

func labelKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + labels[k] + ",")
	}
	return b.String()
}

// upstreamNotes passes on Prometheus' and Loki's own warnings, such as a
// query hitting a limit, capped like any other upstream text.
func upstreamNotes(resp promResponse) []string {
	var notes []string
	for _, w := range append(resp.Warnings, resp.Infos...) {
		if len(notes) == 5 {
			break
		}
		notes = append(notes, "from the data source: "+capText(stripControl(w), maxErrorText))
	}
	return notes
}

func formatUnix(t time.Time) string {
	return strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', -1, 64)
}
