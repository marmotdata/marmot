package outline

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testKey        = "ol_api_testkey0000000000000000000000000000000"
	testCollection = "3f1c2b8e-5d4a-4c1e-9b7f-2a6d8e0c4b91"
	otherColl      = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	docRunbooks    = "8016df10-20fb-44ae-b3ba-e3937006ba61"
	docOrders      = "8332ef42-fdcc-4f72-8d42-f70b402b74e1"
	docDraft       = "191898a7-0ae9-49cc-9999-92912aa7b88a"
	docOther       = "5b6c7d8e-9f0a-4b1c-8d2e-3f4a5b6c7d8e"
	testGroup      = "e73e26d4-ef72-43a4-b949-a8cfc8bf7d4c"
	revOld         = "a1cf0478-6ceb-4a60-8eb7-d72aad1b55fd"
	revCurrent     = "b2d01589-7dfc-4b71-9fc8-e83bbe2c66ae"
)

// call is one request the fake received.
type call struct {
	Method string
	Body   map[string]any
	Agent  string
}

// fake is Outline's RPC API: each method answers from a handler, with the shapes Outline 1.13 returns.
type fake struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	handlers map[string]func(body map[string]any) (int, any)
	calls    []call
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, handlers: map[string]func(map[string]any) (int, any){}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"ok":false,"error":"authentication_required","status":401,"message":"Authentication required"}`)
			return
		}
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.calls = append(f.calls, call{Method: method, Body: body, Agent: r.Header.Get("User-Agent")})
		h := f.handlers[method]
		f.mu.Unlock()
		if h == nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"ok":false,"error":"not_found","status":404,"message":"Resource not found"}`)
			return
		}
		code, out := h(body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if s, ok := out.(string); ok {
			_, _ = io.WriteString(w, s)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(f.srv.Close)
	f.handle("collections.info", func(body map[string]any) (int, any) {
		switch body["id"] {
		case testCollection:
			return 200, map[string]any{"data": collectionData(testCollection, "mqbfccA6uV", "Engineering")}
		case otherColl:
			return 200, map[string]any{"data": collectionData(otherColl, "zzbfccA6uV", "Archive")}
		}
		return 404, `{"ok":false,"error":"not_found","status":404}`
	})
	return f
}

// on answers a method with data, wrapped as Outline wraps it.
func (f *fake) on(method string, data any) {
	f.handle(method, func(map[string]any) (int, any) { return 200, map[string]any{"ok": true, "status": 200, "data": data} })
}

func (f *fake) handle(method string, h func(body map[string]any) (int, any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[method] = h
}

func (f *fake) callsTo(method string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *fake) source() *Source { return &Source{noSleep: true} }

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	raw := pluginsdk.RawConfig{"url": f.srv.URL, "api_key": testKey}
	for k, v := range extra {
		raw[k] = v
	}
	return raw
}

func person(id, name string) map[string]any {
	// Outline embeds the email too; the plugin must not keep it.
	return map[string]any{"id": id, "name": name, "email": strings.ToLower(strings.ReplaceAll(name, " ", ".")) + "@example.com", "avatarUrl": "https://example.com/a.png", "role": "member"}
}

func doc(id, urlID, title, text, collection, parent string, published bool) map[string]any {
	d := map[string]any{
		"id": id, "urlId": urlID, "title": title, "text": text,
		"url": "/doc/" + strings.ToLower(strings.ReplaceAll(title, " ", "-")) + "-" + urlID, "path": "/doc/" + strings.ToLower(strings.ReplaceAll(title, " ", "-")) + "-" + urlID,
		"collectionId": collection, "parentDocumentId": nil, "revision": 3,
		"createdAt": "2026-11-01T10:00:00.000Z", "updatedAt": "2026-11-02T10:00:00.000Z",
		"publishedAt": nil, "archivedAt": nil, "deletedAt": nil,
		"createdBy":       person("22222222-2222-4222-8222-222222222222", "Ada Lovelace"),
		"updatedBy":       person("33333333-3333-4333-8333-333333333333", "Grace Hopper"),
		"popularityScore": 7, "collaboratorIds": []string{"22222222-2222-4222-8222-222222222222"},
	}
	if parent != "" {
		d["parentDocumentId"] = parent
	}
	if published {
		d["publishedAt"] = "2026-11-01T10:00:01.000Z"
	}
	return d
}

func collectionData(id, urlID, name string) map[string]any {
	return map[string]any{
		"id": id, "urlId": urlID, "url": "/collection/" + strings.ToLower(name) + "-" + urlID, "name": name,
		"description": "How we build things", "icon": "code", "permission": "read", "sharing": true,
		"createdAt": "2026-10-01T09:00:00.000Z", "updatedAt": "2026-10-01T09:00:00.000Z", "archivedAt": nil, "deletedAt": nil,
	}
}

// workspaceFake serves a workspace: Engineering holds Runbooks, Orders pipeline nested under it and linking to it, and a draft; Archive is a second collection with one document.
func workspaceFake(t *testing.T) *fake {
	f := newFake(t)
	f.on("auth.info", map[string]any{"user": person("33333333-3333-4333-8333-333333333333", "Grace Hopper"), "team": map[string]any{"id": "11111111-1111-4111-8111-111111111111", "name": "Acme", "url": "https://wiki.example.com"}})
	f.on("collections.list", []any{collectionData(testCollection, "mqbfccA6uV", "Engineering"), collectionData(otherColl, "zzbfccA6uV", "Archive")})
	f.handle("documents.list", func(body map[string]any) (int, any) {
		var data []any
		switch body["collectionId"] {
		case testCollection:
			data = []any{
				doc(docRunbooks, "G2v2O8dXUF", "Runbooks", "Top runbooks", testCollection, "", true),
				doc(docOrders, "Z41UmY20ku", "Orders pipeline", "See [Runbooks](/doc/runbooks-G2v2O8dXUF), [again](http://other.example.com/doc/runbooks-G2v2O8dXUF) and [elsewhere](https://example.com).", testCollection, docRunbooks, true),
				doc(docDraft, "wHd1h8JZ7g", "My draft", "draft", testCollection, "", false),
			}
		case otherColl:
			// Old notes links to Orders pipeline by its address on the workspace's own host.
			data = []any{doc(docOther, "Q1w2E3r4T5", "Old notes", "", otherColl, "", true)}
			data[0].(map[string]any)["text"] = "[orders](https://wiki.example.com/doc/orders-pipeline-Z41UmY20ku)"
		}
		return 200, map[string]any{"ok": true, "data": data, "pagination": map[string]any{"offset": body["offset"], "limit": body["limit"]}}
	})
	f.on("groups.list", map[string]any{"groups": []any{map[string]any{"id": testGroup, "name": "Data team", "description": "Owns the warehouse", "memberCount": 4, "createdAt": "2026-10-02T09:00:00.000Z"}}, "groupMemberships": []any{}})
	return f
}
