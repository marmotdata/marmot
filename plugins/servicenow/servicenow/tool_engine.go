package servicenow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// footerPrefix starts the line the plugin appends to every note, description and resolution it writes, naming the task run.
	footerPrefix     = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin
	defaultListLimit = 20
	maxWorkNotes     = 20
	maxNoteOutBytes  = 2048
	maxDescOutBytes  = 4096
	correlationLabel = "Marmot"
)

// Incident states of a base instance.
const (
	stateResolved = "6"
	stateClosed   = "7"
	stateCanceled = "8"
)

var incidentStates = map[string]string{
	"1": "New", "2": "In Progress", "3": "On Hold", stateResolved: "Resolved", stateClosed: "Closed", stateCanceled: "Canceled",
}

var changeStates = map[string]string{
	"-5": "New", "-4": "Assess", "-3": "Authorize", "-2": "Scheduled", "-1": "Implement", "0": "Review", "3": "Closed", "4": "Canceled",
}

// incidentFields are what every incident read asks for. Of the people on an incident only display names are read, never an email address or phone number.
var incidentFields = []string{
	"sys_id", "number", "short_description", "state", "priority", "impact", "urgency", "active",
	"cmdb_ci", "cmdb_ci.name", "business_service", "business_service.name",
	"assignment_group", "assignment_group.name", "assigned_to.name", "caller_id.name",
	"opened_at", "resolved_at", "close_code", "correlation_id", "sys_updated_on", "sys_mod_count",
}

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, base, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, base, fmt.Sprintf("marmot-plugin-servicenow/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: origin}, nil
}

func (e *engine) footer() string {
	return footerPrefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: before, After: after,
		Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. The Table API has no conditional update, so the check is a fresh read of sys_mod_count and sys_updated_on just before the write.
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
		Target: p.target, TargetKind: p.kind, Summary: p.summary, Before: before, After: after, Undo: undo, Warnings: p.warnings,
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
	case toolAddWorkNote:
		return e.addWorkNote(ctx, req)
	case toolCreateIncident:
		return e.createIncident(ctx, req)
	case toolAssignIncident:
		return e.assignIncident(ctx, req)
	case toolResolveIncident:
		return e.resolveIncident(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// incidentByNumber reads one incident by its number.
func (e *engine) incidentByNumber(ctx context.Context, number string, extra ...string) (row, error) {
	rows, err := e.c.first(ctx, "incident", tableQuery("number="+number, append(slices.Clone(incidentFields), extra...)), 1)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || !sysIDPattern.MatchString(rows[0].s("sys_id")) {
		return nil, fmt.Errorf("incident %s: %w", number, ErrNotFound)
	}
	return rows[0], nil
}

// scopedIncident reads an incident and refuses it unless its CI or service is one tools may change.
func (e *engine) scopedIncident(ctx context.Context, number string) (row, error) {
	inc, err := e.incidentByNumber(ctx, number)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.writableCI(inc.s("cmdb_ci"), inc.s("business_service")) {
		return nil, fmt.Errorf("incident %s is on a CI that is %w: allow its CI or service in tools.cis", number, ErrOutOfScope)
	}
	return inc, nil
}

// incidentVersion is the precondition for a change to an incident: how many times it has been updated and when it last was, with the space in ServiceNow's date and time replaced, since a precondition carries none.
func incidentVersion(inc row) string {
	return "mod:" + inc.s("sys_mod_count") + "@" + strings.ReplaceAll(inc.s("sys_updated_on"), " ", "T")
}

func refuseFinished(inc row) error {
	switch st := inc.s("state"); st {
	case stateResolved, stateClosed, stateCanceled:
		return fmt.Errorf("incident %s is %s: %w", inc.s("number"), incidentStates[st], ErrState)
	}
	return nil
}

func incidentPath(inc row) string {
	return tablePath + "incident/" + url.PathEscape(inc.s("sys_id"))
}

func (e *engine) addWorkNote(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	inc, err := e.scopedIncident(ctx, req.StringParam("incident_number"))
	if err != nil {
		return nil, err
	}
	note := req.StringParam("note") + e.footer()
	p := &prepared{
		target:       "incident/" + inc.s("number"),
		kind:         kindIncident,
		summary:      fmt.Sprintf("Add a work note to incident %s", inc.s("number")),
		after:        map[string]string{"work_note": note},
		precondition: incidentVersion(inc),
		warnings:     []string{"ServiceNow keeps work notes in the incident's journal; this note cannot be removed."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Result row `json:"result"`
		}
		if err := e.c.write(ctx, http.MethodPatch, incidentPath(inc), map[string]string{"work_notes": note}, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"work_note": note, "sys_updated_on": out.Result.s("sys_updated_on")}, nil, nil
	}
	return p, nil
}

func (e *engine) createIncident(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	ciID := req.StringParam("ci_sys_id")
	key := req.StringParam("correlation_id")
	group := req.StringParam("assignment_group")
	if !e.config.Tools.writableCI(ciID) {
		return nil, fmt.Errorf("CI %s is %w: allow it in tools.cis", ciID, ErrOutOfScope)
	}
	if group != "" && !e.config.Tools.allowedGroup(group) {
		return nil, fmt.Errorf("assignment group %s is %w: allow it in tools.assignment_groups", group, ErrOutOfScope)
	}
	cis, err := e.c.first(ctx, "cmdb_ci", tableQuery("sys_id="+ciID, []string{"sys_id", "name", "sys_class_name"}), 1)
	if err != nil {
		return nil, err
	}
	if len(cis) == 0 {
		return nil, fmt.Errorf("CI %s: %w", ciID, ErrNotFound)
	}
	ciRow := cis[0]
	open, err := e.c.first(ctx, "incident", tableQuery("active=true^correlation_id="+key+"^ORDERBYsys_created_on", incidentFields), 1)
	if err != nil {
		return nil, err
	}
	p := &prepared{target: "ci/" + ciID, kind: kindIncident}
	if len(open) > 0 {
		existing := open[0]
		state := map[string]string{"incident_number": existing.s("number"), "state": incidentStates[existing.s("state")], "correlation_id": key}
		p.summary = fmt.Sprintf("Incident %s with correlation ID %s is already active; nothing changes", existing.s("number"), key)
		p.precondition = "open:" + existing.s("sys_id")
		p.before, p.after = state, state
		p.run = func(context.Context) (any, *pluginsdk.ToolRequest, error) { return state, nil, nil }
		return p, nil
	}
	short := oneLine(req.StringParam("short_description"))
	body := map[string]string{
		"short_description":   short,
		"description":         strings.TrimSpace(req.StringParam("description") + e.footer()),
		"impact":              req.StringParam("impact"),
		"urgency":             req.StringParam("urgency"),
		"correlation_id":      key,
		"correlation_display": correlationLabel,
	}
	// A service goes in the incident's service field, any other CI in its configuration item.
	if strings.HasPrefix(ciRow.s("sys_class_name"), "cmdb_ci_service") || ciRow.s("sys_class_name") == "service_offering" {
		body["business_service"] = ciID
	} else {
		body["cmdb_ci"] = ciID
	}
	if group != "" {
		body["assignment_group"] = group
	}
	p.summary = fmt.Sprintf("Open an incident %q on %s (impact %s, urgency %s)", short, ciRow.s("name"), body["impact"], body["urgency"])
	p.precondition = "open:none"
	p.after = map[string]string{"short_description": short, "correlation_id": key, "state": "New"}
	p.warnings = []string{"An incident notifies its assignment group; resolving it later does not take that back."}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Result row `json:"result"`
		}
		if err := e.c.write(ctx, http.MethodPost, tablePath+"incident", body, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"incident_number": out.Result.s("number"), "sys_id": out.Result.s("sys_id"), "priority": out.Result.s("priority")}, nil, nil
	}
	return p, nil
}

func (e *engine) assignIncident(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	group := req.StringParam("assignment_group")
	if group != noGroup && !e.config.Tools.allowedGroup(group) {
		return nil, fmt.Errorf("assignment group %s is %w: allow it in tools.assignment_groups", group, ErrOutOfScope)
	}
	inc, err := e.scopedIncident(ctx, req.StringParam("incident_number"))
	if err != nil {
		return nil, err
	}
	if err := refuseFinished(inc); err != nil {
		return nil, err
	}
	previous := inc.s("assignment_group")
	if previous == "" {
		previous = noGroup
	}
	if previous == group {
		return nil, fmt.Errorf("incident %s already has that assignment group: %w", inc.s("number"), ErrState)
	}
	value := group
	if group == noGroup {
		value = ""
	}
	p := &prepared{
		target:       "incident/" + inc.s("number"),
		kind:         kindIncident,
		summary:      fmt.Sprintf("Give incident %s to assignment group %s", inc.s("number"), group),
		before:       map[string]string{"assignment_group": previous, "assignment_group_name": inc.s("assignment_group.name")},
		after:        map[string]string{"assignment_group": group},
		precondition: incidentVersion(inc),
	}
	if previous != noGroup && !e.config.Tools.allowedGroup(previous) {
		p.warnings = append(p.warnings, "The incident's current group is not in tools.assignment_groups, so the undo will be refused unless it is added.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Result row `json:"result"`
		}
		if err := e.c.write(ctx, http.MethodPatch, incidentPath(inc), map[string]string{"assignment_group": value}, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolAssignIncident, Params: map[string]any{"incident_number": inc.s("number"), "assignment_group": previous}}
		return map[string]string{"assignment_group": firstNonEmpty(out.Result.s("assignment_group"), noGroup)}, undo, nil
	}
	return p, nil
}

func (e *engine) resolveIncident(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	inc, err := e.scopedIncident(ctx, req.StringParam("incident_number"))
	if err != nil {
		return nil, err
	}
	if err := refuseFinished(inc); err != nil {
		return nil, err
	}
	code := req.StringParam("close_code")
	notes := req.StringParam("close_notes") + e.footer()
	p := &prepared{
		target:       "incident/" + inc.s("number"),
		kind:         kindIncident,
		summary:      fmt.Sprintf("Resolve incident %s as %q", inc.s("number"), code),
		before:       map[string]string{"state": incidentStates[inc.s("state")]},
		after:        map[string]string{"state": "Resolved", "close_code": code, "close_notes": notes},
		precondition: incidentVersion(inc),
		warnings:     []string{"Resolving tells the caller the incident is fixed; this tool does not reopen it."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Result row `json:"result"`
		}
		body := map[string]string{"state": stateResolved, "close_code": code, "close_notes": notes}
		if err := e.c.write(ctx, http.MethodPatch, incidentPath(inc), body, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"state": incidentStates[out.Result.s("state")], "close_code": out.Result.s("close_code")}, nil, nil
	}
	return p, nil
}

// incidentSummary is what the reads return for one incident.
type incidentSummary struct {
	Number           string `json:"number"`
	ShortDescription string `json:"short_description"`
	State            string `json:"state"`
	Priority         string `json:"priority,omitempty"`
	Impact           string `json:"impact,omitempty"`
	Urgency          string `json:"urgency,omitempty"`
	CI               string `json:"ci,omitempty"`
	CISysID          string `json:"ci_sys_id,omitempty"`
	Service          string `json:"service,omitempty"`
	AssignmentGroup  string `json:"assignment_group,omitempty"`
	AssignedTo       string `json:"assigned_to,omitempty"`
	Caller           string `json:"caller,omitempty"`
	OpenedAt         string `json:"opened_at,omitempty"`
	ResolvedAt       string `json:"resolved_at,omitempty"`
	CloseCode        string `json:"close_code,omitempty"`
	CorrelationID    string `json:"correlation_id,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

func summarise(r row) incidentSummary {
	state := incidentStates[r.s("state")]
	if state == "" {
		state = r.s("state")
	}
	return incidentSummary{
		Number: r.s("number"), ShortDescription: r.s("short_description"), State: state, Priority: r.s("priority"),
		Impact: r.s("impact"), Urgency: r.s("urgency"), CI: r.s("cmdb_ci.name"), CISysID: r.s("cmdb_ci"),
		Service: r.s("business_service.name"), AssignmentGroup: r.s("assignment_group.name"), AssignedTo: r.s("assigned_to.name"),
		Caller: r.s("caller_id.name"), OpenedAt: r.s("opened_at"), ResolvedAt: r.s("resolved_at"), CloseCode: r.s("close_code"),
		CorrelationID: r.s("correlation_id"), UpdatedAt: r.s("sys_updated_on"),
	}
}

type changeSummary struct {
	Number           string `json:"number"`
	ShortDescription string `json:"short_description"`
	Type             string `json:"type,omitempty"`
	State            string `json:"state"`
	Risk             string `json:"risk,omitempty"`
	StartDate        string `json:"start_date,omitempty"`
	EndDate          string `json:"end_date,omitempty"`
	AssignmentGroup  string `json:"assignment_group,omitempty"`
	CI               string `json:"ci,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

var changeFields = []string{"sys_id", "number", "short_description", "type", "state", "risk", "start_date", "end_date", "assignment_group.name", "cmdb_ci.name", "sys_updated_on"}

// read answers a read tool. Descriptions and notes are written by people and monitoring tools, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	var (
		target string
		kind   pluginsdk.TargetKind
		output any
	)
	switch req.Tool {
	case toolListOpenIncidents:
		ciID := req.StringParam("ci_sys_id")
		rows, err := e.c.first(ctx, "incident", tableQuery("active=true^cmdb_ci="+ciID+"^ORbusiness_service="+ciID+"^ORDERBYDESCopened_at", incidentFields), int(limit))
		if err != nil {
			return nil, err
		}
		list := make([]incidentSummary, 0, len(rows))
		for _, r := range rows {
			list = append(list, summarise(r))
		}
		target, kind = "ci/"+ciID, kindCI
		output = map[string]any{"ci_sys_id": ciID, "incidents": list}
	case toolGetIncident:
		inc, err := e.incidentByNumber(ctx, req.StringParam("incident_number"), "description", "close_notes")
		if err != nil {
			return nil, err
		}
		notes, err := e.c.first(ctx, "sys_journal_field", tableQuery("element_id="+inc.s("sys_id")+"^element=work_notes^ORDERBYDESCsys_created_on", []string{"value", "sys_created_on"}), maxWorkNotes)
		if err != nil {
			return nil, err
		}
		outNotes := make([]map[string]string, 0, len(notes))
		for _, n := range notes {
			outNotes = append(outNotes, map[string]string{"created_at": n.s("sys_created_on"), "text": capText(stripControl(n.raw("value")), maxNoteOutBytes)})
		}
		target, kind = "incident/"+inc.s("number"), kindIncident
		output = map[string]any{
			"incident":    summarise(inc),
			"description": capText(stripControl(inc.raw("description")), maxDescOutBytes),
			"close_notes": capText(stripControl(inc.raw("close_notes")), maxDescOutBytes),
			"work_notes":  outNotes,
		}
	case toolListChanges:
		ciID := req.StringParam("ci_sys_id")
		active := "active=true^"
		if req.BoolParam("include_closed") {
			active = ""
		}
		direct, err := e.c.first(ctx, "change_request", tableQuery(active+"cmdb_ci="+ciID+"^ORDERBYDESCsys_updated_on", changeFields), int(limit))
		if err != nil {
			return nil, err
		}
		affected, err := e.c.first(ctx, "task_ci", tableQuery("ci_item="+ciID+"^task.sys_class_name=change_request^ORDERBYDESCsys_updated_on", []string{"task"}), int(limit))
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, r := range direct {
			seen[r.s("sys_id")] = true
		}
		var more []string
		for _, r := range affected {
			if id := r.s("task"); sysIDPattern.MatchString(id) && !seen[id] {
				seen[id] = true
				more = append(more, id)
			}
		}
		rows := direct
		if len(more) > 0 {
			extra, err := e.c.first(ctx, "change_request", tableQuery(active+"sys_idIN"+strings.Join(more, ",")+"^ORDERBYDESCsys_updated_on", changeFields), len(more))
			if err != nil {
				return nil, err
			}
			rows = append(rows, extra...)
		}
		slices.SortStableFunc(rows, func(a, b row) int { return strings.Compare(b.s("sys_updated_on"), a.s("sys_updated_on")) })
		if len(rows) > int(limit) {
			rows = rows[:limit]
		}
		list := make([]changeSummary, 0, len(rows))
		for _, r := range rows {
			state := changeStates[r.s("state")]
			if state == "" {
				state = r.s("state")
			}
			list = append(list, changeSummary{
				Number: r.s("number"), ShortDescription: r.s("short_description"), Type: r.s("type"), State: state, Risk: r.s("risk"),
				StartDate: r.s("start_date"), EndDate: r.s("end_date"), AssignmentGroup: r.s("assignment_group.name"), CI: r.s("cmdb_ci.name"), UpdatedAt: r.s("sys_updated_on"),
			})
		}
		target, kind = "ci/"+ciID, kindCI
		output = map[string]any{"ci_sys_id": ciID, "change_requests": list}
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}
