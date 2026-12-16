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
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/plugin-sdk/mrn"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every tool answer is plain Markdown built from these helpers, so identifiers, links, next steps and errors read the same way whichever tool produced them.

// Response budgets keep one answer well under the 10,000-token size Claude Code warns about; longer content says what was left out and how to ask for it.
const (
	cardBudget        = 24000
	docsBudget        = 9000
	maxSchemaColumns  = 60
	maxMetadataKeys   = 30
	maxMetadataValue  = 200
	maxQueryText      = 2000
	maxListSummary    = 160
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
)

// toolError is a failed call: a code, one line saying what went wrong and what to do, and real calls to try next.
func toolError(code, message string, next ...step) *mcpsdk.CallToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "Error (%s): %s", code, message)
	writeNext(&b, next...)
	return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: scrubAnswer(b.String())}}, IsError: true}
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

// scrub drops characters that hide or reorder text without being seen (Unicode tag characters, bidirectional controls, zero-width characters and other format or control characters) and replaces line breaks other than a newline with breakAs. A zero-width joiner or non-joiner stays where it sits between two letters or emoji and one of them is an emoji or a letter of a script that uses joiners, such as Arabic or Devanagari, since there it is spelling or part of an emoji, and a run of variation selectors keeps only its first, since more than one after a character can carry hidden bytes.
func scrub(s string, breakAs rune) string {
	if isPlain(s) {
		return s
	}
	runes := []rune(strings.ReplaceAll(s, "\r\n", "\n"))
	var b strings.Builder
	b.Grow(len(s))
	var last rune
	emit := func(r rune) {
		b.WriteRune(r)
		last = r
	}
	for i, r := range runes {
		switch {
		case r == '\n' || r == '\t':
			emit(r)
		case r == '\r' || r == '\v' || r == '\f' || r == 0x85 || r == 0x2028 || r == 0x2029:
			emit(breakAs)
		case r == 0x200C || r == 0x200D:
			if i+1 < len(runes) && joins(last) && joins(runes[i+1]) && (needsJoiner(last) || needsJoiner(runes[i+1])) {
				emit(r)
			}
		case r >= 0xFE00 && r <= 0xFE0F:
			if !isSelector(last) {
				emit(r)
			}
		case invisible(r):
		default:
			emit(r)
		}
	}
	return b.String()
}

// joins reports a character a zero-width joiner or non-joiner may sit beside: a letter, a combining mark (which includes the emoji presentation selector) or a symbol such as an emoji or a skin tone.
func joins(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.In(r, unicode.So, unicode.Sk)
}

// needsJoiner reports an emoji or a letter or mark of a script that writes with joiners, which leaves out Latin and the marks and symbols every script shares.
func needsJoiner(r rune) bool {
	return unicode.In(r, unicode.So, unicode.Sk) || (r >= 0x80 && joins(r) && !unicode.In(r, unicode.Latin, unicode.Inherited, unicode.Common))
}

func isSelector(r rune) bool { return r >= 0xFE00 && r <= 0xFE0F }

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

// isPlain reports text with nothing for scrub to change, which is most of it, so the common case costs one pass and no copy.
func isPlain(s string) bool {
	for _, r := range s {
		if r < 0x20 && r != '\n' && r != '\t' {
			return false
		}
		if r >= 0x7F && (invisible(r) || r == 0x85 || r == 0x2028 || r == 0x2029 || (r >= 0xFE00 && r <= 0xFE0F)) {
			return false
		}
	}
	return true
}

// invisible reports a character a reader can't see: a control or format character such as a tag character, bidirectional control or zero-width character, anything else in the tag block or a supplementary variation selector.
func invisible(r rune) bool {
	switch {
	case r >= 0xE0000 && r <= 0xE007F, r >= 0xE0100 && r <= 0xE01EF:
		return true
	case r == '\n' || r == '\t':
		return false
	}
	return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r)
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
