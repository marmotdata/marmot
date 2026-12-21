package trello

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/status"
)

const (
	testKey   = "trello-test-key"
	testToken = "trello-test-token"

	wsData   = "5f0000000000000000000001"
	wsMarket = "5f0000000000000000000002"
	bInc     = "6a0000000000000000000001"
	bData    = "6a0000000000000000000002"
	bCal     = "6a0000000000000000000003"
	bOld     = "6a0000000000000000000004"
	lOpen    = "7b0000000000000000000001"
	lDone    = "7b0000000000000000000002"
	lTriage  = "7b0000000000000000000003"
	lGone    = "7b0000000000000000000004"
	lCal     = "7b0000000000000000000005"
	cfPrio   = "8c0000000000000000000001"
	cfSev    = "8c0000000000000000000002"
	cfTier   = "8c0000000000000000000003"
	optHigh  = "8d0000000000000000000001"
	optLow   = "8d0000000000000000000002"
	lblBug   = "9e0000000000000000000001"
	lblUrg   = "9e0000000000000000000002"
	lblBare  = "9e0000000000000000000003"
	cardOne  = "ab0000000000000000000001"
	cardTwo  = "ab0000000000000000000002"
	cardCal  = "ab0000000000000000000003"
)

// recorded is one request the fake served.
type recorded struct {
	Method string
	Path   string
	Query  url.Values
	Auth   string
	Agent  string
	URL    string
}

// fake is a Trello REST API v1 fake shaped after Atlassian's published OpenAPI document (https://developer.atlassian.com/cloud/trello/swagger.v3.json): JSON arrays and objects under /1, field selection with fields=, list and card filters, errors as plain text with the HTTP status.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	// fail answers a path with this status.
	fail map[string]int
	// limited answers this many requests with 429 before serving them.
	limited int
	// headers are added to every answer.
	headers map[string]string

	workspaces []map[string]any
	boards     []map[string]any
	lists      map[string][]map[string]any
	labels     map[string][]map[string]any
	fields     map[string][]map[string]any
	members    map[string][]map[string]any
	cards      map[string]map[string]any
	actions    map[string][]map[string]any
	comments   []string
	nextID     int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}, headers: map[string]string{}, actions: map[string][]map[string]any{}, nextID: 1}
	f.workspaces = []map[string]any{
		{"id": wsData, "name": "dataplatform", "displayName": "Data Platform", "desc": "Pipelines and datasets.", "url": "https://trello.com/w/dataplatform"},
		{"id": wsMarket, "name": "marketing", "displayName": "Marketing", "desc": "", "url": "https://trello.com/w/marketing"},
	}
	f.boards = []map[string]any{
		{"id": bInc, "name": "Pipeline incidents", "desc": "Every pipeline incident.\nOne card per incident.", "closed": false, "idOrganization": wsData, "url": "https://trello.com/b/AbCd1234/pipeline-incidents", "prefs": map[string]any{"permissionLevel": "org", "voting": "disabled"}},
		{"id": bData, "name": "Datasets", "desc": "", "closed": false, "idOrganization": wsData, "url": "https://trello.com/b/EfGh5678/datasets", "prefs": map[string]any{"permissionLevel": "private"}},
		{"id": bCal, "name": "Campaign calendar", "desc": "Launch dates", "closed": false, "idOrganization": wsMarket, "url": "https://trello.com/b/IjKl9012/campaign-calendar", "prefs": map[string]any{"permissionLevel": "public"}},
		{"id": bOld, "name": "Old roadmap", "desc": "", "closed": true, "idOrganization": wsMarket, "url": "https://trello.com/b/MnOp3456/old-roadmap", "prefs": map[string]any{"permissionLevel": "org"}},
	}
	f.lists = map[string][]map[string]any{
		bInc: {
			{"id": lOpen, "name": "Open", "pos": 16384, "closed": false, "idBoard": bInc},
			{"id": lDone, "name": "Resolved", "pos": 32768.5, "closed": false, "idBoard": bInc},
			{"id": lTriage, "name": "Triage", "pos": 8192, "closed": false, "idBoard": bInc},
			{"id": lGone, "name": "Won't fix", "pos": 65536, "closed": true, "idBoard": bInc},
		},
		bCal: {{"id": lCal, "name": "Ideas", "pos": 1, "closed": false, "idBoard": bCal}},
	}
	f.labels = map[string][]map[string]any{
		bInc: {
			{"id": lblUrg, "idBoard": bInc, "name": "Urgent", "color": "red"},
			{"id": lblBug, "idBoard": bInc, "name": "Bug", "color": "orange"},
			{"id": lblBare, "idBoard": bInc, "name": "", "color": "green"},
		},
	}
	f.fields = map[string][]map[string]any{
		// The form Trello's API sends: name, pos and options at the top level.
		bInc: {
			{"id": cfSev, "idModel": bInc, "modelType": "board", "name": "Severity", "pos": 32768, "type": "number", "display": map[string]any{"cardFront": false}},
			{"id": cfPrio, "idModel": bInc, "modelType": "board", "name": "Priority", "pos": 16384, "type": "list", "display": map[string]any{"cardFront": true},
				"options": []any{
					map[string]any{"id": optLow, "idCustomField": cfPrio, "value": map[string]any{"text": "Low"}, "color": "green", "pos": 32768},
					map[string]any{"id": optHigh, "idCustomField": cfPrio, "value": map[string]any{"text": "High"}, "color": "red", "pos": 16384},
				}},
		},
		// The form Atlassian's OpenAPI document gives: name, pos and options under display.
		bData: {
			{"id": cfTier, "idModel": bData, "modelType": "board", "type": "list", "display": map[string]any{"cardFront": true, "name": "Tier", "pos": "98304,",
				"options": []any{map[string]any{"id": "8d0000000000000000000003", "idCustomField": cfTier, "value": map[string]any{"text": "Gold"}, "pos": 1}}}},
		},
	}
	f.members = map[string][]map[string]any{
		bInc: {{"id": "c00000000000000000000001", "fullName": "Ada Lovelace", "username": "ada", "email": "trap@private.example"}},
	}
	f.cards = map[string]map[string]any{
		cardOne: {"id": cardOne, "name": "Orders load failed", "idBoard": bInc, "idList": lOpen, "closed": false, "dateLastActivity": "2026-12-20T10:00:00.000Z",
			"desc": "TRAP description with a phone number 7946 0000", "idLabels": []any{lblBug, lblBare}, "due": "2026-12-24T12:00:00.000Z", "idMembers": []any{"c00000000000000000000001"},
			"customFieldItems": []any{
				map[string]any{"id": "e00000000000000000000001", "idCustomField": cfPrio, "idValue": optHigh, "idModel": cardOne, "modelType": "card"},
				map[string]any{"id": "e00000000000000000000002", "idCustomField": cfSev, "value": map[string]any{"number": "2"}, "idModel": cardOne, "modelType": "card"},
			}},
		cardTwo: {"id": cardTwo, "name": "TRAP card reported by jane@private.example", "idBoard": bInc, "idList": lGone, "closed": false, "dateLastActivity": "2026-12-20T11:00:00.000Z", "desc": "", "idLabels": []any{}, "due": nil, "customFieldItems": []any{}},
		cardCal: {"id": cardCal, "name": "Spring launch", "idBoard": bCal, "idList": lCal, "closed": false, "dateLastActivity": "2026-12-20T11:00:00.000Z", "idLabels": []any{}},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL + "/1", sleep: func(context.Context, time.Duration) error { return nil }}
}

func (f *fake) config(extra map[string]any) map[string]any {
	c := map[string]any{"api_key": testKey, "token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

// paths returns the method and path of every request, in order.
func (f *fake) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

// last returns the last request to a method and path, or nil.
func (f *fake) last(method, path string) *recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].Method == method && f.requests[i].Path == path {
			r := f.requests[i]
			return &r
		}
	}
	return nil
}

func (f *fake) board(id string) map[string]any {
	for _, b := range f.boards {
		if b["id"] == id {
			return b
		}
	}
	return nil
}

func (f *fake) list(id string) map[string]any {
	for _, ls := range f.lists {
		for _, l := range ls {
			if l["id"] == id {
				return l
			}
		}
	}
	return nil
}

// pick keeps only the named fields of an object, as fields= does.
func pick(obj map[string]any, fields string) map[string]any {
	if fields == "" || fields == "all" {
		return obj
	}
	out := map[string]any{}
	for _, k := range strings.Split(fields, ",") {
		if v, ok := obj[k]; ok {
			out[k] = v
		}
	}
	return out
}

func pickAll(objs []map[string]any, fields string) []map[string]any {
	out := []map[string]any{}
	for _, o := range objs {
		out = append(out, pick(o, fields))
	}
	return out
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/1")
	q := r.URL.Query()
	f.requests = append(f.requests, recorded{Method: r.Method, Path: path, Query: q, Auth: r.Header.Get("Authorization"), Agent: r.Header.Get("User-Agent"), URL: r.URL.String()})
	for k, v := range f.headers {
		w.Header().Set(k, v)
	}
	if f.limited > 0 {
		f.limited--
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"API_TOKEN_LIMIT_EXCEEDED","message":"Rate limit exceeded"}`))
		return
	}
	if r.Header.Get("Authorization") != fmt.Sprintf(`OAuth oauth_consumer_key="%s", oauth_token="%s"`, testKey, testToken) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	if code, ok := f.fail[path]; ok {
		http.Error(w, "unauthorized permission requested", code)
		return
	}
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func() { http.Error(w, "The requested resource was not found.", http.StatusNotFound) }
	parts := strings.Split(strings.Trim(path, "/"), "/")
	fields := q.Get("fields")
	switch {
	case r.Method == http.MethodGet && path == "/members/me/organizations":
		reply(pickAll(f.workspaces, fields))
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "organizations":
		for _, ws := range f.workspaces {
			if ws["id"] == parts[1] || ws["name"] == parts[1] {
				reply(pick(ws, fields))
				return
			}
		}
		notFound()
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "organizations" && parts[2] == "boards":
		var out []map[string]any
		for _, b := range f.boards {
			if b["idOrganization"] != parts[1] {
				continue
			}
			if q.Get("filter") == "open" && b["closed"] == true {
				continue
			}
			out = append(out, b)
		}
		reply(pickAll(out, fields))
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "boards":
		if b := f.board(parts[1]); b != nil {
			reply(pick(b, fields))
			return
		}
		notFound()
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "boards" && parts[2] == "lists":
		var out []map[string]any
		for _, l := range f.lists[parts[1]] {
			if q.Get("filter") == "open" && l["closed"] == true {
				continue
			}
			out = append(out, l)
		}
		reply(pickAll(out, fields))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "boards" && parts[2] == "labels":
		reply(pickAll(f.labels[parts[1]], fields))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "boards" && parts[2] == "customFields":
		reply(pickAll(f.fields[parts[1]], ""))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "boards" && parts[2] == "members":
		// Like Trello, the answer carries more than fullName; the plugin must drop it.
		reply(pickAll(f.members[parts[1]], ""))
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "boards" && parts[2] == "cards" && parts[3] == "open":
		var out []map[string]any
		for _, id := range []string{cardOne, cardTwo, cardCal} {
			c := f.cards[id]
			if c["idBoard"] == parts[1] && c["closed"] == false {
				o := pick(c, fields)
				if q.Get("customFieldItems") == "true" {
					o["customFieldItems"] = c["customFieldItems"]
				}
				// The trap: a description the plugin never asked for.
				o["desc"] = c["desc"]
				out = append(out, o)
			}
		}
		reply(out)
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "boards" && parts[2] == "actions":
		if f.board(parts[1]) == nil {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		reply(f.actions[parts[1]])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "lists":
		if l := f.list(parts[1]); l != nil {
			reply(pick(l, fields))
			return
		}
		notFound()
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "cards":
		if c, ok := f.cards[parts[1]]; ok {
			reply(pick(c, fields))
			return
		}
		http.Error(w, "invalid id", http.StatusBadRequest)
	case r.Method == http.MethodPost && path == "/cards":
		l := f.list(q.Get("idList"))
		if l == nil {
			http.Error(w, "invalid value for idList", http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("ac%022d", f.nextID)
		f.nextID++
		c := map[string]any{"id": id, "name": q.Get("name"), "idBoard": l["idBoard"], "idList": l["id"], "closed": false, "dateLastActivity": "2026-12-21T10:00:00.000Z", "url": "https://trello.com/c/New" + id[20:]}
		f.cards[id] = c
		reply(c)
	case r.Method == http.MethodPut && len(parts) == 2 && parts[0] == "cards":
		c, ok := f.cards[parts[1]]
		if !ok {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		if v := q.Get("closed"); v != "" {
			c["closed"] = v == "true"
		}
		if v := q.Get("idList"); v != "" {
			c["idList"] = v
		}
		c["dateLastActivity"] = fmt.Sprintf("2026-12-21T11:%02d:00.000Z", f.nextID)
		f.nextID++
		reply(c)
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "cards" && parts[2] == "actions" && parts[3] == "comments":
		f.comments = append(f.comments, q.Get("text"))
		reply(map[string]any{"id": "f00000000000000000000001", "type": "commentCard", "data": map[string]any{"text": q.Get("text")}})
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		notFound()
	}
}

func codeOf(err error) string {
	if err == nil {
		return "OK"
	}
	st, _ := status.FromError(err)
	return st.Code().String()
}
