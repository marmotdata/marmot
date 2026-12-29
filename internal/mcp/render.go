package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/caution"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/marmotdata/plugin-sdk/mrn"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every tool answer is plain Markdown built from these helpers, so identifiers, links, next steps and errors read the same way whichever tool produced them.

// Response budgets keep one answer well under the 10,000-token size Claude Code warns about; longer content says what was left out and how to ask for it.
const (
	cardBudget = 24000
	// assistantBudget is what a batch takes for Ask Marmot, whose model is given the first 16,000 characters of a result
	assistantBudget = 15000
	// cardEnd is left for a card's headings and next steps when the rest of it is shared out
	cardEnd          = 500
	docsBudget       = 9000
	maxSchemaColumns = 80
	maxColumnComment = 300
	maxColumnKey     = 160
	schemaBudget     = 9000
	maxMetadataKeys  = 30
	maxMetadataValue = 200
	maxLongMetadata  = 2000
	longBudget       = 8000
	maxQueryText     = 2000
	maxListSummary   = 160
	// Terms of one name told at once, and the characters their definitions share
	maxMeanings       = 10
	meaningsBudget    = 10000
	maxQuotedTitle    = 80
	maxLineageInCard  = 12
	maxLineageInTrace = 60
)

// step is one suggested next call: a short reason, the tool and its real arguments, never a placeholder.
type step struct {
	why  string
	tool string
	args map[string]any
}

// call renders a tool call the way an agent should send it.
func (s step) call() string {
	if len(s.args) == 0 {
		return s.tool + " {}"
	}
	return s.tool + " " + compactJSON(s.args)
}

// compactJSON marshals with sorted keys (encoding/json sorts map keys) and no HTML escaping, so names with & or < read as written.
func compactJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimSpace(b.String())
}

// nextLines renders next steps as "reason: tool {args}", in the order given and without repeats. Structured results carry the same lines, since some clients, Claude Code among them, show the model only the structured result.
func nextLines(steps ...step) []string {
	seen := map[string]bool{}
	var lines []string
	for _, s := range steps {
		if s.tool == "" {
			continue
		}
		c := s.call()
		if seen[c] {
			continue
		}
		seen[c] = true
		lines = append(lines, fmt.Sprintf("%s: %s", oneLine(s.why), c))
	}
	return lines
}

// writeNext appends the next steps in the order given, dropping repeats.
func writeNext(b *strings.Builder, steps ...step) {
	lines := nextLines(steps...)
	if len(lines) == 0 {
		return
	}
	b.WriteString("\n\nNext:\n- ")
	b.WriteString(strings.Join(lines, "\n- "))
}

// Error codes tell an agent whether to retry, fix its arguments or stop.
const (
	codeNotFound        = "not_found"
	codeInvalidArgument = "invalid_argument"
	codeAmbiguous       = "ambiguous"
	codePermission      = "permission_denied"
	codeUnavailable     = "unavailable"
	codeLimitExceeded   = "limit_exceeded"
	codeInternal        = "internal"
)

// toolError is a failed call: a code, one line saying what went wrong and what to do, and real calls to try next.
func toolError(code, message string, next ...step) *mcpsdk.CallToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "Error (%s): %s", code, message)
	writeNext(&b, next...)
	return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: scrubAnswer(b.String())}}, IsError: true}
}

// notAllowed refuses what the user may not do, in words that can be passed on to them. An outside client may be set up by the person who grants access, so it hears the permission's name too; Ask Marmot's model gave that name to people who could do nothing with it.
func notAllowed(ctx context.Context, what, permission, more string, next ...step) *mcpsdk.CallToolResult {
	message := fmt.Sprintf("The user may not %s. Tell them so, and that an administrator can give them access.%s", what, more)
	if !origin.IsAssistant(ctx) {
		message += fmt.Sprintf(" The permission it takes is %s.", permission)
	}
	return toolError(codePermission, message, next...)
}

// withOutput attaches out as the structured content of an error result: the MCP SDK leaves an error result's structured content empty, so a tool whose error still carries data an agent should read, such as which ids were not found, sets it here.
func withOutput(res *mcpsdk.CallToolResult, out any) *mcpsdk.CallToolResult {
	if b, err := json.Marshal(out); err == nil {
		res.StructuredContent = json.RawMessage(b)
	}
	return res
}

// unavailable is the answer when a backend call failed; the cause is logged by the caller, never shown, and the agent is told a retry may work.
func unavailable(what string) *mcpsdk.CallToolResult {
	return toolError(codeUnavailable, fmt.Sprintf("Marmot couldn't %s just now. Retry the same call once; if it fails again, tell the user Marmot is having trouble.", what))
}

// truncate cuts s to at most n runes on a rune boundary, adding an ellipsis when it cut anything.
func truncate(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:n-1]), " ") + "…"
}

// Catalog text, whatever people, plugins and source systems wrote, reaches the model as data: oneLine keeps a single value such as a name on its line, quoted marks every line of a longer text as a quote and both drop characters nobody can see, so nothing written into the catalog can pass for the server's own headings, results or next steps.

// oneLine flattens whitespace and drops invisible characters, so a name or description fits on its list line and can't start a line of its own.
func oneLine(s string) string {
	return strings.Join(strings.Fields(cleanText(s)), " ")
}

// named puts a catalog value such as a name inside a line the server writes, a next step's reason above all, as a quoted string, so the value reads as a value and never as how the line begins.
func named(s string) string { return strconv.Quote(oneLine(s)) }

// quoted renders a block of catalog text as a Markdown blockquote with every line marked, so a heading, list or Next block inside it stays part of the quote while its own Markdown still reads.
func quoted(s string) string {
	s = strings.TrimSpace(cleanText(s))
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			lines[i] = ">"
			continue
		}
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}

// fenced renders catalog text as a code block whose fence is longer than any run of backticks inside it, so the text can't close the block early; the language tag keeps only characters a tag uses.
func fenced(lang, s string) string {
	s = cleanText(s)
	fence := "```"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	lang = strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && (r == '-' || r == '+' || r == '_' || r == '.' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return -1
	}, lang)
	return fence + lang + "\n" + s + "\n" + fence
}

// cleanText drops invisible characters and turns every kind of line break into a newline, so what a model reads is what a person sees.
func cleanText(s string) string { return scrub(s, '\n') }

// scrubAnswer is the last pass over a whole answer: it drops invisible characters anywhere, and since the answer's own lines are already laid out, line breaks other than a newline become a space rather than a new line.
func scrubAnswer(s string) string { return scrub(s, ' ') }

// scrub is safetext.Scrub, which says what counts as invisible; the same pass cleans what a community plugin sends before it is stored.
func scrub(s string, breakAs rune) string { return safetext.Scrub(s, breakAs) }

// wentWrong is what a model reads when a call broke inside Marmot.
const wentWrong = "Something went wrong inside Marmot, and this call was not finished. If it was to change something, check whether it did before you try again."

// answerFaults gives a call that panics an answer: a tool's is an ordinary tool error, any other method's an error. The SDK runs calls on goroutines of its own, where nothing else would catch it.
func answerFaults(principal auth.Principal) mcpsdk.Middleware {
	return func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(ctx context.Context, method string, req mcpsdk.Request) (res mcpsdk.Result, err error) {
			about := fault.About{"method": method, "principal": principal.AuditSubject()}
			call, isCall := req.(*mcpsdk.CallToolRequest)
			if isCall {
				about["tool"] = call.Params.Name
			}
			defer fault.Caught(about, "Answering an MCP call failed", func() {
				if res, err = nil, fault.Err; isCall {
					res, err = toolError(codeInternal, wentWrong), nil
				}
			})
			return next(ctx, method, req)
		}
	}
}

// scrubToolResults runs scrubAnswer over every tool answer as it leaves the server, structured content included, so a tool that renders catalog text without the helpers above, such as one a build adds, still passes no invisible characters to the model.
func scrubToolResults(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		res, err := next(ctx, method, req)
		r, ok := res.(*mcpsdk.CallToolResult)
		if err != nil || !ok || r == nil {
			return res, err
		}
		for _, c := range r.Content {
			if t, ok := c.(*mcpsdk.TextContent); ok {
				t.Text = scrubAnswer(t.Text)
			}
		}
		if r.StructuredContent != nil {
			r.StructuredContent = scrubStructured(r.StructuredContent)
		}
		return r, nil
	}
}

// withCautions gives the assistant what its model must be warned of in an answer beside the answer, where nothing the catalogue holds can write. Other clients read the same warnings in the text.
func withCautions(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		if !origin.IsAssistant(ctx) {
			return next(ctx, method, req)
		}
		ctx = caution.Collect(ctx)
		res, err := next(ctx, method, req)
		if r, ok := res.(*mcpsdk.CallToolResult); ok && r != nil {
			if all := caution.Of(ctx); len(all) > 0 {
				if r.Meta == nil {
					r.Meta = mcpsdk.Meta{}
				}
				r.Meta[caution.Key] = all
			}
		}
		return res, err
	}
}

// scrubStructured cleans every string in structured content, keys included, before it is encoded again; cleaning the encoded JSON would miss the line separators and control characters the encoder writes as \u escapes, which a client decodes straight back.
func scrubStructured(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return v
	}
	clean, err := json.Marshal(scrubValue(decoded))
	if err != nil {
		return v
	}
	return json.RawMessage(clean)
}

func scrubValue(v any) any {
	switch x := v.(type) {
	case string:
		return scrubAnswer(x)
	case []any:
		for i := range x {
			x[i] = scrubValue(x[i])
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[scrubAnswer(k)] = scrubValue(val)
		}
		return out
	}
	return v
}

// sortedKeys returns a map's keys in order, so every answer comes out the same way twice.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// byCount orders a facet map largest first, then by name.
func byCount(m map[string]int) []string {
	keys := sortedKeys(m)
	sort.SliceStable(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	return keys
}

// facetLine renders a facet map as "Table 12, Topic 3", largest first, cut to limit entries.
func facetLine(m map[string]int, limit int) string {
	keys := byCount(m)
	more := 0
	if limit > 0 && len(keys) > limit {
		more = len(keys) - limit
		keys = keys[:limit]
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", oneLine(k), m[k])
	}
	s := strings.Join(parts, ", ")
	if more > 0 {
		s += fmt.Sprintf(" and %d more", more)
	}
	return s
}

// assetURL is the page for an asset in the Marmot UI: a knowledge entry opens under Knowledge, anything else at /discover/<type>/<provider[@zone]>/<name> exactly as the UI builds it from the MRN.
func assetURL(root string, a *asset.Asset) string {
	if root == "" || a == nil {
		return ""
	}
	root = strings.TrimRight(root, "/")
	if _, ok := knowledge.KindOfType(a.Type); ok {
		return root + "/knowledge/" + url.PathEscape(a.ID)
	}
	if a.MRN != nil {
		if m, err := mrn.ParseMRN(*a.MRN); err == nil && m.Kind == mrn.KindAsset {
			return fmt.Sprintf("%s/discover/%s/%s/%s", root, routeSegment(m.Type), routeSegment(m.ProviderSegment()), routeSegment(m.Name))
		}
	}
	provider := ""
	if len(a.Providers) > 0 {
		provider = a.Providers[0]
	}
	clean := func(s string) string { return strings.NewReplacer("/", "-", " ", "-").Replace(strings.ToLower(s)) }
	return fmt.Sprintf("%s/discover/%s/%s/%s", root, routeSegment(clean(a.Type)), routeSegment(clean(provider)), routeSegment(clean(deref(a.Name))))
}

// routeSegment encodes one path segment the way the UI does, keeping @ readable.
func routeSegment(s string) string {
	return strings.ReplaceAll(url.PathEscape(s), "%40", "@")
}

func termURL(root, id string) string {
	if root == "" {
		return ""
	}
	return strings.TrimRight(root, "/") + "/glossary/" + url.PathEscape(id)
}

func productURL(root, id string) string {
	if root == "" {
		return ""
	}
	return strings.TrimRight(root, "/") + "/products/" + url.PathEscape(id)
}

func teamURL(root, id string) string {
	if root == "" {
		return ""
	}
	return strings.TrimRight(root, "/") + "/teams/" + url.PathEscape(id)
}

// assetLine is one asset on a list: name, type and provider, then its MRN, which is the id every tool takes, and a short description.
func assetLine(a *asset.Asset, root string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- %s (%s", oneLine(deref(a.Name)), oneLine(a.Type))
	if len(a.Providers) > 0 {
		fmt.Fprintf(&b, ", %s", oneLine(a.Providers[0]))
	}
	b.WriteString(")")
	if a.IsStub {
		b.WriteString(" [placeholder from lineage, not catalogued]")
	}
	if deprecated(a) {
		b.WriteString(" [deprecated]")
	}
	if a.MRN != nil {
		fmt.Fprintf(&b, "\n  mrn: %s", oneLine(*a.MRN))
	}
	if u := assetURL(root, a); u != "" {
		fmt.Fprintf(&b, "\n  url: %s", u)
	}
	if d := oneLine(summaryText(a)); d != "" {
		fmt.Fprintf(&b, "\n  %s", truncate(d, maxListSummary))
	}
	return b.String()
}

// summaryText prefers what people wrote about an asset over what its source says, matching the UI.
func summaryText(a *asset.Asset) string {
	if a.UserDescription != nil && strings.TrimSpace(*a.UserDescription) != "" {
		return *a.UserDescription
	}
	return deref(a.Description)
}

func deprecated(a *asset.Asset) bool {
	for _, t := range a.Tags {
		if strings.EqualFold(t, "deprecated") {
			return true
		}
	}
	return false
}

// idFor is the identifier to hand back to a tool: the MRN when there is one, since it is stable and readable, else the ID.
func idFor(a *asset.Asset) string {
	if a.MRN != nil && *a.MRN != "" {
		return *a.MRN
	}
	return a.ID
}

// updatedText resolves an update time for the reader, such as "3 days ago (2026-11-20)".
func updatedText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return fmt.Sprintf("%s (%s)", ago(t), t.Format("2006-01-02"))
}
