//go:build e2e

package core

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// mcpClient speaks JSON-RPC to Marmot's MCP server over the Streamable HTTP transport with the target's credentials. The server is stateless, so every call is one POST whose answer is either JSON or a short event stream.
type mcpClient struct {
	c      *harness.Client
	http   *http.Client
	nextID int
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func newMCP(c *harness.Client) *mcpClient {
	return &mcpClient{c: c, http: &http.Client{Timeout: 60 * time.Second}}
}

// call sends one request and decodes its result into out, failing the test on a transport error or a JSON-RPC error.
func (m *mcpClient) call(t *testing.T, method string, params any, out any) {
	t.Helper()
	if e := m.callErr(t, method, params, out); e != nil {
		t.Fatalf("MCP %s: JSON-RPC error %d: %s", method, e.Code, e.Message)
	}
}

func (m *mcpClient) callErr(t *testing.T, method string, params any, out any) *rpcError {
	t.Helper()
	m.nextID++
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.nextID, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, m.c.T.URL+"/api/v1/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if m.c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+m.c.Token)
	} else {
		req.Header.Set("X-API-Key", m.c.T.APIKey)
	}
	resp, err := m.http.Do(req)
	if err != nil {
		t.Fatalf("MCP %s: %v", method, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("MCP %s: HTTP %d: %s", method, resp.StatusCode, raw)
	}
	payload := raw
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		payload = nil
		sc := bufio.NewScanner(bytes.NewReader(raw))
		sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				payload = []byte(d)
			}
		}
		if payload == nil {
			t.Fatalf("MCP %s: event stream had no data line: %s", method, raw)
		}
	}
	var env struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(payload, &env); err != nil {
		t.Fatalf("MCP %s: decoding %s: %v", method, payload, err)
	}
	if env.ID != m.nextID {
		t.Fatalf("MCP %s: answer has id %d, want %d", method, env.ID, m.nextID)
	}
	if env.Error != nil {
		return env.Error
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			t.Fatalf("MCP %s: decoding result %s: %v", method, env.Result, err)
		}
	}
	return nil
}

type toolResult struct {
	IsError           bool            `json:"isError"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	Content           []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (r *toolResult) text() string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// tool calls a tool and returns its result; a tool-level failure is returned for the caller to judge, a protocol failure fails the test.
func (m *mcpClient) tool(t *testing.T, name string, args map[string]any) *toolResult {
	t.Helper()
	var r toolResult
	m.call(t, "tools/call", map[string]any{"name": name, "arguments": args}, &r)
	return &r
}

// toolOK calls a tool and fails the test when it reports an error.
func (m *mcpClient) toolOK(t *testing.T, name string, args map[string]any) *toolResult {
	t.Helper()
	r := m.tool(t, name, args)
	if r.IsError {
		t.Fatalf("tool %s %v failed: %s", name, args, r.text())
	}
	return r
}

// TestMCPInitializeAndTools checks the handshake and that an admin is offered every read and write tool with the right read-only hints.
func TestMCPInitializeAndTools(t *testing.T) {
	m := newMCP(harness.NewClient(t))
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
		Capabilities struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
		Instructions string `json:"instructions"`
	}
	m.call(t, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "marmot-e2e", "version": "1"}}, &init)
	if init.ServerInfo.Name != "marmot-catalog" || init.ProtocolVersion == "" || init.Capabilities.Tools == nil {
		t.Errorf("initialize returned server %q protocol %q tools capability %v", init.ServerInfo.Name, init.ProtocolVersion, init.Capabilities.Tools != nil)
	}
	if !strings.Contains(init.Instructions, "update_entity and create_knowledge preview first") {
		t.Errorf("an admin's instructions do not explain the preview step: %q", init.Instructions)
	}

	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	m.call(t, "tools/list", map[string]any{}, &list)
	readOnly := map[string]bool{}
	for _, tl := range list.Tools {
		readOnly[tl.Name] = tl.Annotations.ReadOnlyHint
	}
	for _, name := range []string{"search", "fetch", "get_lineage", "search_knowledge", "read_knowledge", "discover_data", "find_ownership", "lookup_term", "explore_data_products", "explore_teams", "trace_lineage", "get_runs"} {
		if ro, ok := readOnly[name]; !ok || !ro {
			t.Errorf("read tool %s: listed %v, readOnlyHint %v", name, ok, ro)
		}
	}
	for _, name := range []string{"update_entity", "create_knowledge", "update_documentation", "manage_tags", "manage_owners"} {
		if ro, ok := readOnly[name]; !ok || ro {
			t.Errorf("write tool %s: listed %v, readOnlyHint %v", name, ok, ro)
		}
	}

	// An unknown tool may be refused as a JSON-RPC error or as a tool error; either is fine, success is not.
	var unknown toolResult
	if e := m.callErr(t, "tools/call", map[string]any{"name": "no_such_tool", "arguments": map[string]any{}}, &unknown); e == nil && !unknown.IsError {
		t.Error("calling an unknown tool succeeded")
	}
}

// TestMCPReadTools reads assets the test made through search, fetch and get_lineage.
func TestMCPReadTools(t *testing.T) {
	c := harness.NewClient(t)
	m := newMCP(c)
	word := uniq("mcpreadqx")
	up := createAsset(t, c, map[string]any{"name": word + "_orders", "type": "Table", "providers": []string{"E2E"}, "description": "Orders placed " + word})
	down := createAsset(t, c, map[string]any{"name": word + "_revenue", "type": "Dashboard", "providers": []string{"E2E"}})
	c.JSON(t, http.MethodPost, "/api/v1/lineage/direct", map[string]any{"source": *up.MRN, "target": *down.MRN, "type": "DIRECT"}, http.StatusOK, nil)

	var found struct {
		Results []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Kind  string `json:"kind"`
		} `json:"results"`
		Total int `json:"total"`
	}
	r := m.toolOK(t, "search", map[string]any{"query": word})
	if err := json.Unmarshal(r.StructuredContent, &found); err != nil {
		t.Fatalf("search structured content: %v: %s", err, r.StructuredContent)
	}
	var got []string
	for _, res := range found.Results {
		got = append(got, res.ID)
	}
	if !slices.Equal(sorted(got), sorted([]string{*up.MRN, *down.MRN})) {
		t.Errorf("MCP search for %s found %v, want both assets", word, got)
	}

	r = m.toolOK(t, "search", map[string]any{"query": word, "types": []string{"Dashboard"}})
	found.Results = nil
	_ = json.Unmarshal(r.StructuredContent, &found)
	if len(found.Results) != 1 || found.Results[0].ID != *down.MRN {
		t.Errorf("MCP search narrowed to Dashboard found %+v", found.Results)
	}

	r = m.toolOK(t, "fetch", map[string]any{"id": *up.MRN})
	if txt := r.text(); !strings.Contains(txt, word+"_orders") || !strings.Contains(txt, "Orders placed "+word) {
		t.Errorf("fetch of %s does not show its name and description:\n%s", *up.MRN, txt)
	}
	missing := "mrn://asset/table/e2e/" + word + "_missing"
	r = m.tool(t, "fetch", map[string]any{"id": missing})
	if txt := r.text(); strings.Contains(txt, word+"_orders") {
		t.Errorf("fetch of an unknown MRN returned another asset:\n%s", txt)
	}
	var notFound struct {
		Items    []json.RawMessage `json:"items"`
		NotFound []string          `json:"not_found"`
	}
	if err := json.Unmarshal(r.StructuredContent, &notFound); err != nil {
		t.Errorf("fetch of an unknown MRN: structured content: %v: %s", err, r.StructuredContent)
	}
	if !r.IsError || len(notFound.Items) != 0 || !slices.Equal(notFound.NotFound, []string{missing}) {
		t.Errorf("fetch of an unknown MRN = isError %v items %d not_found %v, want an error with no items and not_found [%s]", r.IsError, len(notFound.Items), notFound.NotFound, missing)
	}

	var lin struct {
		Nodes []struct {
			ID        string `json:"id"`
			Direction string `json:"direction"`
			Hops      int    `json:"hops"`
		} `json:"nodes"`
	}
	r = m.toolOK(t, "get_lineage", map[string]any{"id": *up.MRN, "direction": "downstream", "depth": 2})
	if err := json.Unmarshal(r.StructuredContent, &lin); err != nil {
		t.Fatalf("get_lineage structured content: %v: %s", err, r.StructuredContent)
	}
	var downstream []string
	for _, n := range lin.Nodes {
		if n.ID != *up.MRN {
			downstream = append(downstream, fmt.Sprintf("%s:%s:%d", n.ID, n.Direction, n.Hops))
		}
	}
	if want := []string{*down.MRN + ":downstream:1"}; !slices.Equal(downstream, want) {
		t.Errorf("get_lineage downstream of %s = %v, want %v", *up.MRN, downstream, want)
	}
}

var previewIDLine = regexp.MustCompile(`"preview_id":\s*"([^"]+)"`)

// TestMCPUpdateEntity previews a change to an asset and a glossary term, checks the preview and every refused apply leave Marmot unchanged, then applies with the preview_id and checks the change landed.
func TestMCPUpdateEntity(t *testing.T) {
	c := harness.NewClient(t)
	m := newMCP(c)
	word := uniq("mcpupdqx")
	a := createAsset(t, c, map[string]any{"name": word + "_orders", "type": "Table", "providers": []string{"E2E"}, "tags": []string{"keep"}})
	var team struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/teams", map[string]any{"name": word + "-team"}, http.StatusCreated, &team)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/teams/"+team.ID, nil) })
	var term struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/glossary/", map[string]any{"name": word + " order", "definition": "A purchase."}, http.StatusCreated, &term)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/glossary/"+term.ID, nil) })

	args := map[string]any{
		"id": *a.MRN, "documentation": "Every order " + word, "add_tags": []string{"gold"}, "remove_tags": []string{"keep"},
		"add_owners": []string{word + "-team"}, "add_terms": []string{word + " order"},
	}
	before := assetState(t, c, a.ID)

	var preview struct {
		Applied   bool     `json:"applied"`
		PreviewID string   `json:"preview_id"`
		Changes   []string `json:"changes"`
	}
	r := m.toolOK(t, "update_entity", args)
	if err := json.Unmarshal(r.StructuredContent, &preview); err != nil {
		t.Fatalf("update_entity preview structured content: %v: %s", err, r.StructuredContent)
	}
	if preview.Applied || preview.PreviewID == "" || len(preview.Changes) != 5 {
		t.Errorf("preview = applied %v preview_id %q changes %v, want unapplied with a preview_id and 5 changes", preview.Applied, preview.PreviewID, preview.Changes)
	}
	if after := assetState(t, c, a.ID); after != before {
		t.Errorf("a preview changed the asset:\nbefore %s\nafter  %s", before, after)
	}

	// A forged id and an id for different arguments are refused and change nothing.
	forged := copyArgs(args, "preview_id", preview.PreviewID[:len(preview.PreviewID)-2]+"xx")
	other := copyArgs(args, "preview_id", preview.PreviewID)
	other["add_tags"] = []string{"platinum"}
	for name, bad := range map[string]map[string]any{"forged": forged, "different arguments": other} {
		if r := m.tool(t, "update_entity", bad); !r.IsError {
			t.Errorf("update_entity with a %s preview_id was not refused: %s", name, r.text())
		}
		if after := assetState(t, c, a.ID); after != before {
			t.Errorf("update_entity with a %s preview_id changed the asset:\nbefore %s\nafter  %s", name, before, after)
		}
	}

	// The same preview_id and arguments sent by another caller, even another admin, are refused: a preview belongs to whoever asked for it.
	if r := newMCP(otherAdmin(t, c, word)).tool(t, "update_entity", copyArgs(args, "preview_id", preview.PreviewID)); !r.IsError {
		t.Errorf("update_entity with another caller's preview_id was not refused: %s", r.text())
	}
	if after := assetState(t, c, a.ID); after != before {
		t.Errorf("update_entity with another caller's preview_id changed the asset:\nbefore %s\nafter  %s", before, after)
	}

	var done struct {
		Applied bool `json:"applied"`
	}
	r = m.toolOK(t, "update_entity", copyArgs(args, "preview_id", preview.PreviewID))
	_ = json.Unmarshal(r.StructuredContent, &done)
	if !done.Applied {
		t.Errorf("apply with the preview_id did not apply: %s", r.text())
	}
	want := fmt.Sprintf("doc=%q tags=[gold] owners=[team:%s] terms=[%s]", "Every order "+word, team.ID, term.ID)
	if after := assetState(t, c, a.ID); after != want {
		t.Errorf("after apply the asset is\n  %s\nwant\n  %s", after, want)
	}

	// The asset changed, so the old preview no longer applies even with the same arguments.
	if r := m.tool(t, "update_entity", copyArgs(args, "preview_id", preview.PreviewID)); !r.IsError && !strings.HasPrefix(r.text(), "Nothing to change") {
		t.Errorf("replaying a spent preview_id was accepted: %s", r.text())
	}

	termArgs := map[string]any{"id": "term:" + term.ID, "definition": "A purchase " + word}
	r = m.toolOK(t, "update_entity", termArgs)
	_ = json.Unmarshal(r.StructuredContent, &preview)
	if def := termDefinition(t, c, term.ID); def != "A purchase." {
		t.Errorf("a term preview changed the definition to %q", def)
	}
	m.toolOK(t, "update_entity", copyArgs(termArgs, "preview_id", preview.PreviewID))
	if def := termDefinition(t, c, term.ID); def != "A purchase "+word {
		t.Errorf("after apply the term's definition is %q", def)
	}
}

// TestMCPConfirmTools checks the older confirm-style write tools: without confirm they change nothing, with confirm true they write.
func TestMCPConfirmTools(t *testing.T) {
	c := harness.NewClient(t)
	m := newMCP(c)
	word := uniq("mcpconfqx")
	a := createAsset(t, c, map[string]any{"name": word + "_orders", "type": "Table", "providers": []string{"E2E"}})
	var team struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/teams", map[string]any{"name": word + "-team"}, http.StatusCreated, &team)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/teams/"+team.ID, nil) })

	steps := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"update_documentation", map[string]any{"id": *a.MRN, "documentation": "Docs " + word}, fmt.Sprintf("doc=%q tags=[] owners=[] terms=[]", "Docs "+word)},
		{"manage_tags", map[string]any{"id": *a.MRN, "add_tags": []string{"silver"}}, fmt.Sprintf("doc=%q tags=[silver] owners=[] terms=[]", "Docs "+word)},
		{"manage_owners", map[string]any{"id": *a.MRN, "action": "add", "owner_type": "team", "owner": word + "-team"}, fmt.Sprintf("doc=%q tags=[silver] owners=[team:%s] terms=[]", "Docs "+word, team.ID)},
		{"manage_tags", map[string]any{"id": *a.MRN, "remove_tags": []string{"silver"}}, fmt.Sprintf("doc=%q tags=[] owners=[team:%s] terms=[]", "Docs "+word, team.ID)},
	}
	for _, s := range steps {
		before := assetState(t, c, a.ID)
		r := m.toolOK(t, s.tool, s.args)
		if !strings.Contains(r.text(), "Nothing has changed yet") {
			t.Errorf("%s without confirm did not answer with a preview: %s", s.tool, r.text())
		}
		if after := assetState(t, c, a.ID); after != before {
			t.Errorf("%s without confirm changed the asset:\nbefore %s\nafter  %s", s.tool, before, after)
		}
		m.toolOK(t, s.tool, copyArgs(s.args, "confirm", true))
		if after := assetState(t, c, a.ID); after != s.want {
			t.Errorf("%s with confirm left the asset as\n  %s\nwant\n  %s", s.tool, after, s.want)
		}
	}
}

// TestMCPCreateKnowledge previews a runbook, checks nothing was saved, saves it with the preview_id and reads the draft back.
func TestMCPCreateKnowledge(t *testing.T) {
	c := harness.NewClient(t)
	m := newMCP(c)
	word := uniq("mcpkbqx")
	args := map[string]any{
		"kind": "runbook", "title": "Restart the " + word + " loader", "summary": "How to restart the loader when it stalls.",
		"writeup": "1. Check the queue.\n2. Restart the loader.",
	}
	r := m.toolOK(t, "create_knowledge", args)
	match := previewIDLine.FindStringSubmatch(r.text())
	if !strings.HasPrefix(r.text(), "Preview only. Nothing has been saved.") || match == nil {
		t.Fatalf("create_knowledge without preview_id did not return a preview with an id:\n%s", r.text())
	}
	if got := search(t, c, "q", word, "limit", "20"); len(got) != 0 {
		t.Errorf("after a preview, search for %s finds %v", word, ids(got))
	}

	changed := copyArgs(args, "preview_id", match[1])
	changed["summary"] = "Something else."
	r = m.toolOK(t, "create_knowledge", changed)
	if !strings.HasPrefix(r.text(), "Nothing was saved.") {
		t.Errorf("create_knowledge with a preview_id for other content did not refuse: %s", r.text())
	}
	if got := search(t, c, "q", word, "limit", "20"); len(got) != 0 {
		t.Errorf("after a refused save, search for %s finds %v", word, ids(got))
	}

	r = m.toolOK(t, "create_knowledge", copyArgs(args, "preview_id", match[1]))
	saved := regexp.MustCompile(`\(id ([0-9a-f-]{36})\)`).FindStringSubmatch(r.text())
	if !strings.HasPrefix(r.text(), "Saved ") || saved == nil {
		t.Fatalf("create_knowledge with the preview_id did not save: %s", r.text())
	}
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+saved[1], nil) })
	got := c.Asset(t, saved[1])
	if deref(got.Name) != "Restart the "+word+" loader" {
		t.Errorf("saved entry is named %q", deref(got.Name))
	}
	r2 := c.Do(t, http.MethodGet, "/api/v1/knowledge/entries/"+saved[1], nil)
	var entry struct {
		Status string `json:"status"`
		Kind   string `json:"kind"`
	}
	if r2.Status != http.StatusOK {
		t.Fatalf("reading the saved entry: %d %s", r2.Status, r2.Body)
	}
	r2.Decode(t, &entry)
	if entry.Status != "draft" || entry.Kind != "runbook" {
		t.Errorf("saved entry is kind %q status %q, want a draft runbook: %s", entry.Kind, entry.Status, r2.Body)
	}
}

func copyArgs(in map[string]any, k string, v any) map[string]any {
	out := make(map[string]any, len(in)+1)
	for key, val := range in {
		out[key] = val
	}
	out[k] = v
	return out
}

// assetState is the part of an asset the MCP write tools change, read through the REST API, as one comparable line.
func assetState(t *testing.T, c *harness.Client, id string) string {
	t.Helper()
	var a struct {
		UserDescription *string  `json:"user_description"`
		Tags            []string `json:"tags"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/"+id, nil, http.StatusOK, &a)
	var owners struct {
		Owners []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"owners"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/owners/"+harness.Q("asset_id", id), nil, http.StatusOK, &owners)
	var os []string
	for _, o := range owners.Owners {
		os = append(os, o.Type+":"+o.ID)
	}
	var terms []struct {
		TermID string `json:"term_id"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/terms/"+id, nil, http.StatusOK, &terms)
	var ts []string
	for _, x := range terms {
		ts = append(ts, x.TermID)
	}
	return fmt.Sprintf("doc=%q tags=%v owners=%v terms=%v", deref(a.UserDescription), sorted(a.Tags), sorted(os), sorted(ts))
}

func termDefinition(t *testing.T, c *harness.Client, id string) string {
	t.Helper()
	var term struct {
		Definition string `json:"definition"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/glossary/"+id, nil, http.StatusOK, &term)
	return term.Definition
}
