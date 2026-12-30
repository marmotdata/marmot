package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marmotdata/marmot/internal/core/assistant/caution"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	faults "github.com/marmotdata/marmot/internal/fault"
)

// maxResponseBytes bounds what one in-process call may return. The model sees far less (maxResultRunes); this only stops a huge response from being held in memory.
const maxResponseBytes = 4 << 20

// internalBase is the host in-process requests name. They never leave the process, so it is only there to make a well-formed URL.
const internalBase = "http://marmot.internal"

// transport serves requests with the server's own handler, as the person whose sign-in it carries. Every call passes through the same authentication, permission checks, limits and audit as one from their browser; the assistant holds no access of its own.
type transport struct {
	api   http.Handler
	token string
	// own is the token that says what the person may do themselves. It is token, but for a turn held to a channel's team.
	own string
	// access answers whether the person may make a call, without making it; see SetAccess.
	access http.Handler
}

// denied reports whether the API would refuse the person this call for lack of access. Only the route's own checks run, never the call itself. A refusal that depends on the record rather than the person comes when the call is made, as does every refusal when there is nothing to ask.
func (t *transport) denied(ctx context.Context, p *preparedCall) bool {
	return t.refuses(ctx, p.method, p.target, p.body)
}

// refuses is denied for any request.
func (t *transport) refuses(ctx context.Context, method, target string, body []byte) bool {
	if t.access == nil {
		return false
	}
	res, err := (&transport{api: t.access, token: t.own}).do(ctx, method, target, body)
	return err == nil && res.Status == http.StatusForbidden
}

// missing reports whether what a change is about does not exist, such as an id the model made up or left as <MRN>. Only a plain not found counts: anything else is for the change itself to find out.
func (t *transport) missing(ctx context.Context, p *preparedCall, params map[string]string) bool {
	target := ""
	if id := strings.TrimSpace(params["id"]); id != "" && strings.HasPrefix(p.op.Path, "/api/v1/assets/") {
		target = "/api/v1/assets/" + url.PathEscape(id)
	} else if id := queryOf(p.target, "asset_id"); id != "" {
		target = "/api/v1/assets/" + url.PathEscape(id)
	} else if strings.Contains(p.op.Path, "{") && hasRead(p.op.Path) {
		target, _, _ = strings.Cut(p.target, "?")
	}
	if target == "" {
		return false
	}
	res, err := t.do(ctx, http.MethodGet, target, nil)
	return err == nil && res.Status == http.StatusNotFound
}

// queryOf is one parameter of a target's query, or empty.
func queryOf(target, name string) string {
	_, query, _ := strings.Cut(target, "?")
	q, _ := url.ParseQuery(query) //nolint:errcheck // prepare encoded it, and one that cannot be read has no parameters
	return strings.TrimSpace(q.Get(name))
}

// hasRead reports whether a path can also be read.
func hasRead(path string) bool {
	_, ops, err := Operations()
	return err == nil && slices.ContainsFunc(ops, func(op *Operation) bool { return op.Path == path && op.Method == http.MethodGet })
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.api == nil {
		return nil, errors.New("the API is not available to the assistant")
	}
	ctx, release := isolate(req.Context())
	defer release()
	r := req.Clone(ctx)
	r.Header.Del("Cookie")
	r.Header.Del("X-API-Key")
	r.Header.Set("Authorization", "Bearer "+t.token)
	r.Header.Set("User-Agent", "marmot-assistant")
	r.RequestURI = r.URL.RequestURI()
	r.RemoteAddr = "127.0.0.1:0"
	if r.Body == nil {
		r.Body = http.NoBody
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	t.api.ServeHTTP(rec, r)
	return &http.Response{
		Status:        http.StatusText(rec.status),
		StatusCode:    rec.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        rec.header,
		Body:          io.NopCloser(bytes.NewReader(rec.body.Bytes())),
		ContentLength: int64(rec.body.Len()),
		Request:       req,
	}, nil
}

// caught is a transport for a client with goroutines of its own, where nobody else would catch a panic of the server's handler.
type caught struct{ next http.RoundTripper }

func (t caught) RoundTrip(req *http.Request) (res *http.Response, err error) {
	defer faults.Caught(faults.About{"path": req.URL.Path}, "A call of the assistant to Marmot failed", func() { res, err = nil, faults.Err })
	return t.next.RoundTrip(req)
}

// isolate is the context an in-process call runs in: a new one that ends when parent does, and carries nothing else from it. The person's own request has already been authenticated, its grants resolved and its connection recorded; none of that may reach the call, which must be authenticated afresh from its token alone, as any request is. Carrying the connection's local address would also make handlers that guard against DNS rebinding, such as MCP's, read a call from no network as a browser on this machine naming another host. release frees it.
func isolate(parent context.Context) (ctx context.Context, release func()) {
	ctx, cancel := context.WithCancelCause(origin.WithAssistant(context.Background()))
	stop := context.AfterFunc(parent, func() { cancel(context.Cause(parent)) })
	return ctx, func() {
		stop()
		cancel(context.Canceled)
	}
}

// recorder is the response of an in-process call.
type recorder struct {
	header      http.Header
	status      int
	wroteHeader bool
	body        bytes.Buffer
	truncated   bool
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status, r.wroteHeader = code, true
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	if room := maxResponseBytes - r.body.Len(); len(b) > room {
		r.truncated = true
		r.body.Write(b[:max(room, 0)])
		return len(b), nil
	}
	return r.body.Write(b)
}

// Flush lets handlers that stream, such as MCP's, write as they would to a connection.
func (r *recorder) Flush() {}

// apiCall is one call to an allowed operation, as the model asked for it.
type apiCall struct {
	Operation  string            `json:"operation"`
	PathParams map[string]string `json:"path_params,omitempty"`
	Query      map[string]any    `json:"query,omitempty"`
	Body       json.RawMessage   `json:"body,omitempty"`
	Reason     string            `json:"reason,omitempty"`
}

// preparedCall is an apiCall checked against its operation: the exact request that will be sent.
type preparedCall struct {
	op     *Operation
	method string
	// target is the path with its query string.
	target string
	body   []byte
	// owner is the name of the person or team a change to who owns an asset is about, for its card.
	owner string
}

// assetIDs puts an asset's id where a call gives its MRN, read as the person, since the MRN is what a search gives first: a model refused for it told the person that "the MRN form of the lookup was refused". An MRN that finds nothing is left for prepare to refuse.
func assetIDs(ctx context.Context, t *transport, c *apiCall) {
	ops, list, err := Operations()
	if err != nil {
		return
	}
	op := lookupOperation(ops, list, c.Operation)
	if op == nil || !strings.HasPrefix(op.Path, "/api/v1/assets/") {
		return
	}
	for _, p := range op.Params {
		given, _ := c.Query[p.Name].(string)
		if p.In == "path" {
			given = c.PathParams[p.Name]
		}
		given = strings.TrimSpace(given)
		if !takesID(p) || !strings.HasPrefix(given, "mrn:") {
			continue
		}
		res, err := t.do(ctx, http.MethodGet, "/api/v1/assets/qualified-name?name="+url.QueryEscape(given), nil)
		var found struct {
			ID string `json:"id"`
		}
		if err != nil || res.Status != http.StatusOK || json.Unmarshal(res.Body, &found) != nil || found.ID == "" {
			continue
		}
		if p.In == "path" {
			c.PathParams[p.Name] = found.ID
		} else {
			c.Query[p.Name] = found.ID
		}
	}
}

// takesID reports whether a parameter is a record's id and nothing else; the few that take an MRN as well say so in their description.
func takesID(p Param) bool {
	return strings.HasSuffix(strings.ToLower(p.Name), "id") && !strings.Contains(p.Description, "MRN")
}

// prepare checks a call against the allow list and the operation's parameters and builds the request it makes. It never touches the API.
func prepare(c apiCall) (*preparedCall, error) {
	ops, list, err := Operations()
	if err != nil {
		return nil, err
	}
	op := lookupOperation(ops, list, c.Operation)
	if op == nil {
		msg := fmt.Sprintf("%q is not an operation you can call", c.Operation)
		if near := nearOperations(c.Operation); len(near) > 0 {
			msg += "; the nearest are " + strings.Join(near, ", ")
		}
		return nil, errors.New(msg + ". find_operation finds the one you need")
	}
	path := op.Path
	query := url.Values{}
	known := map[string]Param{}
	for _, p := range op.Params {
		known[p.In+":"+p.Name] = p
	}
	for _, p := range op.Params {
		if p.In != "path" {
			continue
		}
		v := strings.TrimSpace(c.PathParams[p.Name])
		if v == "" {
			return nil, fmt.Errorf("path parameter %q is required", p.Name)
		}
		// Escaping keeps a value inside its segment, but a dot segment survives it and would move the path up a level.
		if v == "." || v == ".." {
			return nil, fmt.Errorf("path parameter %q cannot be %q", p.Name, v)
		}
		// A search gives an asset's MRN first and a local model sent that as its id, so the person approved a change that then found no asset
		if strings.HasPrefix(v, "mrn:") && takesID(p) {
			return nil, fmt.Errorf("path parameter %q is an id, not an MRN: fetch the MRN and use the id it gives", p.Name)
		}
		path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(v))
	}
	for name := range c.PathParams {
		if _, ok := known["path:"+name]; !ok {
			return nil, fmt.Errorf("%s has no path parameter %q%s", op.Name, name, otherParams(op, "path"))
		}
	}
	names := make([]string, 0, len(c.Query))
	for name := range c.Query {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, ok := known["query:"+name]; !ok {
			return nil, fmt.Errorf("%s has no query parameter %q%s", op.Name, name, otherParams(op, "query"))
		}
		if v, ok := c.Query[name].(string); ok && op.Effect != EffectRead && strings.HasPrefix(strings.TrimSpace(v), "mrn:") && takesID(known["query:"+name]) {
			return nil, fmt.Errorf("query parameter %q is an id, not an MRN: fetch the MRN and use the id it gives", name)
		}
		switch v := c.Query[name].(type) {
		case []any:
			for _, item := range v {
				query.Add(name, fmt.Sprint(item))
			}
		case nil:
		default:
			query.Set(name, fmt.Sprint(v))
		}
	}
	for _, p := range op.Params {
		if p.In == "query" && p.Required && !query.Has(p.Name) {
			return nil, fmt.Errorf("query parameter %q is required", p.Name)
		}
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var body []byte
	if len(op.Body) > 0 {
		trimmed := bytes.TrimSpace(c.Body)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			trimmed = []byte("{}")
		}
		if !json.Valid(trimmed) {
			return nil, errors.New("body is not valid JSON")
		}
		// What the person approves is what runs: a body whose keys repeat, or differ only in case (which Go's decoder folds together), would show one value and apply another.
		if err := uniqueKeys(trimmed); err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}
		if err := checkBody(trimmed, op.Body); err != nil {
			return nil, fmt.Errorf("body: %w%s", err, elsewhere(op, trimmed, op.Body))
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, trimmed); err != nil {
			return nil, fmt.Errorf("body: %w", err)
		}
		body = compact.Bytes()
	} else if b := bytes.TrimSpace(c.Body); len(b) > 0 && !bytes.Equal(b, []byte("null")) && !bytes.Equal(b, []byte("{}")) {
		return nil, fmt.Errorf("%s takes no body", op.Name)
	}
	return &preparedCall{op: op, method: op.Method, target: target, body: body}, nil
}

// otherParams says which parameters an operation does take, and where, after one it does not.
func otherParams(op *Operation, in string) string {
	var here, there []string
	for _, p := range op.Params {
		if p.In == in {
			here = append(here, p.Name)
		} else {
			there = append(there, p.Name)
		}
	}
	other := map[string]string{"path": "query", "query": "path_params"}[in]
	switch {
	case len(here) > 0:
		return "; it takes " + strings.Join(here, ", ")
	case len(there) > 0:
		return "; it takes " + strings.Join(there, ", ") + " in " + other
	}
	return ""
}

// uniqueKeys refuses JSON in which an object names a key twice, counting keys that differ only in letter case as the same.
func uniqueKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("reading JSON: %w", err)
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return fmt.Errorf("reading JSON: %w", err)
				}
				name, _ := key.(string)
				folded := strings.ToLower(name)
				if seen[folded] {
					return fmt.Errorf("the key %q appears more than once", name)
				}
				seen[folded] = true
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		case json.Delim('['):
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		}
		return nil
	}
	return walk()
}

// apiResult is what an in-process call answered.
type apiResult struct {
	Status int
	Body   []byte
}

// do sends a prepared call as the person the transport carries.
func (t *transport) do(ctx context.Context, method, target string, body []byte) (*apiResult, error) {
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, internalBase+target, reader)
	if err != nil {
		return nil, fmt.Errorf("building the request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // an in-memory body
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading the response: %w", err)
	}
	return &apiResult{Status: resp.StatusCode, Body: out}, nil
}

// catalogTools are the MCP tools the assistant reads the catalog with. They answer in compact text written for a model, which the raw API does not. Only these, and only while the server marks them read-only: MCP's own changes are previewed by the model, and the assistant's changes go through the person's approval instead.
var catalogTools = map[string]bool{
	"search":                 true,
	"fetch":                  true,
	"get_lineage":            true,
	"answer":                 true,
	"search_knowledge":       true,
	"read_knowledge":         true,
	"get_my_attention":       true,
	"list_queryable_sources": true,
	"query_data":             true,
}

// catalog is an MCP session with the server's own MCP endpoint, as the person.
type catalog struct {
	session *mcpsdk.ClientSession
	tools   []*mcpsdk.Tool
}

// openCatalog connects to the MCP endpoint in process. It fails soft: a conversation without catalog tools still has the API.
func openCatalog(ctx context.Context, t *transport) (*catalog, error) {
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "marmot-assistant", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             internalBase + "/api/v1/mcp",
		HTTPClient:           &http.Client{Transport: caught{t}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("connecting to the catalog: %w", err)
	}
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		_ = session.Close() //nolint:errcheck // already failing
		return nil, fmt.Errorf("listing catalog tools: %w", err)
	}
	c := &catalog{session: session}
	for _, tool := range list.Tools {
		if catalogTools[tool.Name] && tool.Annotations != nil && tool.Annotations.ReadOnlyHint {
			c.tools = append(c.tools, tool)
		}
	}
	sort.Slice(c.tools, func(i, j int) bool { return c.tools[i].Name < c.tools[j].Name })
	return c, nil
}

func (c *catalog) has(name string) bool {
	if c == nil {
		return false
	}
	for _, t := range c.tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// call runs a catalog tool and returns its text.
func (c *catalog) call(ctx context.Context, name string, input json.RawMessage) (string, bool, error) {
	text, _, _, isErr, err := c.callFull(ctx, name, input)
	return text, isErr, err
}

// callFull runs a catalog tool and returns its text and, where the tool gives one, its structured result, which says what the text says in words a check can rely on, and what Marmot says beside it of what was read.
func (c *catalog) callFull(ctx context.Context, name string, input json.RawMessage) (string, any, aside, bool, error) {
	var args map[string]any
	if len(bytes.TrimSpace(input)) > 0 {
		if err := json.Unmarshal(input, &args); err != nil {
			return "", nil, aside{}, true, fmt.Errorf("input is not a JSON object: %w", err)
		}
	}
	res, err := c.session.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", nil, aside{}, true, fmt.Errorf("calling %s: %w", name, err)
	}
	var b strings.Builder
	for _, content := range res.Content {
		if text, ok := content.(*mcpsdk.TextContent); ok {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(text.Text)
		}
	}
	return b.String(), res.StructuredContent, asideOf(res.Meta), res.IsError, nil
}

// aside is what Marmot's own metadata says with an answer.
type aside struct {
	cautions spoken
	// page is where the person can put right what stopped the call.
	page origin.Page
}

func asideOf(meta mcpsdk.Meta) aside {
	out := aside{cautions: besideCautions(meta[caution.Key])}
	if raw, err := json.Marshal(meta[origin.PageKey]); err == nil {
		_ = json.Unmarshal(raw, &out.page) //nolint:errcheck // an answer without a page is one without a button
	}
	return out
}

func (c *catalog) close() {
	if c != nil && c.session != nil {
		_ = c.session.Close() //nolint:errcheck // nothing to do about a session that did not close
	}
}
