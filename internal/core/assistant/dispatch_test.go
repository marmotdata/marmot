package assistant

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

type searchIn struct {
	Query string `json:"query"`
}

// The catalog is the server's own MCP endpoint, reached in process as the person, the way Marmot serves it: stateless streamable HTTP.
func TestTheCatalogIsTheServersOwnMCPEndpoint(t *testing.T) {
	var sawAuth string
	var sawAssistant bool
	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "marmot-catalog", Version: "test"}, nil)
	readOnly := &mcpsdk.ToolAnnotations{ReadOnlyHint: true}
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "search", Description: "Search Marmot.", Annotations: readOnly},
		func(_ context.Context, _ *mcpsdk.CallToolRequest, in searchIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "found " + in.Query}}}, nil, nil
		})
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "update_entity", Description: "Change metadata.", Annotations: &mcpsdk.ToolAnnotations{}},
		func(context.Context, *mcpsdk.CallToolRequest, searchIn) (*mcpsdk.CallToolResult, any, error) {
			t.Error("a catalog write was called")
			return &mcpsdk.CallToolResult{}, nil, nil
		})
	// A tool not on the list, even read-only, is not offered.
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "discover_data", Description: "Older.", Annotations: readOnly},
		func(context.Context, *mcpsdk.CallToolRequest, searchIn) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{}, nil, nil
		})
	handler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return server }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/mcp", func(w http.ResponseWriter, r *http.Request) {
		sawAuth, sawAssistant = r.Header.Get("Authorization"), origin.IsAssistant(r.Context())
		handler.ServeHTTP(w, r)
	})

	// The turn runs inside the person's request, whose context names the connection it came in on: here, a browser on this machine.
	ctx := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080})
	cat, err := openCatalog(ctx, &transport{api: mux, token: "alice-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer cat.close()
	if len(cat.tools) != 1 || cat.tools[0].Name != "search" || cat.has("update_entity") || cat.has("discover_data") {
		t.Fatalf("tools = %v", cat.tools)
	}
	defs := catalogDefs(cat)
	if len(defs) != 1 || defs[0].Schema["query"] == nil {
		t.Fatalf("defs = %+v", defs)
	}
	text, isErr, err := cat.call(ctx, "search", json.RawMessage(`{"query":"orders"}`))
	if err != nil || isErr || text != "found orders" {
		t.Fatalf("call = %q %v %v", text, isErr, err)
	}
	if sawAuth != "Bearer alice-token" || !sawAssistant {
		t.Errorf("the catalog was reached as %q, marked %v", sawAuth, sawAssistant)
	}
}

func TestTheTransportCarriesOnlyThePersonsSignIn(t *testing.T) {
	var got http.Header
	tr := &transport{api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusTeapot)
	}), token: "alice-token"}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, internalBase+"/api/v1/x", nil)
	req.Header.Set("Cookie", "session=other")
	req.Header.Set("X-API-Key", "someone-else")
	req.Header.Set("Authorization", "Bearer someone-else")
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot || got.Get("Authorization") != "Bearer alice-token" || got.Get("Cookie") != "" || got.Get("X-API-Key") != "" {
		t.Fatalf("status %d, headers %v", resp.StatusCode, got)
	}
	if _, err := (&transport{token: "t"}).RoundTrip(req); err == nil {
		t.Error("a transport with no API answered")
	}
}

type parentKey struct{}

// An in-process call is authenticated from its token alone: nothing the person's own request resolved (who they are, their grants, the connection it came on) reaches it, and it ends when that request ends.
func TestAnInProcessCallInheritsNothingButCancellation(t *testing.T) {
	var (
		sawValue, sawLocal bool
		inner              context.Context
	)
	tr := &transport{api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawValue = r.Context().Value(parentKey{}) != nil
		sawLocal = r.Context().Value(http.LocalAddrContextKey) != nil
		inner = r.Context()
		if !origin.IsAssistant(r.Context()) {
			t.Error("the call is not marked as the assistant's")
		}
	}), token: "t"}
	parent, cancel := context.WithCancel(context.WithValue(context.Background(), parentKey{}, "alice's resolved grants"))
	parent = context.WithValue(parent, http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080})
	if _, err := tr.do(parent, http.MethodGet, "/api/v1/x", nil); err != nil {
		t.Fatal(err)
	}
	if sawValue || sawLocal {
		t.Fatalf("the call inherited the person's request: value %v, local address %v", sawValue, sawLocal)
	}
	if inner.Err() == nil {
		t.Error("the call's context outlived the call")
	}

	// A call still running when the person goes away is cancelled.
	ctx, release := isolate(parent)
	defer release()
	cancel()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("cancelling the person's request did not reach the call")
	}
}

// A search gives an asset's MRN first, so a call that gives it for the id is made with the id, and one that finds nothing is refused as before.
func TestAnMRNGivenForAnAssetsIDIsLookedUp(t *testing.T) {
	tr := &transport{api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/assets/qualified-name" || r.URL.Query().Get("name") != "mrn://asset/table/postgresql/clinic.public.pets" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"id":"p1"}`)
	})}
	for mrn, want := range map[string]string{"mrn://asset/table/postgresql/clinic.public.pets": "p1", "mrn://asset/table/postgresql/none": "mrn://asset/table/postgresql/none"} {
		read := apiCall{Operation: "getAssetsID", PathParams: map[string]string{"id": mrn}}
		change := apiCall{Operation: opAddOwner, Query: map[string]any{"asset_id": mrn}}
		assetIDs(t.Context(), tr, &read)
		assetIDs(t.Context(), tr, &change)
		if read.PathParams["id"] != want || change.Query["asset_id"] != want {
			t.Errorf("%s: %v and %v", mrn, read.PathParams, change.Query)
		}
		if _, err := prepare(read); (err == nil) != (want == "p1") {
			t.Errorf("%s: %v", mrn, err)
		}
	}
}
