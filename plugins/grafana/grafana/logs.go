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
	// maxLogLine caps each log line after redaction, in bytes, as the
	// kubernetes plugin's pod_logs does.
	maxLogLine = 2 << 10
	// maxLogScan is how much of one line is redacted before the rest is
	// discarded, so a secret that straddles the 2 KiB cut is still seen
	// whole by the redactor.
	maxLogScan = 8 << 10
	// maxLogBytes bounds the lines query_logs returns, well under the
	// SDK's cap on a read, so the labels and JSON around them always fit.
	maxLogBytes = 128 << 10
	// maxStreams bounds the distinct label sets the returned lines carry.
	maxStreams = 100
)

// logLine is one returned line. Stream indexes the result's streams, so
// a label set is written once however many lines share it.
type logLine struct {
	Time   string `json:"time"`
	Stream int    `json:"stream"`
	Line   string `json:"line"`
}

type logsResult struct {
	Datasource resultRef `json:"datasource"`
	Query      string    `json:"query"`
	Start      string    `json:"start"`
	End        string    `json:"end"`
	// Lines are newest first, across every stream.
	Lines   []logLine           `json:"lines"`
	Streams []map[string]string `json:"streams"`
	// Series holds the result of a metric query, such as rate(...), which
	// has no lines.
	Series      []series `json:"series,omitempty"`
	StepSeconds int64    `json:"step_seconds,omitempty"`
	SeriesTotal int      `json:"series_total,omitempty"`
	// Redacted says at least one line had something that looked like a
	// credential replaced.
	Redacted bool `json:"redacted"`
	// Truncated says lines were cut at 2 KiB, or lines or series dropped
	// to keep under the caps.
	Truncated bool `json:"truncated"`
	Untrusted bool `json:"untrusted"`
}

func (r *reader) queryLogs(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	ds, err := r.resolve(ctx, req.StringParam("datasource"), logTypes)
	if err != nil {
		return nil, err
	}
	tr, warnings, err := r.window(req, "since_minutes", defaultLogSince)
	if err != nil {
		return nil, err
	}
	limit := int64(r.config.Tools.maxLogLines())
	if n, ok := req.IntParam("limit"); ok && n < limit {
		limit = n
	}

	query := url.Values{}
	query.Set("query", req.StringParam("query"))
	query.Set("start", strconv.FormatInt(tr.start.UnixNano(), 10))
	query.Set("end", strconv.FormatInt(tr.end.UnixNano(), 10))
	query.Set("limit", strconv.FormatInt(limit, 10))
	query.Set("direction", "backward")
	// Only a metric query uses the step; a log query ignores it.
	query.Set("step", strconv.FormatFloat(tr.step.Seconds(), 'f', -1, 64))

	var resp promResponse
	path := proxyPath(ds.UID, "/loki/api/v1/query_range")
	if _, err := r.client.getLimited(ctx, path, query, maxQueryBytes, &resp); err != nil {
		return nil, fmt.Errorf("querying %s: %w", ds.Name, err)
	}
	if resp.Status != "success" {
		return nil, fmt.Errorf("%w: querying %s: %s", ErrBadRequest, ds.Name, resp.Error)
	}

	out := &logsResult{
		Datasource: refOf(ds), Query: req.StringParam("query"),
		Start: tr.start.Format(time.RFC3339), End: tr.end.Format(time.RFC3339),
		Lines: []logLine{}, Streams: []map[string]string{}, Untrusted: true,
	}
	switch resp.Data.ResultType {
	case "streams":
		if err := fillLines(out, resp.Data.Result, int(limit)); err != nil {
			return nil, fmt.Errorf("decoding the result from %s: %w", ds.Name, err)
		}
	default:
		// A metric query: the same shapes, and caps, as query_metrics.
		m := &metricsResult{}
		if err := r.fillSeries(m, resp.Data.ResultType, resp.Data.Result); err != nil {
			return nil, fmt.Errorf("decoding the result from %s: %w", ds.Name, err)
		}
		out.Series, out.SeriesTotal, out.Truncated = m.Series, m.SeriesTotal, m.Truncated
		out.StepSeconds = int64(tr.step.Seconds())
	}
	warnings = append(warnings, upstreamNotes(resp)...)

	summary := fmt.Sprintf("%d lines from %s", len(out.Lines), ds.Name)
	if out.Series != nil {
		summary = fmt.Sprintf("%d of %d series from %s", len(out.Series), out.SeriesTotal, ds.Name)
	}
	return readResult("datasource/"+ds.UID, kindDatasource, summary, out, warnings)
}

// fillLines redacts every stream's lines oldest first (the redactor keeps
// PEM state across a stream's lines), then keeps the newest limit lines
// across streams that fit in maxLogBytes.
func fillLines(out *logsResult, raw json.RawMessage, limit int) error {
	var streams []struct {
		Stream map[string]string `json:"stream"`
		// Each value is [nanoseconds, line] and, with structured
		// metadata, a third element this read leaves out.
		Values [][]json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(raw, &streams); err != nil {
		return err
	}

	type entry struct {
		ns     int64
		stream int
		line   string
	}
	var entries []entry
	for i, st := range streams {
		parsed := make([]entry, 0, len(st.Values))
		for _, v := range st.Values {
			if len(v) < 2 {
				continue
			}
			var tsText, line string
			if json.Unmarshal(v[0], &tsText) != nil || json.Unmarshal(v[1], &line) != nil {
				continue
			}
			ns, err := strconv.ParseInt(tsText, 10, 64)
			if err != nil {
				continue
			}
			parsed = append(parsed, entry{ns: ns, stream: i, line: line})
		}
		sort.SliceStable(parsed, func(a, b int) bool { return parsed[a].ns < parsed[b].ns })
		var red redactor
		for j := range parsed {
			line := parsed[j].line
			if len(line) > maxLogScan {
				line, out.Truncated = capText(line, maxLogScan), true
			}
			clean, changed := red.line(line)
			out.Redacted = out.Redacted || changed
			clean = stripControl(clean)
			if len(clean) > maxLogLine {
				clean, out.Truncated = capText(clean, maxLogLine), true
			}
			parsed[j].line = clean
		}
		entries = append(entries, parsed...)
	}

	// Newest first, as a person scrolling back from the alert reads them.
	sort.SliceStable(entries, func(a, b int) bool { return entries[a].ns > entries[b].ns })

	// Streams are renumbered in the order the kept lines first use them,
	// so only label sets that some returned line carries are written.
	index := map[int]int{}
	total := 0
	for _, e := range entries {
		if len(out.Lines) == limit {
			out.Truncated = true
			break
		}
		idx, seen := index[e.stream]
		size := len(e.line) + 64 // the line, plus its time and the JSON around it
		var labels map[string]string
		if !seen {
			if len(out.Streams) == maxStreams {
				out.Truncated = true
				continue
			}
			labels = cleanLabels(streams[e.stream].Stream)
			encoded, _ := json.Marshal(labels)
			size += len(encoded)
		}
		if total+size > maxLogBytes {
			out.Truncated = true
			break
		}
		total += size
		if !seen {
			idx = len(out.Streams)
			index[e.stream] = idx
			out.Streams = append(out.Streams, labels)
		}
		out.Lines = append(out.Lines, logLine{
			Time: time.Unix(0, e.ns).UTC().Format(time.RFC3339Nano), Stream: idx, Line: e.line,
		})
	}
	return nil
}
