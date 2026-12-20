package sentry

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const fakeToken = "sntrys_e2e-fake-token"

// fakeSentry serves the parts of Sentry's REST API the plugin reads and writes, with bodies shaped like the examples in Sentry's published OpenAPI description (getsentry/sentry-api-schema).
type fakeSentry struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	// routes maps "METHOD path" to a JSON body, or to a func building one.
	routes map[string]any
	// pages maps a list path to its later pages by cursor.
	pages    map[string]map[string]any
	issues   map[string]map[string]any
	comments map[string][]map[string]any
	writes   []string
	requests []string
	// fail makes a path answer with this status.
	fail   map[string]int
	nextID int
}

func newFake(t *testing.T) *fakeSentry {
	f := &fakeSentry{
		t:        t,
		routes:   map[string]any{},
		pages:    map[string]map[string]any{},
		issues:   map[string]map[string]any{},
		comments: map[string][]map[string]any{},
		fail:     map[string]int{},
		nextID:   9000,
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSentry) source() *Source {
	return &Source{transport: f.srv.Client().Transport, now: func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) }}
}

func (f *fakeSentry) config(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"url": f.srv.URL, "token": fakeToken}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func (f *fakeSentry) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/0")
	key := r.Method + " " + path
	f.requests = append(f.requests, key+"?"+r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Bearer "+fakeToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"detail":"Invalid token"}`)
		return
	}
	if code, ok := f.fail[path]; ok {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"detail":"You do not have permission to perform this action."}`)
		return
	}
	var body map[string]any
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, key)
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
	}
	out, status := f.handle(r, path, body)
	if status == 0 {
		status = http.StatusOK
	}
	link := `<https://sentry.example` + path + `>; rel="previous"; results="false"; cursor="0:0:1", <https://sentry.example` + path + `>; rel="next"; results="false"; cursor="0:100:0"`
	if pages, ok := f.pages[path]; ok && r.Method == http.MethodGet {
		cursor := r.URL.Query().Get("cursor")
		if cursor != "" {
			out = pages[cursor]
		}
		if next, ok := pages["next:"+cursor]; ok {
			link = `<https://sentry.example` + path + `>; rel="previous"; results="false"; cursor="0:0:1", <https://sentry.example` + path + `?cursor=` + next.(string) + `>; rel="next"; results="true"; cursor="` + next.(string) + `"`
		}
	}
	w.Header().Set("Link", link)
	w.Header().Set("Content-Type", "application/json")
	if out == nil {
		if status == http.StatusOK {
			status = http.StatusNotFound
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"detail":"The requested resource does not exist"}`)
		return
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeSentry) handle(r *http.Request, path string, body map[string]any) (any, int) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	// /organizations/{org}/issues/{id}/...
	if len(parts) >= 4 && parts[0] == "organizations" && parts[2] == "issues" {
		id := parts[3]
		iss, ok := f.issues[id]
		if !ok {
			return nil, http.StatusNotFound
		}
		switch {
		case len(parts) == 4 && r.Method == http.MethodGet:
			return iss, 0
		case len(parts) == 4 && r.Method == http.MethodPut:
			for k, v := range body {
				switch k {
				case "status", "substatus":
					iss[k] = v
				case "statusDetails":
					d, _ := v.(map[string]any)
					if n, ok := d["ignoreDuration"].(float64); ok {
						iss["statusDetails"] = map[string]any{"ignoreDuration": n, "ignoreUntil": time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute).Format(time.RFC3339)}
					}
				case "assignedTo":
					s, _ := v.(string)
					switch {
					case s == "":
						iss["assignedTo"] = nil
					case strings.HasPrefix(s, "team:"):
						iss["assignedTo"] = map[string]any{"type": "team", "id": strings.TrimPrefix(s, "team:"), "name": "payments"}
					default:
						iss["assignedTo"] = map[string]any{"type": "user", "id": strings.TrimPrefix(s, "user:"), "name": "Ada Lovelace", "email": "ada@example.com"}
					}
				}
			}
			if body["status"] == "unresolved" || body["status"] == "resolved" {
				iss["statusDetails"] = map[string]any{}
			}
			return iss, 0
		case len(parts) == 6 && parts[4] == "events" && parts[5] == "latest":
			return f.routes["GET /latest-event"], 0
		case len(parts) == 5 && parts[4] == "comments" && r.Method == http.MethodGet:
			return f.comments[id], 0
		case len(parts) == 5 && parts[4] == "comments" && r.Method == http.MethodPost:
			f.nextID++
			n := map[string]any{"id": fmt.Sprint(f.nextID), "type": "note", "dateCreated": "2026-12-20T12:00:00Z", "data": map[string]any{"text": body["text"]}}
			f.comments[id] = append(f.comments[id], n)
			return n, http.StatusCreated
		case len(parts) == 6 && parts[4] == "comments" && r.Method == http.MethodDelete:
			list := f.comments[id]
			for i, n := range list {
				if n["id"] == parts[5] {
					f.comments[id] = append(list[:i], list[i+1:]...)
					return map[string]any{}, http.StatusNoContent
				}
			}
			return nil, http.StatusNotFound
		}
	}
	if out, ok := f.routes[r.Method+" "+path]; ok {
		return out, 0
	}
	return nil, http.StatusNotFound
}

// seedAccount fills the fake with one organization: two teams over two pages, three projects (one with no team), GitHub, GitLab and Bitbucket repositories with code mappings, a cron monitor and an alert behind a detector.
func (f *fakeSentry) seedAccount() {
	f.routes["GET /organizations/"] = []any{
		map[string]any{"id": "1", "slug": "acme", "name": "Acme Shop", "dateCreated": "2021-03-01T10:00:00.000000Z", "links": map[string]any{"organizationUrl": "https://acme.sentry.io", "regionUrl": "https://us.sentry.io"}},
		map[string]any{"id": "2", "slug": "sandbox", "name": "Sandbox", "dateCreated": "2022-01-01T00:00:00Z", "links": map[string]any{}},
	}
	f.routes["GET /organizations/acme/teams/"] = []any{
		map[string]any{"id": "11", "slug": "payments", "name": "Payments", "dateCreated": "2021-03-02T10:00:00Z", "memberCount": 5},
	}
	f.pages["/organizations/acme/teams/"] = map[string]any{
		"next:":   "0:100:0",
		"0:100:0": []any{map[string]any{"id": "12", "slug": "platform", "name": "Platform", "dateCreated": "2021-04-02T10:00:00Z", "memberCount": 9}},
	}
	f.routes["GET /organizations/acme/projects/"] = []any{
		map[string]any{"id": "101", "slug": "checkout", "name": "Checkout", "platform": "python-django", "dateCreated": "2021-03-03T10:00:00Z",
			"teams": []any{map[string]any{"id": "11", "slug": "payments", "name": "Payments"}}, "environments": []any{"production", "staging"}, "hasAccess": true, "firstEvent": "2021-03-04T00:00:00Z"},
		map[string]any{"id": "102", "slug": "storefront", "name": "Storefront", "platform": "javascript-react", "dateCreated": "2021-05-03T10:00:00Z",
			"teams": []any{map[string]any{"id": "11", "slug": "payments", "name": "Payments"}, map[string]any{"id": "12", "slug": "platform", "name": "Platform"}}, "environments": []any{"production"}},
		map[string]any{"id": "103", "slug": "batch", "name": "Batch", "platform": "", "dateCreated": "2022-05-03T10:00:00Z", "teams": []any{}, "environments": []any{}},
	}
	f.routes["GET /organizations/acme/repos/"] = []any{
		map[string]any{"id": "201", "name": "acme/checkout", "url": "https://github.com/acme/checkout", "provider": map[string]any{"id": "integrations:github", "name": "GitHub"}, "status": "active", "dateCreated": "2021-03-05T00:00:00Z"},
		map[string]any{"id": "202", "name": "acme / web / storefront", "url": "https://gitlab.com/acme/web/storefront", "provider": map[string]any{"id": "integrations:gitlab", "name": "GitLab"}, "status": "active", "dateCreated": "2021-03-05T00:00:00Z"},
		map[string]any{"id": "203", "name": "acme/batch", "url": "https://bitbucket.org/acme/batch", "provider": map[string]any{"id": "integrations:bitbucket", "name": "Bitbucket"}, "status": "active", "dateCreated": "2021-03-05T00:00:00Z"},
	}
	f.routes["GET /organizations/acme/code-mappings/"] = []any{
		map[string]any{"id": "301", "projectId": "101", "projectSlug": "checkout", "repoId": "201", "repoName": "acme/checkout", "stackRoot": "checkout/", "sourceRoot": "src/checkout/", "defaultBranch": "main"},
		map[string]any{"id": "302", "projectId": "102", "projectSlug": "storefront", "repoId": "202", "repoName": "acme / web / storefront", "stackRoot": "", "sourceRoot": "", "defaultBranch": "main"},
		map[string]any{"id": "303", "projectId": "103", "projectSlug": "batch", "repoId": "203", "repoName": "acme/batch", "stackRoot": "jobs/", "sourceRoot": "jobs/", "defaultBranch": "trunk"},
	}
	f.routes["GET /organizations/acme/monitors/"] = []any{
		map[string]any{"id": "m-1", "slug": "nightly-settlement", "name": "Nightly settlement", "status": "active", "isMuted": false, "dateCreated": "2023-01-01T00:00:00Z",
			"config":       map[string]any{"schedule_type": "crontab", "schedule": "0 2 * * *", "checkin_margin": 5, "max_runtime": 30, "timezone": "Europe/London", "failure_issue_threshold": 2, "recovery_threshold": 1},
			"project":      map[string]any{"id": "101", "slug": "checkout", "name": "Checkout"},
			"owner":        map[string]any{"type": "team", "id": "11", "name": "payments"},
			"environments": []any{map[string]any{"name": "production", "status": "ok", "lastCheckIn": "2026-12-20T02:00:10Z"}}},
		map[string]any{"id": "m-2", "slug": "hourly-export", "name": "Hourly export", "status": "disabled", "isMuted": true, "dateCreated": "2023-02-01T00:00:00Z",
			"config":  map[string]any{"schedule_type": "interval", "schedule": []any{1, "hour"}, "checkin_margin": nil, "max_runtime": nil, "timezone": "UTC"},
			"project": map[string]any{"id": "103", "slug": "batch", "name": "Batch"}, "owner": nil},
	}
	f.routes["GET /organizations/acme/workflows/"] = []any{
		map[string]any{"id": "401", "name": "Page payments on high priority", "type": "alert", "dateCreated": "2025-03-18T20:48:55Z", "enabled": true, "environment": "production", "owner": "team:11",
			"detectorIds": []any{"501"}, "config": map[string]any{"frequency": 30}, "lastTriggered": "2026-12-19T00:00:00Z",
			"triggers":      map[string]any{"conditions": []any{map[string]any{"type": "new_high_priority_issue"}, map[string]any{"type": "existing_high_priority_issue"}}},
			"actionFilters": []any{map[string]any{"conditions": []any{map[string]any{"type": "event_frequency_count"}}, "actions": []any{map[string]any{"type": "email"}, map[string]any{"type": "slack"}}}}},
	}
	f.routes["GET /organizations/acme/detectors/"] = []any{
		map[string]any{"id": "501", "projectId": "101", "name": "Error monitor", "type": "error"},
	}
}

func (f *fakeSentry) seedIssue(id string, fields map[string]any) {
	iss := map[string]any{
		"id": id, "shortId": "CHECKOUT-" + id, "title": "ZeroDivisionError: division by zero", "culprit": "checkout.views in total",
		"level": "error", "status": "unresolved", "substatus": "ongoing", "priority": "high", "platform": "python",
		"count": "150", "userCount": 12, "firstSeen": "2026-12-01T00:00:00Z", "lastSeen": "2026-12-20T11:00:00Z",
		"permalink": "https://acme.sentry.io/issues/" + id + "/", "statusDetails": map[string]any{}, "assignedTo": nil,
		"project": map[string]any{"id": "101", "slug": "checkout", "name": "Checkout"}, "activity": []any{},
	}
	for k, v := range fields {
		iss[k] = v
	}
	f.issues[id] = iss
}
