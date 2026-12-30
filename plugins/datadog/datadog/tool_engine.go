package datadog

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// footerPrefix starts the line the plugin appends to every downtime message and event it writes, naming what asked for it. The unmute and cancel tools refuse downtimes without it.
	footerPrefix = "\n\n[Set by Marmot, "
	// endLayout is how a downtime's end is sent: Datadog asks for a UTC offset of zero.
	endLayout        = "2006-01-02T15:04:05+00:00"
	defaultHours     = 24
	defaultListLimit = 25
	// maxGroups, maxMessage and maxEventMessage bound the reads well inside pluginsdk.MaxReadOutputBytes.
	maxGroups       = 100
	maxMessage      = 4096
	maxEventMessage = 1024
	maxEventTags    = 20
)

// engine plans and executes the plugin's tools.
type engine struct {
	src    *Source
	c      *client
	config *Config
	origin string
	now    func() time.Time
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-datadog/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{src: s, c: c, config: config, origin: origin, now: s.clock}, nil
}

func (e *engine) footer() string {
	return footerPrefix + e.origin + "]"
}

// ownText returns a message without the plugin's footer, and whether the message carries the footer at all.
func ownText(message string) (string, bool) {
	i := strings.LastIndex(message, footerPrefix)
	if i < 0 || !strings.HasSuffix(message, "]") {
		return "", false
	}
	if _, err := pluginsdk.ParseOrigin(strings.TrimSuffix(message[i+len(footerPrefix):], "]")); err != nil {
		return "", false
	}
	return message[:i], true
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target:       p.target,
		TargetKind:   p.kind,
		Summary:      p.summary,
		Before:       before,
		After:        after,
		Precondition: p.precondition,
		Warnings:     p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. Datadog has no conditional writes, so the check is a fresh read just before the write.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return e.read(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target:     p.target,
		TargetKind: p.kind,
		Summary:    p.summary,
		Before:     before,
		After:      after,
		Undo:       undo,
		Warnings:   p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolMuteMonitor:
		return e.muteMonitor(ctx, req)
	case toolUnmuteMonitor:
		return e.cancelDowntime(ctx, req, true)
	case toolScheduleDowntime:
		return e.scheduleDowntime(ctx, req)
	case toolCancelDowntime:
		return e.cancelDowntime(ctx, req, false)
	case toolPostServiceEvent:
		return e.postEvent(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *engine) monitor(ctx context.Context, id int64, query url.Values) (*monitorDetail, error) {
	var m monitorDetail
	if err := e.c.get(ctx, "/api/v1/monitor/"+strconv.FormatInt(id, 10), query, &m); err != nil {
		return nil, err
	}
	if m.ID == 0 {
		return nil, fmt.Errorf("Datadog returned no monitor %d", id)
	}
	return &m, nil
}

// scopedService returns the first service the monitor's tags name that tools may change, or refuses the monitor.
func (e *engine) scopedService(m *monitorDetail) (string, error) {
	services := serviceTags(m.Tags)
	for _, s := range services {
		if e.config.Tools.writable(s) {
			return s, nil
		}
	}
	if len(services) == 0 {
		return "", fmt.Errorf("monitor %d has no service tag, so it is %w", m.ID, ErrOutOfScope)
	}
	return "", fmt.Errorf("monitor %d is tagged with service %s, which is %w: allow it in tools.services", m.ID, strings.Join(services, ", "), ErrOutOfScope)
}

func digest(ids []string) string {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:8])
}

func (e *engine) muteMonitor(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id, _ := req.IntParam("monitor_id")
	minutes, _ := req.IntParam("minutes")
	reason := req.StringParam("reason")
	m, err := e.monitor(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	service, err := e.scopedService(m)
	if err != nil {
		return nil, err
	}
	var matches struct {
		Data []struct {
			ID *string `json:"id"`
		} `json:"data"`
	}
	if err := e.c.get(ctx, "/api/v2/monitor/"+strconv.FormatInt(id, 10)+"/downtime_matches", url.Values{"page[limit]": {"100"}, "page[offset]": {"0"}}, &matches); err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range matches.Data {
		if d.ID != nil {
			ids = append(ids, *d.ID)
		}
	}
	p := &prepared{
		target:       "monitor/" + strconv.FormatInt(id, 10),
		kind:         kindMonitor,
		summary:      fmt.Sprintf("Mute monitor %d (%s) of service %s for %d minutes from when this runs", id, oneLine(m.Name), service, minutes),
		before:       map[string]any{"downtimes": len(ids)},
		after:        map[string]any{"muted_minutes": minutes},
		precondition: "monitor:" + m.Modified + ";downtimes:" + digest(ids),
		warnings:     []string{"While the mute lasts, this monitor notifies nobody."},
	}
	if len(ids) > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf("The monitor is already covered by %d downtime(s).", len(ids)))
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		d, err := e.createDowntime(ctx, map[string]any{"monitor_id": id}, minutes, reason)
		if err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolUnmuteMonitor, Params: map[string]any{"downtime_id": d.ID}}
		return map[string]string{"downtime_id": d.ID, "end": d.Attributes.Schedule.End}, undo, nil
	}
	return p, nil
}

type downtime struct {
	ID         string `json:"id"`
	Attributes struct {
		Message           *string `json:"message"`
		Modified          string  `json:"modified"`
		Scope             string  `json:"scope"`
		Status            string  `json:"status"`
		MonitorIdentifier struct {
			MonitorID   int64    `json:"monitor_id"`
			MonitorTags []string `json:"monitor_tags"`
		} `json:"monitor_identifier"`
		Schedule struct {
			Start string `json:"start"`
			End   string `json:"end"`
		} `json:"schedule"`
	} `json:"attributes"`
}

func (d *downtime) message() string {
	if d.Attributes.Message == nil {
		return ""
	}
	return *d.Attributes.Message
}

// createDowntime starts a one-time downtime now, over everything the identifier picks, ending after minutes.
func (e *engine) createDowntime(ctx context.Context, identifier map[string]any, minutes int64, reason string) (*downtime, error) {
	end := e.now().UTC().Truncate(time.Second).Add(time.Duration(minutes) * time.Minute)
	body := map[string]any{"data": map[string]any{
		"type": "downtime",
		"attributes": map[string]any{
			"scope":              "*",
			"monitor_identifier": identifier,
			"schedule":           map[string]any{"end": end.Format(endLayout)},
			"message":            reason + e.footer(),
		},
	}}
	var out struct {
		Data downtime `json:"data"`
	}
	if err := e.c.write(ctx, http.MethodPost, "/api/v2/downtime", body, &out); err != nil {
		return nil, err
	}
	if out.Data.ID == "" {
		return nil, fmt.Errorf("Datadog created a downtime but returned no ID")
	}
	return &out.Data, nil
}

func serviceTagOf(d *downtime) (string, bool) {
	tags := d.Attributes.MonitorIdentifier.MonitorTags
	if len(tags) != 1 {
		return "", false
	}
	name, ok := strings.CutPrefix(tags[0], "service:")
	return name, ok && name != ""
}

func (e *engine) scheduleDowntime(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	service := req.StringParam("service")
	minutes, _ := req.IntParam("minutes")
	reason := req.StringParam("reason")
	if !e.config.Tools.writable(service) {
		return nil, fmt.Errorf("service %s is %w: allow it in tools.services", service, ErrOutOfScope)
	}
	var ids []string
	err := e.src.readAll(ctx, e.c, "/api/v2/downtime", url.Values{"current_only": {"true"}}, paging{sizeKey: "page[limit]", posKey: "page[offset]"}, func(raw json.RawMessage) (int, error) {
		var page struct {
			Data []downtime `json:"data"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding downtimes: %w", err)
		}
		for i := range page.Data {
			if s, ok := serviceTagOf(&page.Data[i]); ok && s == service {
				ids = append(ids, page.Data[i].ID)
			}
		}
		return len(page.Data), nil
	})
	if err != nil {
		return nil, err
	}
	p := &prepared{
		target:       "service/" + service,
		kind:         kindService,
		summary:      fmt.Sprintf("Schedule a downtime over every monitor tagged service:%s for %d minutes from when this runs", service, minutes),
		before:       map[string]any{"service_downtimes": ids},
		after:        map[string]any{"downtime_minutes": minutes},
		precondition: "service-downtimes:" + digest(ids),
		warnings:     []string{"While the downtime lasts, no monitor tagged with this service notifies anyone."},
	}
	if len(ids) > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf("The service already has %d current downtime(s).", len(ids)))
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		d, err := e.createDowntime(ctx, map[string]any{"monitor_tags": []string{"service:" + service}}, minutes, reason)
		if err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolCancelDowntime, Params: map[string]any{"downtime_id": d.ID}}
		return map[string]string{"downtime_id": d.ID, "end": d.Attributes.Schedule.End}, undo, nil
	}
	return p, nil
}

// cancelDowntime cancels a downtime the plugin created: on one monitor for unmute_monitor, over one service's monitors for cancel_service_downtime. Only its own downtimes, which always have an end within the tools' bound, so the undo can set back exactly what this takes away.
func (e *engine) cancelDowntime(ctx context.Context, req pluginsdk.ToolRequest, onMonitor bool) (*prepared, error) {
	id := req.StringParam("downtime_id")
	var out struct {
		Data downtime `json:"data"`
	}
	if err := e.c.get(ctx, "/api/v2/downtime/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	d := &out.Data
	if d.ID == "" {
		return nil, fmt.Errorf("Datadog returned no downtime %s", id)
	}
	reason, ours := ownText(d.message())
	if !ours {
		return nil, fmt.Errorf("downtime %s is %w", id, ErrNotOurs)
	}
	if d.Attributes.Status != "active" && d.Attributes.Status != "scheduled" {
		return nil, fmt.Errorf("downtime %s is %s: %w", id, d.Attributes.Status, ErrState)
	}
	end, err := time.Parse(time.RFC3339, d.Attributes.Schedule.End)
	if err != nil {
		return nil, fmt.Errorf("downtime %s has no end Datadog sent as RFC 3339: %w", id, ErrState)
	}

	var (
		p       *prepared
		service string
		undo    func(minutes int64, reason string) *pluginsdk.ToolRequest
	)
	if onMonitor {
		monitorID := d.Attributes.MonitorIdentifier.MonitorID
		if monitorID == 0 {
			return nil, fmt.Errorf("downtime %s is not on one monitor; cancel it with %s: %w", id, toolCancelDowntime, ErrState)
		}
		m, err := e.monitor(ctx, monitorID, nil)
		if err != nil {
			return nil, err
		}
		if service, err = e.scopedService(m); err != nil {
			return nil, err
		}
		p = &prepared{
			target:   "downtime/" + d.ID,
			kind:     kindDowntime,
			summary:  fmt.Sprintf("Unmute monitor %d of service %s now instead of at %s", monitorID, service, d.Attributes.Schedule.End),
			warnings: []string{"Once unmuted, the monitor notifies again."},
		}
		undo = func(minutes int64, reason string) *pluginsdk.ToolRequest {
			return &pluginsdk.ToolRequest{Tool: toolMuteMonitor, Params: map[string]any{"monitor_id": monitorID, "minutes": minutes, "reason": reason}}
		}
	} else {
		var ok bool
		if service, ok = serviceTagOf(d); !ok {
			return nil, fmt.Errorf("downtime %s is not over one service's monitors; unmute it with %s: %w", id, toolUnmuteMonitor, ErrState)
		}
		if !e.config.Tools.writable(service) {
			return nil, fmt.Errorf("downtime %s covers service %s, which is %w: allow it in tools.services", id, service, ErrOutOfScope)
		}
		p = &prepared{
			target:   "downtime/" + d.ID,
			kind:     kindDowntime,
			summary:  fmt.Sprintf("Cancel the downtime over service %s now instead of at %s", service, d.Attributes.Schedule.End),
			warnings: []string{"Once cancelled, the service's monitors notify again."},
		}
		undo = func(minutes int64, reason string) *pluginsdk.ToolRequest {
			return &pluginsdk.ToolRequest{Tool: toolScheduleDowntime, Params: map[string]any{"service": service, "minutes": minutes, "reason": reason}}
		}
	}
	p.before = map[string]string{"status": d.Attributes.Status, "end": d.Attributes.Schedule.End}
	p.after = map[string]string{"status": "canceled"}
	p.precondition = "downtime:" + d.ID + ":" + d.Attributes.Status + ":" + d.Attributes.Modified
	reason = capText(oneLine(strings.ReplaceAll(reason, "@", "")), maxReason)
	if reason == "" {
		reason = "Restored by Marmot"
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, "/api/v2/downtime/"+url.PathEscape(d.ID), nil, nil); err != nil {
			return nil, nil, err
		}
		left := int64(math.Ceil(end.Sub(e.now()).Minutes()))
		left = min(max(left, minMuteMinutes), maxMuteMinutes)
		return map[string]string{"status": "canceled"}, undo(left, reason), nil
	}
	return p, nil
}

func (e *engine) postEvent(_ context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	service := req.StringParam("service")
	if !e.config.Tools.writable(service) {
		return nil, fmt.Errorf("service %s is %w: allow it in tools.services", service, ErrOutOfScope)
	}
	title := req.StringParam("title")
	text := req.StringParam("text") + e.footer()
	alertType := cmp.Or(req.StringParam("alert_type"), "info")
	sum := sha256.Sum256([]byte(title + "\x00" + text + "\x00" + alertType))
	p := &prepared{
		target:  "service/" + service,
		kind:    kindService,
		summary: fmt.Sprintf("Post a %s event %q for service %s", alertType, title, service),
		after:   map[string]any{"title": title, "text": text, "alert_type": alertType, "tags": []string{"service:" + service}},
		// Nothing is read to post an event, so the precondition binds the execution to exactly the event that was planned.
		precondition: "event:" + service + ":" + hex.EncodeToString(sum[:8]),
		warnings:     []string{"Datadog cannot delete an event once it is posted."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"title": title, "text": text, "alert_type": alertType, "tags": []string{"service:" + service}}
		var out struct {
			Status string `json:"status"`
			Event  struct {
				IDStr string `json:"id_str"`
				URL   string `json:"url"`
			} `json:"event"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/api/v1/events", body, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"event_id": out.Event.IDStr, "url": out.Event.URL}, nil, nil
	}
	return p, nil
}

// monitorDetail is a monitor as the tools read it, with its state.
type monitorDetail struct {
	monitor
	State struct {
		Groups map[string]struct {
			Status          string `json:"status"`
			LastTriggeredTS int64  `json:"last_triggered_ts"`
			LastResolvedTS  int64  `json:"last_resolved_ts"`
		} `json:"groups"`
	} `json:"state"`
}

// stateRank orders monitor states for reading, the ones that need someone first.
func stateRank(s string) int {
	switch s {
	case "Alert":
		return 0
	case "Warn":
		return 1
	case "No Data":
		return 2
	case "OK":
		return 4
	}
	return 3
}

func unixTime(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return time.Unix(ts, 0).UTC().Format(time.RFC3339)
}

// read answers a read tool. Names, queries, messages and event text are written by people and other tools, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target string
		kind   pluginsdk.TargetKind
		output any
		err    error
	)
	switch req.Tool {
	case toolGetMonitor:
		id, _ := req.IntParam("monitor_id")
		target, kind = "monitor/"+strconv.FormatInt(id, 10), kindMonitor
		output, err = e.readMonitor(ctx, id)
	case toolListServiceEvents:
		service := req.StringParam("service")
		target, kind = "service/"+service, kindService
		output, err = e.readEvents(ctx, req, service)
	case toolGetSLOStatus:
		id := req.StringParam("slo_id")
		target, kind = "slo/"+id, kindSLO
		output, err = e.readSLO(ctx, id)
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}

type groupState struct {
	Group         string `json:"group"`
	Status        string `json:"status"`
	LastTriggered string `json:"last_triggered,omitempty"`
	LastResolved  string `json:"last_resolved,omitempty"`
}

func (e *engine) readMonitor(ctx context.Context, id int64) (any, error) {
	m, err := e.monitor(ctx, id, url.Values{"group_states": {"all"}})
	if err != nil {
		return nil, err
	}
	groups := make([]groupState, 0, len(m.State.Groups))
	for name, g := range m.State.Groups {
		groups = append(groups, groupState{Group: capText(oneLine(name), 256), Status: g.Status, LastTriggered: unixTime(g.LastTriggeredTS), LastResolved: unixTime(g.LastResolvedTS)})
	}
	slices.SortFunc(groups, func(a, b groupState) int {
		return cmp.Or(cmp.Compare(stateRank(a.Status), stateRank(b.Status)), strings.Compare(a.Group, b.Group))
	})
	total := len(groups)
	if len(groups) > maxGroups {
		groups = groups[:maxGroups]
	}
	out := map[string]any{
		"id":                     m.ID,
		"name":                   oneLine(m.Name),
		"type":                   m.Type,
		"query":                  capText(stripControl(m.Query), maxMessage),
		"message":                capText(stripControl(m.Message), maxMessage),
		"tags":                   cleanList(m.Tags),
		"overall_state":          m.OverallState,
		"overall_state_modified": m.OverallStateModified,
		"groups":                 groups,
		"groups_total":           total,
		"url":                    sites[e.config.Site].app + "/monitors/" + strconv.FormatInt(m.ID, 10),
	}
	if m.Priority != nil {
		out["priority"] = *m.Priority
	}
	return out, nil
}

type eventOut struct {
	ID        string   `json:"id"`
	Timestamp string   `json:"timestamp"`
	Title     string   `json:"title,omitempty"`
	Status    string   `json:"status,omitempty"`
	Source    string   `json:"source,omitempty"`
	MonitorID int64    `json:"monitor_id,omitempty"`
	Message   string   `json:"message,omitempty"`
	Tags      []string `json:"tags,omitempty"`
}

func (e *engine) readEvents(ctx context.Context, req pluginsdk.ToolRequest, service string) (any, error) {
	hours, ok := req.IntParam("hours")
	if !ok {
		hours = defaultHours
	}
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	to := e.now().UTC().Truncate(time.Second)
	from := to.Add(-time.Duration(hours) * time.Hour)
	q := url.Values{
		"filter[query]": {"service:" + service},
		"filter[from]":  {from.Format(time.RFC3339)},
		"filter[to]":    {to.Format(time.RFC3339)},
		"sort":          {"-timestamp"},
		"page[limit]":   {strconv.FormatInt(limit, 10)},
	}
	var page struct {
		Data []struct {
			ID         string `json:"id"`
			Attributes struct {
				Message    string   `json:"message"`
				Status     string   `json:"status"`
				Tags       []string `json:"tags"`
				Timestamp  string   `json:"timestamp"`
				Attributes struct {
					Title          string `json:"title"`
					Status         string `json:"status"`
					SourceTypeName string `json:"source_type_name"`
					MonitorID      *int64 `json:"monitor_id"`
				} `json:"attributes"`
			} `json:"attributes"`
		} `json:"data"`
		Links struct {
			Next string `json:"next"`
		} `json:"links"`
	}
	if err := e.c.get(ctx, "/api/v2/events", q, &page); err != nil {
		return nil, err
	}
	events := make([]eventOut, 0, len(page.Data))
	for _, d := range page.Data {
		a := d.Attributes
		ev := eventOut{
			ID: d.ID, Timestamp: a.Timestamp, Title: capText(oneLine(a.Attributes.Title), 512),
			Status: cmp.Or(a.Attributes.Status, a.Status), Source: oneLine(a.Attributes.SourceTypeName),
			Message: capText(stripControl(a.Message), maxEventMessage),
		}
		if a.Attributes.MonitorID != nil {
			ev.MonitorID = *a.Attributes.MonitorID
		}
		tags := cleanList(a.Tags)
		if len(tags) > maxEventTags {
			tags = tags[:maxEventTags]
		}
		ev.Tags = tags
		events = append(events, ev)
	}
	return map[string]any{"service": service, "from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339), "events": events, "more": page.Links.Next != ""}, nil
}

func (e *engine) readSLO(ctx context.Context, id string) (any, error) {
	var got struct {
		Data slo `json:"data"`
	}
	if err := e.c.get(ctx, "/api/v1/slo/"+url.PathEscape(id), nil, &got); err != nil {
		return nil, err
	}
	o := got.Data
	if o.ID == "" {
		return nil, fmt.Errorf("Datadog returned no SLO %s", id)
	}
	out := map[string]any{"id": o.ID, "name": oneLine(o.Name), "type": o.Type, "tags": cleanList(o.Tags)}
	if o.Description != nil {
		out["description"] = capText(stripControl(*o.Description), maxMessage)
	}
	window := map[string]time.Duration{"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour}
	timeframe := "30d"
	if len(o.Thresholds) > 0 {
		t := o.Thresholds[0]
		out["target"] = t.Target
		if t.Warning != nil {
			out["warning"] = *t.Warning
		}
		if _, ok := window[t.Timeframe]; ok {
			timeframe = t.Timeframe
		}
	}
	to := e.now().UTC().Truncate(time.Second)
	from := to.Add(-window[timeframe])
	var history struct {
		Data struct {
			Overall *struct {
				SLIValue             *float64           `json:"sli_value"`
				ErrorBudgetRemaining map[string]float64 `json:"error_budget_remaining"`
			} `json:"overall"`
		} `json:"data"`
		Errors []struct {
			Error string `json:"error"`
		} `json:"errors"`
	}
	q := url.Values{"from_ts": {strconv.FormatInt(from.Unix(), 10)}, "to_ts": {strconv.FormatInt(to.Unix(), 10)}}
	if err := e.c.get(ctx, "/api/v1/slo/"+url.PathEscape(o.ID)+"/history", q, &history); err != nil {
		return nil, err
	}
	out["timeframe"] = timeframe
	out["from"] = from.Format(time.RFC3339)
	out["to"] = to.Format(time.RFC3339)
	if ov := history.Data.Overall; ov != nil {
		if ov.SLIValue != nil {
			out["sli_value"] = *ov.SLIValue
		}
		if v, ok := ov.ErrorBudgetRemaining[timeframe]; ok {
			out["error_budget_remaining"] = v
		}
	}
	var errs []string
	for _, er := range history.Errors {
		if s := capText(oneLine(er.Error), 300); s != "" {
			errs = append(errs, s)
		}
	}
	if len(errs) > 0 {
		out["errors"] = errs
	}
	return out, nil
}
