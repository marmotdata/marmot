package pagerduty

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	testKey   = "y_NbAkKc66ryYTWUXYEu"
	testOAuth = "pdus+_0XBPWQQ_oauth-access-token"
	testFrom  = "oncall-bot@example.com"
)

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  string
	Auth   string
	From   string
	Agent  string
	Body   map[string]any
}

// fake is a PagerDuty REST API v2 fake, shaped after PagerDuty's published OpenAPI description: classic offset pagination with limit, offset and more, objects under their plural key, single objects under their singular key and errors as {"error": {"message", "code"}}.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// pages splits each list into pages of this size, to exercise pagination; 0 serves one page.
	pages int
	// fail answers this path with the status.
	fail map[string]int

	// roles are the default roles GET /teams/{id} answers with, for teams whose list entry has none.
	roles map[string]any

	teams, policies, schedules, services, business []map[string]any
	dependencies                                   map[string][]map[string]any
	incidents                                      map[string]map[string]any
	notes                                          map[string][]map[string]any
	logEntries                                     map[string][]map[string]any
	accountLog                                     []map[string]any
	windows                                        map[string]map[string]any
	nextID                                         int
}

func pdRef(id, typ, summary string) map[string]any {
	return map[string]any{"id": id, "type": typ, "summary": summary, "self": "https://api.pagerduty.com/x/" + id, "html_url": "https://example.pagerduty.com/x/" + id}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, nextID: 100}
	payments := pdRef("PTEAM01", "team_reference", "Payments")
	platform := pdRef("PTEAM02", "team_reference", "Platform")
	policy := pdRef("PEP0001", "escalation_policy_reference", "Payments on-call")
	f.teams = []map[string]any{
		{"id": "PTEAM01", "type": "team", "name": "Payments", "summary": "Payments", "description": "Runs checkout", "default_role": "manager", "html_url": "https://example.pagerduty.com/teams/PTEAM01"},
		{"id": "PTEAM02", "type": "team", "name": "Platform", "summary": "Platform", "description": "", "default_role": "manager", "html_url": "https://example.pagerduty.com/teams/PTEAM02"},
	}
	f.policies = []map[string]any{{
		"id": "PEP0001", "type": "escalation_policy", "name": "Payments on-call", "description": "Pages payments", "num_loops": 2,
		"html_url": "https://example.pagerduty.com/escalation_policies/PEP0001",
		"escalation_rules": []any{
			map[string]any{"id": "R1", "escalation_delay_in_minutes": 30, "targets": []any{pdRef("PSCHED1", "schedule_reference", "Payments primary")}},
			map[string]any{"id": "R2", "escalation_delay_in_minutes": 30, "targets": []any{pdRef("PUSER01", "user_reference", "Ada Lovelace"), pdRef("PSCHED1", "schedule_reference", "Payments primary")}},
		},
		"services": []any{pdRef("PSVC001", "service_reference", "Checkout API")},
		"teams":    []any{payments},
	}}
	f.schedules = []map[string]any{{
		"id": "PSCHED1", "type": "schedule", "name": "Payments primary", "description": "Weekly rotation", "time_zone": "Europe/London",
		"html_url": "https://example.pagerduty.com/schedules/PSCHED1",
		"users":    []any{pdRef("PUSER01", "user_reference", "Ada Lovelace"), pdRef("PUSER02", "user_reference", "Grace Hopper")},
		// Rendered entries name who is on call now, which the plugin must never read.
		"final_schedule":      map[string]any{"name": "Final Schedule", "rendered_schedule_entries": []any{map[string]any{"user": pdRef("PUSER02", "user_reference", "Grace Hopper"), "start": "2026-12-20T00:00:00Z", "end": "2026-12-21T00:00:00Z"}}},
		"escalation_policies": []any{policy},
		"teams":               []any{payments},
	}}
	f.services = []map[string]any{
		{
			"id": "PSVC001", "type": "service", "name": "Checkout API", "description": "Public checkout endpoints", "status": "critical",
			"html_url": "https://example.pagerduty.com/service-directory/PSVC001", "created_at": "2025-03-01T10:00:00Z",
			"last_incident_timestamp": "2026-12-20T09:00:00Z", "alert_creation": "create_alerts_and_incidents",
			"acknowledgement_timeout": 1800, "auto_resolve_timeout": nil,
			"escalation_policy":     policy,
			"teams":                 []any{payments},
			"incident_urgency_rule": map[string]any{"type": "constant", "urgency": "high"},
			"integrations": []any{map[string]any{
				"id": "PINT001", "type": "events_api_v2_inbound_integration", "name": "Datadog", "summary": "Datadog",
				"html_url": "https://example.pagerduty.com/services/PSVC001/integrations/PINT001", "created_at": "2025-03-02T10:00:00Z",
				"integration_key": "secret-routing-key-0001", "vendor": pdRef("PVEND01", "vendor_reference", "Datadog"),
			}},
		},
		{
			"id": "PSVC002", "type": "service", "name": "Payments DB", "description": "", "status": "active",
			"html_url": "https://example.pagerduty.com/service-directory/PSVC002", "created_at": "2025-03-05T10:00:00Z",
			"alert_creation": "create_incidents", "acknowledgement_timeout": nil, "auto_resolve_timeout": 14400,
			"escalation_policy":     policy,
			"teams":                 []any{payments, platform},
			"incident_urgency_rule": map[string]any{"type": "use_support_hours"},
			"integrations": []any{map[string]any{
				"id": "PINT002", "type": "generic_email_inbound_integration", "name": "Email", "summary": "Email",
				"html_url": "https://example.pagerduty.com/services/PSVC002/integrations/PINT002", "created_at": "2025-03-06T10:00:00Z",
				"integration_email": "secret-inbox@example.pagerduty.com",
			}},
		},
	}
	f.business = []map[string]any{{
		"id": "PBIZ001", "type": "business_service", "name": "Online store", "description": "Shop front", "point_of_contact": "#store-ops",
		"html_url": "https://example.pagerduty.com/business-services/PBIZ001", "team": pdRef("PTEAM01", "team_reference", "Payments"),
	}}
	dep := func(id, from, fromType, to, toType string) map[string]any {
		return map[string]any{"id": id, "type": "service_dependency",
			"supporting_service": map[string]any{"id": from, "type": fromType},
			"dependent_service":  map[string]any{"id": to, "type": toType}}
	}
	db2api := dep("D1", "PSVC002", "technical_service_reference", "PSVC001", "technical_service_reference")
	api2store := dep("D2", "PSVC001", "technical_service_reference", "PBIZ001", "business_service_reference")
	unseen := dep("D3", "PEXT999", "technical_service_reference", "PSVC001", "technical_service_reference")
	f.dependencies = map[string][]map[string]any{
		"technical_services/PSVC001": {db2api, api2store, unseen},
		"technical_services/PSVC002": {db2api},
		"business_services/PBIZ001":  {api2store},
	}
	f.incidents = map[string]map[string]any{
		"PINC001": incidentObj("PINC001", 41, "Checkout latency high", "triggered", "PSVC001", "2026-12-20T09:00:00Z"),
		"PINC002": incidentObj("PINC002", 42, "Replica lag", "acknowledged", "PSVC002", "2026-12-20T08:30:00Z"),
		"PINC003": incidentObj("PINC003", 43, "Card declines", "triggered", "PSVC003", "2026-12-20T09:10:00Z"),
	}
	f.notes = map[string][]map[string]any{
		"PINC001": {
			{"id": "PNOTE01", "content": "Looking into it", "created_at": "2026-12-20T09:05:00Z", "user": pdRef("PUSER01", "user_reference", "Ada Lovelace")},
			{"id": "PNOTE02", "content": "Restarted the pool\n\n[Posted by Marmot, task_run:run-1]", "created_at": "2026-12-20T09:06:00Z", "user": pdRef("PUSER09", "user_reference", "Marmot bot")},
		},
	}
	f.logEntries = map[string][]map[string]any{
		"PINC001": {
			{"id": "L3", "type": "annotate_log_entry", "summary": "Note added", "created_at": "2026-12-20T09:05:00Z", "agent": pdRef("PUSER01", "user_reference", "Ada Lovelace")},
			{"id": "L1", "type": "trigger_log_entry", "summary": "Triggered through the API", "created_at": "2026-12-20T09:00:00Z", "agent": pdRef("PINT001", "events_api_v2_inbound_integration_reference", "Datadog")},
			{"id": "L2", "type": "escalate_log_entry", "summary": "Escalated to level 2", "created_at": "2026-12-20T10:02:00+01:00"},
		},
	}
	f.windows = map[string]map[string]any{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func incidentObj(id string, number int, title, status, service, changed string) map[string]any {
	return map[string]any{
		"id": id, "type": "incident", "incident_number": number, "title": title, "status": status, "urgency": "high",
		"created_at": changed, "last_status_change_at": changed, "incident_key": "key-" + id,
		"html_url":          "https://example.pagerduty.com/incidents/" + id,
		"service":           pdRef(service, "service_reference", map[string]string{"PSVC001": "Checkout API", "PSVC002": "Payments DB"}[service]),
		"escalation_policy": pdRef("PEP0001", "escalation_policy_reference", "Payments on-call"),
		"assignments":       []any{map[string]any{"at": changed, "assignee": pdRef("PUSER01", "user_reference", "Ada Lovelace")}},
	}
}

func (f *fake) reqs(method, prefix string) []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recorded
	for _, r := range f.requests {
		if r.Method == method && strings.HasPrefix(r.Path, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func (f *fake) reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (f *fake) errorReply(w http.ResponseWriter, status int, msg string) {
	f.reply(w, status, map[string]any{"error": map[string]any{"message": msg, "code": 2001}})
}

func (f *fake) list(w http.ResponseWriter, r *http.Request, key string, items []map[string]any) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 25
	}
	if f.pages > 0 && f.pages < limit {
		limit = f.pages
	}
	end := min(offset+limit, len(items))
	if offset > len(items) {
		offset = len(items)
	}
	page := items[offset:end]
	if page == nil {
		page = []map[string]any{}
	}
	f.reply(w, 200, map[string]any{key: page, "limit": limit, "offset": offset, "more": end < len(items), "total": nil})
}

func (f *fake) newID(prefix string) string {
	f.nextID++
	return fmt.Sprintf("%s%04d", prefix, f.nextID)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), From: r.Header.Get("From"), Agent: r.Header.Get("User-Agent")}
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		_ = json.Unmarshal(raw, &rec.Body)
	}
	f.mu.Lock()
	f.requests = append(f.requests, rec)
	f.mu.Unlock()

	if r.Header.Get("Accept") != acceptHeader {
		f.errorReply(w, 406, "wrong Accept header")
		return
	}
	if rec.Auth != "Token token="+testKey && rec.Auth != "Bearer "+testOAuth {
		f.errorReply(w, 401, "Unauthorized")
		return
	}
	if status, ok := f.fail[r.URL.Path]; ok {
		f.errorReply(w, status, "Access Denied")
		return
	}
	if r.Method != http.MethodGet && rec.From == "" {
		f.errorReply(w, 400, "Requester User Not Found")
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	switch {
	case r.URL.Path == "/teams":
		f.list(w, r, "teams", f.teams)
	case len(parts) == 2 && parts[0] == "teams":
		for _, t := range f.teams {
			if t["id"] == parts[1] {
				if role, ok := f.roles[parts[1]]; ok {
					t = map[string]any{"id": parts[1], "type": "team", "name": t["name"], "default_role": role}
				}
				f.reply(w, 200, map[string]any{"team": t})
				return
			}
		}
		f.errorReply(w, 404, "Not Found")
	case r.URL.Path == "/escalation_policies":
		f.list(w, r, "escalation_policies", f.policies)
	case len(parts) == 2 && parts[0] == "escalation_policies":
		for _, p := range f.policies {
			if p["id"] == parts[1] {
				f.reply(w, 200, map[string]any{"escalation_policy": p})
				return
			}
		}
		f.errorReply(w, 404, "Not Found")
	case r.URL.Path == "/schedules":
		f.list(w, r, "schedules", f.schedules)
	case r.URL.Path == "/services":
		items := f.services
		if q.Get("include[]") != "integrations" {
			items = nil
			for _, s := range f.services {
				c := map[string]any{}
				for k, v := range s {
					c[k] = v
				}
				var refs []any
				for _, in := range s["integrations"].([]any) {
					m := in.(map[string]any)
					refs = append(refs, pdRef(m["id"].(string), m["type"].(string)+"_reference", m["summary"].(string)))
				}
				c["integrations"] = refs
				items = append(items, c)
			}
		}
		f.list(w, r, "services", items)
	case len(parts) == 2 && parts[0] == "services" && r.Method == http.MethodGet:
		for _, s := range f.services {
			if s["id"] == parts[1] {
				f.reply(w, 200, map[string]any{"service": s})
				return
			}
		}
		f.errorReply(w, 404, "Not Found")
	case r.URL.Path == "/business_services":
		f.list(w, r, "business_services", f.business)
	case len(parts) == 3 && parts[0] == "service_dependencies":
		rels := f.dependencies[parts[1]+"/"+parts[2]]
		if rels == nil {
			rels = []map[string]any{}
		}
		f.reply(w, 200, map[string]any{"relationships": rels})
	case r.URL.Path == "/incidents" && r.Method == http.MethodGet:
		var out []map[string]any
		for _, id := range sortedKeys(f.incidents) {
			inc := f.incidents[id]
			if svc := q["service_ids[]"]; len(svc) > 0 && !contains(svc, inc["service"].(map[string]any)["id"].(string)) {
				continue
			}
			if st := q["statuses[]"]; len(st) > 0 && !contains(st, inc["status"].(string)) {
				continue
			}
			if u := q["urgencies[]"]; len(u) > 0 && !contains(u, inc["urgency"].(string)) {
				continue
			}
			if k := q.Get("incident_key"); k != "" && inc["incident_key"] != k {
				continue
			}
			out = append(out, inc)
		}
		f.list(w, r, "incidents", out)
	case r.URL.Path == "/incidents" && r.Method == http.MethodPost:
		body, _ := rec.Body["incident"].(map[string]any)
		id := f.newID("PNEW")
		svc := body["service"].(map[string]any)["id"].(string)
		inc := incidentObj(id, f.nextID, body["title"].(string), "triggered", svc, "2026-12-20T10:00:00Z")
		inc["incident_key"] = body["incident_key"]
		f.incidents[id] = inc
		f.reply(w, 201, map[string]any{"incident": inc})
	case len(parts) == 2 && parts[0] == "incidents":
		inc, ok := f.incidents[parts[1]]
		if !ok {
			f.errorReply(w, 404, "Not Found")
			return
		}
		if r.Method == http.MethodPut {
			body, _ := rec.Body["incident"].(map[string]any)
			inc["status"] = body["status"]
			inc["last_status_change_at"] = "2026-12-20T10:00:00Z"
		}
		f.reply(w, 200, map[string]any{"incident": inc})
	case len(parts) == 3 && parts[0] == "incidents" && parts[2] == "notes":
		if r.Method == http.MethodPost {
			n := map[string]any{"id": f.newID("PN"), "content": rec.Body["note"].(map[string]any)["content"], "created_at": "2026-12-20T10:00:00Z"}
			f.notes[parts[1]] = append(f.notes[parts[1]], n)
			f.reply(w, 201, map[string]any{"note": n})
			return
		}
		notes := f.notes[parts[1]]
		if notes == nil {
			notes = []map[string]any{}
		}
		f.reply(w, 200, map[string]any{"notes": notes})
	case len(parts) == 4 && parts[0] == "incidents" && parts[2] == "notes" && r.Method == http.MethodDelete:
		notes := f.notes[parts[1]]
		for i, n := range notes {
			if n["id"] == parts[3] {
				f.notes[parts[1]] = append(notes[:i:i], notes[i+1:]...)
				f.reply(w, 204, nil)
				return
			}
		}
		f.errorReply(w, 404, "Not Found")
	case len(parts) == 3 && parts[0] == "incidents" && parts[2] == "log_entries":
		f.list(w, r, "log_entries", f.logEntries[parts[1]])
	case r.URL.Path == "/log_entries":
		f.list(w, r, "log_entries", f.accountLog)
	case r.URL.Path == "/maintenance_windows" && r.Method == http.MethodGet:
		var out []map[string]any
		for _, id := range sortedKeys(f.windows) {
			mw := f.windows[id]
			if q.Get("filter") == "ongoing" && mw["ongoing"] != true {
				continue
			}
			out = append(out, mw)
		}
		f.list(w, r, "maintenance_windows", out)
	case r.URL.Path == "/maintenance_windows" && r.Method == http.MethodPost:
		body := rec.Body["maintenance_window"].(map[string]any)
		id := f.newID("PMW")
		mw := map[string]any{"id": id, "type": "maintenance_window", "start_time": body["start_time"], "end_time": body["end_time"], "description": body["description"], "services": body["services"], "ongoing": true}
		f.windows[id] = mw
		f.reply(w, 201, map[string]any{"maintenance_window": mw})
	case len(parts) == 2 && parts[0] == "maintenance_windows":
		mw, ok := f.windows[parts[1]]
		if !ok {
			f.errorReply(w, 404, "Not Found")
			return
		}
		if r.Method == http.MethodDelete {
			delete(f.windows, parts[1])
			f.reply(w, 204, nil)
			return
		}
		f.reply(w, 200, map[string]any{"maintenance_window": mw})
	default:
		f.errorReply(w, 404, "Not Found")
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}
