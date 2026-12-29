package pagerduty

import (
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
	"github.com/rs/zerolog/log"
)

const (
	// noteFooterPrefix starts the line the plugin appends to every note, incident and maintenance window it writes, naming what asked for it. delete_incident_note refuses notes without it.
	noteFooterPrefix = "\n\n[Posted by Marmot, "
	defaultListLimit = 25
	// maxTimeline and maxNotes bound get_incident's answer well inside pluginsdk.MaxReadOutputBytes.
	maxTimeline     = 100
	maxNotes        = 50
	maxNoteOutBytes = 2048
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
	now    func() time.Time

	// teams and openTeams are read once for a call: the account's teams, and whether each one asked about is open to everyone.
	teams     []team
	openTeams map[string]bool
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, config, fmt.Sprintf("marmot-plugin-pagerduty/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	c.from = config.Tools.FromEmail
	return &engine{c: c, config: config, origin: origin, now: s.clock}, nil
}

func (e *engine) footer() string {
	return noteFooterPrefix + e.origin + "]"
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

// Execute runs a read, or a write only if its target is still in the state its plan saw. PagerDuty has no conditional writes, so the check is a fresh read just before the write.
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
	// Refused before anything is read: without an acting user PagerDuty refuses every change anyway.
	if e.config.Tools.FromEmail == "" {
		return nil, ErrNoActor
	}
	switch req.Tool {
	case toolAcknowledge:
		return e.setStatus(ctx, req, "acknowledged")
	case toolResolve:
		return e.setStatus(ctx, req, "resolved")
	case toolAddNote:
		return e.addNote(ctx, req)
	case toolDeleteNote:
		return e.deleteNote(ctx, req)
	case toolCreateIncident:
		return e.createIncident(ctx, req)
	case toolStartMaintenance:
		return e.startMaintenance(ctx, req)
	case toolEndMaintenance:
		return e.endMaintenance(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

type incident struct {
	ID                 string `json:"id"`
	IncidentNumber     int    `json:"incident_number"`
	Title              string `json:"title"`
	Status             string `json:"status"`
	Urgency            string `json:"urgency"`
	HTMLURL            string `json:"html_url"`
	CreatedAt          string `json:"created_at"`
	LastStatusChangeAt string `json:"last_status_change_at"`
	ResolvedAt         string `json:"resolved_at"`
	IncidentKey        string `json:"incident_key"`
	Service            ref    `json:"service"`
	EscalationPolicy   *ref   `json:"escalation_policy"`
	Priority           *ref   `json:"priority"`
	Assignments        []struct {
		Assignee ref `json:"assignee"`
	} `json:"assignments"`
}

// incidentState is the precondition for a change to an incident: its status and when that status last changed.
func incidentState(inc *incident) string {
	return inc.Status + "@" + inc.LastStatusChangeAt
}

func (e *engine) incident(ctx context.Context, id string) (*incident, error) {
	var out struct {
		Incident incident `json:"incident"`
	}
	if err := e.c.get(ctx, "/incidents/"+url.PathEscape(id), nil, &out); err != nil && !refused(err) {
		return nil, err
	}
	if out.Incident.ID == "" {
		return nil, fmt.Errorf("incident %s: %w", id, ErrNotFound)
	}
	return &out.Incident, nil
}

// unread gives a read PagerDuty refuses the words for something that is not there.
func unread(what string, err error) error {
	if refused(err) {
		return fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	return err
}

// mayRead reports whether a service is one tools may read: one named in tools.services, or one PagerDuty shows to more than a private team.
func (e *engine) mayRead(ctx context.Context, serviceID string) (bool, error) {
	if e.config.Tools.writable(serviceID) {
		return true, nil
	}
	if serviceID == "" {
		return false, nil
	}
	var out struct {
		Service service `json:"service"`
	}
	if err := e.c.get(ctx, "/services/"+url.PathEscape(serviceID), nil, &out); err != nil {
		if refused(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading who may see it: %w", err)
	}
	if out.Service.ID == "" {
		return false, nil
	}
	return e.openTo(ctx, out.Service.Teams)
}

// openTo reports whether something that belongs to these teams is open to everyone.
func (e *engine) openTo(ctx context.Context, teams []ref) (bool, error) {
	if len(teams) == 0 {
		return true, nil
	}
	if err := e.readOpenTeams(ctx, teams); err != nil {
		if refused(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading who may see it: %w", err)
	}
	return slices.ContainsFunc(teams, func(t ref) bool { return e.openTeams[t.ID] }), nil
}

// readOpenTeams fills openTeams for these teams, as far as an earlier read of the call has not.
func (e *engine) readOpenTeams(ctx context.Context, teams []ref) error {
	if e.openTeams == nil {
		all, err := listTeams(ctx, e.c)
		if err != nil {
			return err
		}
		e.teams, e.openTeams = all, map[string]bool{}
	}
	var asked []ref
	for _, t := range teams {
		if _, known := e.openTeams[t.ID]; !known {
			asked = append(asked, t)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	access, err := readAccess(ctx, e.c, e.teams, func(id string) bool {
		return slices.ContainsFunc(asked, func(t ref) bool { return t.ID == id })
	})
	if err != nil {
		return err
	}
	for _, t := range asked {
		e.openTeams[t.ID] = access.public[t.ID]
	}
	return nil
}

// withoutPrivatePolicies takes from incidents the escalation policies that belong only to private teams or whose teams could not be read. An incident on a service the settings name keeps its own.
func (e *engine) withoutPrivatePolicies(ctx context.Context, incidents []*incident) error {
	open := map[string]bool{}
	for _, inc := range incidents {
		if inc.EscalationPolicy == nil || slices.Contains(e.config.Tools.Services, inc.Service.ID) {
			continue
		}
		id := inc.EscalationPolicy.ID
		ok, known := open[id]
		if !known {
			var out struct {
				Policy escalationPolicy `json:"escalation_policy"`
			}
			err := e.c.get(ctx, "/escalation_policies/"+url.PathEscape(id), nil, &out)
			if err == nil && out.Policy.ID != "" {
				ok, err = e.openTo(ctx, out.Policy.Teams)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil && !refused(err) {
				log.Warn().Err(err).Str("escalation_policy", id).Msg("Could not read who may see an escalation policy, so incidents are shown without it")
			}
			open[id] = ok
		}
		if !ok {
			inc.EscalationPolicy = nil
		}
	}
	return nil
}

// outOfScope refuses something on a service tools may not change. What is on a private team's service is answered for as if it weren't there.
func (e *engine) outOfScope(ctx context.Context, what, serviceID string) error {
	ok, err := e.mayRead(ctx, serviceID)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if !ok {
		return fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	return fmt.Errorf("%s is on service %s, which is %w: allow it in tools.services", what, serviceID, ErrOutOfScope)
}

// scopedIncident reads an incident and refuses it unless its service is one tools may change.
func (e *engine) scopedIncident(ctx context.Context, id string) (*incident, error) {
	inc, err := e.incident(ctx, id)
	if err != nil {
		return nil, err
	}
	if !e.config.Tools.writable(inc.Service.ID) {
		return nil, e.outOfScope(ctx, "incident "+id, inc.Service.ID)
	}
	return inc, nil
}

func (e *engine) setStatus(ctx context.Context, req pluginsdk.ToolRequest, to string) (*prepared, error) {
	id := req.StringParam("incident_id")
	inc, err := e.scopedIncident(ctx, id)
	if err != nil {
		return nil, err
	}
	switch {
	case inc.Status == "resolved":
		return nil, fmt.Errorf("incident %s is resolved: %w", id, ErrState)
	case inc.Status == to:
		return nil, fmt.Errorf("incident %s is already %s: %w", id, to, ErrState)
	}
	verb := map[string]string{"acknowledged": "Acknowledge", "resolved": "Resolve"}[to]
	p := &prepared{
		target:       "incident/" + inc.ID,
		kind:         kindIncident,
		summary:      fmt.Sprintf("%s incident #%d on service %s", verb, inc.IncidentNumber, inc.Service.ID),
		before:       map[string]string{"status": inc.Status},
		after:        map[string]string{"status": to},
		precondition: incidentState(inc),
		warnings:     []string{"PagerDuty cannot undo this."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{"incident": map[string]any{"type": "incident_reference", "status": to}}
		var out struct {
			Incident incident `json:"incident"`
		}
		if err := e.c.write(ctx, http.MethodPut, "/incidents/"+url.PathEscape(inc.ID), body, &out); err != nil {
			return nil, nil, err
		}
		return map[string]string{"status": out.Incident.Status}, nil, nil
	}
	return p, nil
}

func (e *engine) addNote(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("incident_id")
	inc, err := e.scopedIncident(ctx, id)
	if err != nil {
		return nil, err
	}
	content := req.StringParam("content") + e.footer()
	p := &prepared{
		target:       "incident/" + inc.ID,
		kind:         kindIncident,
		summary:      fmt.Sprintf("Add a note to incident #%d on service %s", inc.IncidentNumber, inc.Service.ID),
		after:        map[string]string{"note": content},
		precondition: incidentState(inc),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			Note note `json:"note"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/incidents/"+url.PathEscape(inc.ID)+"/notes", map[string]any{"note": map[string]string{"content": content}}, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolDeleteNote, Params: map[string]any{"incident_id": inc.ID, "note_id": out.Note.ID}}
		return map[string]string{"note_id": out.Note.ID, "note": out.Note.Content}, undo, nil
	}
	return p, nil
}

type note struct {
	ID        string `json:"id"`
	Content   string `json:"content"`
	CreatedAt string `json:"created_at"`
	User      *ref   `json:"user"`
}

func (e *engine) notes(ctx context.Context, incidentID string) ([]note, error) {
	var out struct {
		Notes []note `json:"notes"`
	}
	if err := e.c.get(ctx, "/incidents/"+url.PathEscape(incidentID)+"/notes", nil, &out); err != nil {
		return nil, err
	}
	return out.Notes, nil
}

// ownText returns a note's text without the plugin's footer, and whether the note carries the footer at all.
func ownText(content string) (string, bool) {
	i := strings.LastIndex(content, noteFooterPrefix)
	if i < 0 || !strings.HasSuffix(content, "]") {
		return "", false
	}
	if _, err := pluginsdk.ParseOrigin(strings.TrimSuffix(content[i+len(noteFooterPrefix):], "]")); err != nil {
		return "", false
	}
	return content[:i], true
}

func (e *engine) deleteNote(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("incident_id")
	noteID := req.StringParam("note_id")
	inc, err := e.scopedIncident(ctx, id)
	if err != nil {
		return nil, err
	}
	notes, err := e.notes(ctx, inc.ID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(notes, func(n note) bool { return n.ID == noteID })
	if i < 0 {
		return nil, fmt.Errorf("incident %s has no note %s: %w", inc.ID, noteID, ErrState)
	}
	n := notes[i]
	text, ours := ownText(n.Content)
	if !ours {
		return nil, fmt.Errorf("note %s is %w", noteID, ErrNotOurs)
	}
	sum := sha256.Sum256([]byte(n.Content))
	p := &prepared{
		target:       "incident/" + inc.ID + "/note/" + n.ID,
		kind:         kindNote,
		summary:      fmt.Sprintf("Delete note %s from incident #%d", n.ID, inc.IncidentNumber),
		before:       map[string]string{"note": n.Content},
		precondition: "note:" + n.ID + ":" + hex.EncodeToString(sum[:8]),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, "/incidents/"+url.PathEscape(inc.ID)+"/notes/"+url.PathEscape(n.ID), nil, nil); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(text) == "" {
			return nil, nil, nil
		}
		undo := &pluginsdk.ToolRequest{Tool: toolAddNote, Params: map[string]any{"incident_id": inc.ID, "content": text}}
		return nil, undo, nil
	}
	return p, nil
}

type serviceState struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// scopedService refuses a service tools may not change before reading it.
func (e *engine) scopedService(ctx context.Context, id string) (*serviceState, error) {
	if !e.config.Tools.writable(id) {
		return nil, fmt.Errorf("service %s is %w: allow it in tools.services", id, ErrOutOfScope)
	}
	var out struct {
		Service serviceState `json:"service"`
	}
	if err := e.c.get(ctx, "/services/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	if out.Service.ID == "" {
		return nil, fmt.Errorf("PagerDuty returned no service %s", id)
	}
	return &out.Service, nil
}

func (e *engine) createIncident(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	serviceID := req.StringParam("service_id")
	key := req.StringParam("incident_key")
	svc, err := e.scopedService(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	if svc.Status == "disabled" {
		return nil, fmt.Errorf("service %s is disabled: %w", serviceID, ErrState)
	}
	var open struct {
		Incidents []incident `json:"incidents"`
	}
	q := url.Values{"service_ids[]": {serviceID}, "incident_key": {key}, "statuses[]": {"triggered", "acknowledged"}}
	if err := e.c.get(ctx, "/incidents", q, &open); err != nil {
		return nil, err
	}
	p := &prepared{target: "service/" + serviceID, kind: kindIncident}
	if len(open.Incidents) > 0 {
		existing := open.Incidents[0]
		p.summary = fmt.Sprintf("Incident #%d with key %s is already open on service %s; nothing changes", existing.IncidentNumber, key, serviceID)
		p.precondition = "open:" + existing.ID
		state := map[string]any{"incident_id": existing.ID, "incident_number": existing.IncidentNumber, "status": existing.Status, "url": existing.HTMLURL}
		p.before, p.after = state, state
		p.run = func(context.Context) (any, *pluginsdk.ToolRequest, error) { return state, nil, nil }
		return p, nil
	}
	title := req.StringParam("title")
	details := strings.TrimSpace(req.StringParam("details") + e.footer())
	p.summary = fmt.Sprintf("Open an incident %q on service %s, which pages its escalation policy", title, serviceID)
	p.precondition = "open:none"
	p.after = map[string]string{"title": title, "incident_key": key, "status": "triggered"}
	p.warnings = []string{"Opening an incident pages people; resolving it later does not take the pages back."}
	if svc.Status == "maintenance" {
		p.warnings = append(p.warnings, "The service is in maintenance, so PagerDuty may not page anyone for this incident.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		body := map[string]any{
			"type":         "incident",
			"title":        title,
			"service":      map[string]string{"id": serviceID, "type": "service_reference"},
			"incident_key": key,
			"body":         map[string]string{"type": "incident_body", "details": details},
		}
		if u := req.StringParam("urgency"); u != "" {
			body["urgency"] = u
		}
		var out struct {
			Incident incident `json:"incident"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/incidents", map[string]any{"incident": body}, &out); err != nil {
			return nil, nil, err
		}
		return map[string]any{"incident_id": out.Incident.ID, "incident_number": out.Incident.IncidentNumber, "status": out.Incident.Status, "url": out.Incident.HTMLURL}, nil, nil
	}
	return p, nil
}

type maintenanceWindow struct {
	ID          string `json:"id"`
	StartTime   string `json:"start_time"`
	EndTime     string `json:"end_time"`
	Description string `json:"description"`
	Services    []ref  `json:"services"`
}

func (e *engine) startMaintenance(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	serviceID := req.StringParam("service_id")
	minutes, _ := req.IntParam("minutes")
	description := req.StringParam("description")
	if _, err := e.scopedService(ctx, serviceID); err != nil {
		return nil, err
	}
	ongoing, err := e.ongoingWindows(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(ongoing))
	for _, w := range ongoing {
		ids = append(ids, w.ID)
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	p := &prepared{
		target:       "service/" + serviceID,
		kind:         kindService,
		summary:      fmt.Sprintf("Put service %s into maintenance for %d minutes from when this runs", serviceID, minutes),
		before:       map[string]any{"ongoing_windows": ids},
		after:        map[string]any{"maintenance_minutes": minutes},
		precondition: "ongoing:" + hex.EncodeToString(sum[:8]),
		warnings:     []string{"While the window lasts, events on this service open no incidents and page nobody."},
	}
	if len(ongoing) > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf("The service is already in %d ongoing maintenance window(s).", len(ongoing)))
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		start := e.now().UTC().Truncate(time.Second)
		end := start.Add(time.Duration(minutes) * time.Minute)
		body := map[string]any{"maintenance_window": map[string]any{
			"type":        "maintenance_window",
			"start_time":  start.Format(time.RFC3339),
			"end_time":    end.Format(time.RFC3339),
			"description": description + windowSuffix(e.origin),
			"services":    []map[string]string{{"id": serviceID, "type": "service_reference"}},
		}}
		var out struct {
			MaintenanceWindow maintenanceWindow `json:"maintenance_window"`
		}
		if err := e.c.write(ctx, http.MethodPost, "/maintenance_windows", body, &out); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolEndMaintenance, Params: map[string]any{"window_id": out.MaintenanceWindow.ID}}
		return map[string]string{"window_id": out.MaintenanceWindow.ID, "start_time": out.MaintenanceWindow.StartTime, "end_time": out.MaintenanceWindow.EndTime}, undo, nil
	}
	return p, nil
}

// windowSuffix names the task run in a maintenance window's description, which has no room for a separate line.
func windowSuffix(origin string) string {
	return " (Marmot " + origin + ")"
}

// withoutWindowSuffix returns a window's description as it was given, whatever asked for the window.
func withoutWindowSuffix(description string) string {
	i := -1
	for _, kind := range []pluginsdk.OriginKind{pluginsdk.OriginTaskRun, pluginsdk.OriginChatTurn, pluginsdk.OriginMCPCall} {
		i = max(i, strings.LastIndex(description, " (Marmot "+string(kind)+":"))
	}
	if i < 0 {
		return description
	}
	return description[:i]
}

func (e *engine) ongoingWindows(ctx context.Context, serviceID string) ([]maintenanceWindow, error) {
	return listAll[maintenanceWindow](ctx, e.c, "/maintenance_windows", "maintenance_windows", url.Values{"service_ids[]": {serviceID}, "filter": {"ongoing"}})
}

func (e *engine) endMaintenance(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	id := req.StringParam("window_id")
	var out struct {
		MaintenanceWindow maintenanceWindow `json:"maintenance_window"`
	}
	if err := e.c.get(ctx, "/maintenance_windows/"+url.PathEscape(id), nil, &out); err != nil && !refused(err) {
		return nil, err
	}
	w := out.MaintenanceWindow
	if w.ID == "" {
		return nil, fmt.Errorf("maintenance window %s: %w", id, ErrNotFound)
	}
	for _, svc := range w.Services {
		if !e.config.Tools.writable(svc.ID) {
			return nil, e.outOfScope(ctx, "maintenance window "+id, svc.ID)
		}
	}
	// One service only, so the undo can put back exactly what this takes away.
	if len(w.Services) != 1 {
		return nil, fmt.Errorf("maintenance window %s covers %d services; only a window on one service can be ended here: %w", id, len(w.Services), ErrState)
	}
	serviceID := w.Services[0].ID
	start, err1 := time.Parse(time.RFC3339, w.StartTime)
	end, err2 := time.Parse(time.RFC3339, w.EndTime)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("maintenance window %s has times PagerDuty did not send as RFC 3339", id)
	}
	now := e.now()
	if now.Before(start) || !now.Before(end) {
		return nil, fmt.Errorf("maintenance window %s is not ongoing: %w", id, ErrState)
	}
	p := &prepared{
		target:       "maintenance_window/" + w.ID,
		kind:         kindMaintenance,
		summary:      fmt.Sprintf("End maintenance window %s on service %s now instead of at %s", w.ID, serviceID, w.EndTime),
		before:       map[string]string{"end_time": w.EndTime},
		after:        map[string]string{"end_time": "now"},
		precondition: "window:" + w.StartTime + "/" + w.EndTime,
		warnings:     []string{"Once the window ends, events on this service open incidents and page people again."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		if err := e.c.write(ctx, http.MethodDelete, "/maintenance_windows/"+url.PathEscape(w.ID), nil, nil); err != nil {
			return nil, nil, err
		}
		left := int64(math.Ceil(end.Sub(e.now()).Minutes()))
		left = min(max(left, minMaintenanceMinutes), maxMaintenanceMinutes)
		description := withoutWindowSuffix(w.Description)
		description = capText(oneLine(description), 512)
		if description == "" {
			description = "Maintenance restored"
		}
		undo := &pluginsdk.ToolRequest{Tool: toolStartMaintenance, Params: map[string]any{"service_id": serviceID, "minutes": left, "description": description}}
		return map[string]string{"end_time": "ended"}, undo, nil
	}
	return p, nil
}

// incidentSummary is what the reads return for one incident.
type incidentSummary struct {
	ID                 string   `json:"id"`
	Number             int      `json:"number"`
	Title              string   `json:"title"`
	Status             string   `json:"status"`
	Urgency            string   `json:"urgency,omitempty"`
	Priority           string   `json:"priority,omitempty"`
	ServiceID          string   `json:"service_id"`
	Service            string   `json:"service,omitempty"`
	EscalationPolicy   string   `json:"escalation_policy,omitempty"`
	Assignees          []string `json:"assignees,omitempty"`
	CreatedAt          string   `json:"created_at"`
	LastStatusChangeAt string   `json:"last_status_change_at,omitempty"`
	ResolvedAt         string   `json:"resolved_at,omitempty"`
	URL                string   `json:"url,omitempty"`
}

func summarise(inc *incident) incidentSummary {
	s := incidentSummary{
		ID: inc.ID, Number: inc.IncidentNumber, Title: oneLine(inc.Title), Status: inc.Status, Urgency: inc.Urgency,
		ServiceID: inc.Service.ID, Service: oneLine(inc.Service.Summary), CreatedAt: inc.CreatedAt,
		LastStatusChangeAt: inc.LastStatusChangeAt, ResolvedAt: inc.ResolvedAt, URL: inc.HTMLURL,
	}
	if inc.Priority != nil {
		s.Priority = oneLine(inc.Priority.Summary)
	}
	if inc.EscalationPolicy != nil {
		s.EscalationPolicy = oneLine(inc.EscalationPolicy.Summary)
	}
	for _, a := range inc.Assignments {
		if n := oneLine(a.Assignee.Summary); n != "" && !slices.Contains(s.Assignees, n) {
			s.Assignees = append(s.Assignees, n)
		}
	}
	return s
}

// read answers a read tool. Titles, timeline summaries and notes are written by people and monitoring tools, so the output is marked untrusted.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	var (
		target string
		kind   pluginsdk.TargetKind
		output any
	)
	switch req.Tool {
	case toolListOpenIncidents:
		serviceID := req.StringParam("service_id")
		limit, ok := req.IntParam("limit")
		if !ok {
			limit = defaultListLimit
		}
		if ok, err := e.mayRead(ctx, serviceID); err != nil {
			return nil, fmt.Errorf("service %s: %w", serviceID, err)
		} else if !ok {
			return nil, fmt.Errorf("service %s: %w", serviceID, ErrNotFound)
		}
		q := url.Values{
			"service_ids[]": {serviceID}, "statuses[]": {"triggered", "acknowledged"},
			"sort_by": {"created_at:desc"}, "limit": {strconv.FormatInt(limit, 10)}, "offset": {"0"},
		}
		var page struct {
			Incidents []incident `json:"incidents"`
			More      bool       `json:"more"`
		}
		if err := e.c.get(ctx, "/incidents", q, &page); err != nil {
			return nil, unread("service "+serviceID, err)
		}
		found := make([]*incident, len(page.Incidents))
		for i := range page.Incidents {
			found[i] = &page.Incidents[i]
		}
		if err := e.withoutPrivatePolicies(ctx, found); err != nil {
			return nil, fmt.Errorf("service %s: %w", serviceID, err)
		}
		list := make([]incidentSummary, 0, len(page.Incidents))
		for i := range page.Incidents {
			list = append(list, summarise(&page.Incidents[i]))
		}
		target, kind = "service/"+serviceID, kindService
		output = map[string]any{"service_id": serviceID, "incidents": list, "more": page.More}
	case toolGetIncident:
		inc, err := e.incident(ctx, req.StringParam("incident_id"))
		if err != nil {
			return nil, err
		}
		if ok, err := e.mayRead(ctx, inc.Service.ID); err != nil {
			return nil, fmt.Errorf("incident %s: %w", req.StringParam("incident_id"), err)
		} else if !ok {
			return nil, fmt.Errorf("incident %s: %w", req.StringParam("incident_id"), ErrNotFound)
		}
		if err := e.withoutPrivatePolicies(ctx, []*incident{inc}); err != nil {
			return nil, fmt.Errorf("incident %s: %w", inc.ID, err)
		}
		timeline, more, err := e.timeline(ctx, inc.ID)
		if err != nil {
			return nil, unread("incident "+inc.ID, err)
		}
		notes, err := e.notes(ctx, inc.ID)
		if err != nil {
			return nil, unread("incident "+inc.ID, err)
		}
		if len(notes) > maxNotes {
			notes = notes[len(notes)-maxNotes:]
		}
		outNotes := make([]map[string]string, 0, len(notes))
		for _, n := range notes {
			m := map[string]string{"id": n.ID, "created_at": n.CreatedAt, "content": capText(stripControl(n.Content), maxNoteOutBytes)}
			if n.User != nil {
				m["user"] = oneLine(n.User.Summary)
			}
			outNotes = append(outNotes, m)
		}
		target, kind = "incident/"+inc.ID, kindIncident
		output = map[string]any{"incident": summarise(inc), "timeline": timeline, "timeline_more": more, "notes": outNotes}
	default:
		return nil, fmt.Errorf("unknown read %q", req.Tool)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: raw, Untrusted: true}, nil
}

type timelineEntry struct {
	At      string `json:"at"`
	Type    string `json:"type"`
	Summary string `json:"summary"`
	Agent   string `json:"agent,omitempty"`
}

func (e *engine) timeline(ctx context.Context, incidentID string) ([]timelineEntry, bool, error) {
	var page struct {
		LogEntries []struct {
			Type      string `json:"type"`
			Summary   string `json:"summary"`
			CreatedAt string `json:"created_at"`
			Agent     *ref   `json:"agent"`
		} `json:"log_entries"`
		More bool `json:"more"`
	}
	q := url.Values{"is_overview": {"true"}, "limit": {strconv.Itoa(maxTimeline)}, "offset": {"0"}}
	if err := e.c.get(ctx, "/incidents/"+url.PathEscape(incidentID)+"/log_entries", q, &page); err != nil {
		return nil, false, err
	}
	out := make([]timelineEntry, 0, len(page.LogEntries))
	for _, l := range page.LogEntries {
		t := timelineEntry{At: l.CreatedAt, Type: strings.TrimSuffix(l.Type, "_log_entry"), Summary: capText(oneLine(l.Summary), 512)}
		if l.Agent != nil {
			t.Agent = oneLine(l.Agent.Summary)
		}
		out = append(out, t)
	}
	// A timeline reads oldest first, whatever order PagerDuty sent.
	slices.SortStableFunc(out, func(a, b timelineEntry) int { return compareTimes(a.At, b.At) })
	return out, page.More, nil
}

// compareTimes orders two RFC 3339 times, which PagerDuty may send with different offsets, falling back to their text.
func compareTimes(a, b string) int {
	ta, errA := time.Parse(time.RFC3339, a)
	tb, errB := time.Parse(time.RFC3339, b)
	if errA != nil || errB != nil {
		return strings.Compare(a, b)
	}
	return ta.Compare(tb)
}
