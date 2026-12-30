package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Everything a model is sent says where it came from, so the gate can tell what the model may have. It is said here or where the text is fetched, from facts and never from the text's own words. What cannot be told stays untraced, which counts as sensitive.

var (
	byMarmot       = sensitivity.Origin{Kind: sensitivity.Marmot}
	byPerson       = sensitivity.Origin{Kind: sensitivity.Person}
	ofCatalog      = sensitivity.Origin{Kind: sensitivity.Catalog}
	untracedOrigin = sensitivity.Origin{}
	// FromTool is where what a plugin's tool returned came from, its plan and its errors included: Marmot cannot trace it.
	FromTool = sensitivity.Origin{From: sensitivity.Held{Why: "Used what a pipeline's tool returned"}}
)

// derived is the origin of text a model wrote, or that was put together, in a context that held h.
func derived(h sensitivity.Held) sensitivity.Origin {
	return sensitivity.Origin{Kind: sensitivity.Derived, From: h}
}

func say(text string, from sensitivity.Origin) []modelconn.Piece {
	return []modelconn.Piece{{Text: text, From: from}}
}

func note(text fixedWords) []modelconn.Piece { return say(string(text), byMarmot) }

func joined(pieces []modelconn.Piece) string {
	var b strings.Builder
	for _, p := range pieces {
		b.WriteString(p.Text)
	}
	return b.String()
}

func toolResult(call llm.ToolCall, nonce string, content spoken, isErr bool, from sensitivity.Origin) modelconn.Result {
	return modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID, Content: content.under(nonce), IsError: isErr}, From: from}
}

// withoutLookup judges the origins that need nothing from the catalogue.
var withoutLookup = sensitivity.NewClassifier(nil)

func needsLookup(o sensitivity.Origin) bool {
	return len(o.MRNs) > 0 && (o.Kind == sensitivity.Rows || o.Kind == sensitivity.Knowledge) || slices.ContainsFunc(o.Beside, needsLookup)
}

// together is the origin of one text made of several. What the gate must look up in the catalogue can stand alone or beside clean text; beside anything else the whole counts as sensitive, since one origin cannot say both.
func together(ctx context.Context, origins ...sensitivity.Origin) sensitivity.Origin {
	if i := slices.IndexFunc(origins, canLeave); i >= 0 {
		part := origins[i]
		rest := together(ctx, slices.Delete(slices.Clone(origins), i, i+1)...)
		switch {
		case clean(ctx, rest):
			return part
		case part.Source == hasAddress && rest.Kind == sensitivity.Knowledge:
			return withLooks(leavable(hasAddress, slices.Concat(part.MRNs, rest.MRNs)...), slices.Concat(part.Beside, rest.Beside)...)
		}
		// With anything else in it the text is not fit to send once the part is left out
		return derived(sensitivity.Held{Class: sensitivity.Sensitive, Why: cmp.Or(rest.From.Why, "Used several results together, which may hold sensitive data")})
	}
	held := sensitivity.Held{Class: sensitivity.Clean}
	var lookups []sensitivity.Origin
	for _, o := range origins {
		if needsLookup(o) {
			lookups = append(lookups, o)
			continue
		}
		held = held.With(withoutLookup.Classify(ctx, o))
	}
	if len(lookups) == 0 {
		return derived(held)
	}
	first := lookups[0]
	for _, o := range lookups[1:] {
		if first.Kind != sensitivity.Knowledge || o.Kind != sensitivity.Knowledge {
			held = held.With(sensitivity.Held{Class: sensitivity.Sensitive, Why: "Used several results together, which may hold sensitive data"})
			break
		}
		first.MRNs, first.Beside = slices.Concat(first.MRNs, o.MRNs), slices.Concat(first.Beside, o.Beside)
	}
	if held.Class == sensitivity.Clean {
		return first
	}
	return derived(held.With(sensitivity.Held{Class: sensitivity.Sensitive, Why: held.Why}))
}

// fromOf is the origin of all pieces as one text.
func fromOf(ctx context.Context, pieces []modelconn.Piece) sensitivity.Origin {
	origins := make([]sensitivity.Origin, 0, len(pieces))
	for _, p := range pieces {
		origins = append(origins, p.From)
	}
	return together(ctx, origins...)
}

// clean reports whether an origin is one the gate lets through to any model without a look at the catalogue.
func clean(ctx context.Context, o sensitivity.Origin) bool {
	if needsLookup(o) {
		return false
	}
	return withoutLookup.Classify(ctx, o).Class == sensitivity.Clean
}

// Some results are sensitive only for a part that a model can do without. Their origin names that part in its Source, which nothing else made in a conversation has, so that lighter can leave it out for a model that may not have it, also after the result was stored.
const (
	hasAddress = "an email address"
	unplanned  = "what a source said of a query it could not plan"
	planned    = "what a plugin said of a change that waits for approval"
)

// leavable is the origin of a text that is sensitive for part and nothing else. entries are the knowledge entries in it, which are judged once the part is left out.
func leavable(part string, entries ...string) sensitivity.Origin {
	return sensitivity.Origin{Kind: sensitivity.Derived, Source: part, MRNs: entries, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read " + part}}
}

func canLeave(o sensitivity.Origin) bool {
	return o.Kind == sensitivity.Derived && slices.Contains([]string{hasAddress, unplanned, planned}, o.Source)
}

// What stands in a text for a part that was left out of it.
const (
	noAddress = "(email address left out)"
	// LeftOut is also what a chat thread has in place of what no person wrote.
	LeftOut = "(left out, because this model may not receive it)"
)

// repeatsLeftOut reports whether a call gives back what stands for a part that was left out: saved, it would take the place of the real text, and looked up it finds nothing.
func repeatsLeftOut(call llm.ToolCall) bool {
	return slices.ContainsFunc([]string{noAddress, LeftOut, unnamed}, func(s string) bool { return strings.Contains(string(call.Input), s) })
}

// realNeeded is what the model hears for such a call.
const realNeeded = "This call repeats a note that Marmot put where it left something out for you, such as an email address, so nothing ran. What was left out is still there, and saving the note would delete it. Do not change that text. If the person wants it changed, tell them that you cannot see all of it and that they can edit it in Marmot."

// addressLike is anything written as one name at another, since a mail server takes far more than the usual form.
var addressLike = regexp.MustCompile(`(?:"[^"\n]{1,64}"|[^\s@<>()",;]+)(?:@|%(?:25)*40)[^\s@<>()",;]+`)

// zoned is the one place an asset's MRN, the link to its page or that page's id (userTurn) names a zone, which is written like an address and is none. A known limit: an address someone writes in that place by hand is taken for a zone and goes out, since the text alone cannot tell the two apart.
var zoned = regexp.MustCompile(`((?:mrn://asset|/discover)/[^\s/@"|]+/[^\s/@"|]+|\(kind: asset\), id [^\n/@"|]+/[^\n/@"|]+)(@|%40)([^\s/@"|]+/)`)

// addresses is s with f for every email address in it.
func addresses(s string, f func()) string {
	hide, show := strings.NewReplacer("@", "\x00", "%40", "\x01"), strings.NewReplacer("\x00", "@", "\x01", "%40")
	s = zoned.ReplaceAllStringFunc(s, func(found string) string {
		m := zoned.FindStringSubmatch(found)
		return m[1] + hide.Replace(m[2]) + m[3]
	})
	return show.Replace(addressLike.ReplaceAllStringFunc(s, func(string) string {
		f()
		return noAddress
	}))
}

func hasAddresses(s string) bool {
	found := false
	addresses(s, func() { found = true })
	return found
}

// withoutAddresses is s with noAddress for every email address in it.
func withoutAddresses(s string) string { return addresses(s, func() {}) }

// withAddresses is the origin of a text that may name people with their email addresses, which are not the catalogue's. One that is sensitive for more than that stays as it is.
func withAddresses(ctx context.Context, from sensitivity.Origin, text string) sensitivity.Origin {
	if canLeave(from) || !hasAddresses(text) {
		return from
	}
	return together(ctx, from, leavable(hasAddress))
}

// without is a text without the part its origin says can be left out, and false when there is none.
func without(text string, from sensitivity.Origin) (string, sensitivity.Origin, bool) {
	if !canLeave(from) {
		return text, from, false
	}
	if from.Source == unplanned {
		return "The source could not plan this query, so it did not run. What the source said is left out, because this model may not receive it.", byMarmot, true
	}
	if from.Source == planned {
		return "The change was asked for and waits for a person to approve it. Nothing has changed yet. Do not ask for it again. What its plugin said it would do is left out, because this model may not receive it, and the person sees it with the change.", byMarmot, true
	}
	rest := ofCatalog
	if len(from.MRNs) > 0 {
		rest = sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: from.MRNs}
	}
	return withoutAddresses(text), withLooks(rest, from.Beside...), true
}

// QueryLog finds what the query log recorded of the queries the assistant ran. *dataquery's service implements it.
type QueryLog interface {
	ListQueries(ctx context.Context, filter dataquery.QueryFilter) ([]*dataquery.Query, int, error)
}

// SetQueryLog gives the assistant the query log, which says what a query read. Without it every query's result is untraced.
func (s *Service) SetQueryLog(l QueryLog) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = l
}

// maxLogged is how far back in a person's log of one source a query just run is looked for, past any run at the same time.
const maxLogged = 50

// queryOrigin is where the answer to a query came from, by its record in the query log, which is written before a query runs. columns are the result's.
func (s *Service) queryOrigin(ctx context.Context, c Caller, source, statement string, columns []string, isErr bool) sensitivity.Origin {
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: source, Statement: statement, Columns: columns}
	s.mu.RLock()
	queries := s.queries
	s.mu.RUnlock()
	if queries == nil {
		return from
	}
	found, _, err := queries.ListQueries(context.WithoutCancel(ctx), dataquery.QueryFilter{PrincipalID: c.UserID, SourceName: source, Limit: maxLogged})
	if err != nil {
		log.Warn().Err(err).Msg("Could not read what a query of the assistant's read, so its result counts as untraced")
		return from
	}
	i := slices.IndexFunc(found, func(q *dataquery.Query) bool { return strings.TrimSpace(q.Statement) == strings.TrimSpace(statement) })
	switch {
	case i < 0 && isErr:
		// A source nobody has or a call without access never got as far as the log, and says so in Marmot's words
		return byMarmot
	case i < 0:
		return from
	case isErr && found[i].Status == dataquery.StatusDenied && found[i].Error == nil:
		// Access was refused, which Marmot says itself
		return ofCatalog
	case isErr && found[i].Status == dataquery.StatusDenied:
		return leavable(unplanned)
	}
	from.MRNs = found[i].ReferencedMRNs
	return from
}

// entryHead is the line of read_knowledge's answer that names the entry, before anything the entry says.
var entryHead = regexp.MustCompile(`(?m)^id: \S+ · MRN: (\S+)$`)

// entryIn is the origin of an entry as read_knowledge writes it. Without the entry's MRN it is untraced.
func entryIn(text string) sensitivity.Origin {
	from := sensitivity.Origin{Kind: sensitivity.Knowledge}
	if m := entryHead.FindStringSubmatch(text); m != nil {
		from.MRNs = []string{m[1]}
	}
	return from
}

// catalogOrigin is where the answer of one of the catalogue's tools came from, but for query_data's. structured is the answer's structured part, where the tool gives one, and isErr says that it failed.
func (s *Service) catalogOrigin(ctx context.Context, tool, text string, structured any, isErr bool) sensitivity.Origin {
	if isErr && structured == nil && tool != "query_data" {
		// Nothing was read, and why not is said in Marmot's words
		return ofCatalog
	}
	switch tool {
	case "search", "get_lineage", "list_queryable_sources", "search_knowledge", "get_my_attention":
		return withAddresses(ctx, ofCatalog, text)
	case "read_knowledge":
		if strings.HasPrefix(text, "# ") {
			return withAddresses(ctx, entryIn(text), text)
		}
		return withAddresses(ctx, ofCatalog, text)
	case "fetch":
		return s.withCards(ctx, withAddresses(ctx, s.fetchOrigin(ctx, structured), text), assetsIn(structured)...)
	}
	return untracedOrigin
}

// SetCatalog gives the assistant the catalogue as the gate reads it, so that a card is judged again once Marmot tells less of its table. Without it a card stays as it was read.
func (s *Service) SetCatalog(l sensitivity.Lookup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.catalogue = l
}

// withCards is the origin of a text that has the cards of these assets in it.
func (s *Service) withCards(ctx context.Context, from sensitivity.Origin, mrns ...string) sensitivity.Origin {
	s.mu.RLock()
	catalogue := s.catalogue
	s.mu.RUnlock()
	if catalogue == nil || len(mrns) == 0 {
		return from
	}
	return withLooks(from, sensitivity.Card(ctx, catalogue, mrns...)...)
}

// assetsIn is the MRNs of the assets that fetch gave the cards of.
func assetsIn(structured any) []string {
	var out struct {
		Items []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	raw, err := json.Marshal(structured)
	if err != nil || json.Unmarshal(raw, &out) != nil {
		return nil
	}
	var mrns []string
	for _, item := range out.Items {
		if item.Kind == "asset" && strings.Contains(item.ID, "://") {
			mrns = append(mrns, item.ID)
		}
	}
	return mrns
}

// assetsToldOf is the MRNs of the assets whose columns an answer of the API tells more of than their names and types. id is the asset the path names, for an answer that has no MRN.
func assetsToldOf(ctx context.Context, tr *transport, id string, body any) []string {
	var mrns []string
	unnamed := false
	eachObject(body, func(o map[string]any) bool {
		if !hasAny(o, []string{"column_facts", "field_annotations", "annotations"}) {
			return true
		}
		if mrn, _ := o["mrn"].(string); mrn == "" {
			unnamed = true
		} else if !slices.Contains(mrns, mrn) {
			mrns = append(mrns, mrn)
		}
		return true
	})
	if unnamed && id != "" {
		if a := readNoteAsset(ctx, tr, id); a != nil && a.MRN != "" {
			mrns = append(mrns, a.MRN)
		}
	}
	return mrns
}

// answerNames is what the answer tool gives beside its words.
type answerNames struct {
	IDs     []string `json:"ids"`
	Entries []string `json:"entries"`
}

func namesIn(structured any) (a answerNames, ok bool) {
	raw, err := json.Marshal(structured)
	return a, err == nil && structured != nil && json.Unmarshal(raw, &a) == nil
}

// answerOrigin is where an answer of the catalogue came from: the title of a knowledge entry in it is judged as the entry is.
func answerOrigin(ctx context.Context, tr *transport, text string, a answerNames) sensitivity.Origin {
	from := []sensitivity.Origin{ofCatalog}
	for i, id := range a.Entries {
		if i == maxEntriesNamed {
			// The rest are as one that can't be looked up
			from = append(from, sensitivity.Origin{Kind: sensitivity.Knowledge})
			break
		}
		from = append(from, entryOrigin(ctx, tr, id))
	}
	return withAddresses(ctx, together(ctx, from...), text)
}

// fetchOrigin tells a knowledge entry and an agent, whose card has what its runs found, from the rest of what fetch reads.
func (s *Service) fetchOrigin(ctx context.Context, structured any) sensitivity.Origin {
	var out struct {
		Items []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			Text string `json:"text"`
			// TextFrom names the sources that the item has something from, such as a wiki page's text
			Metadata struct {
				TextFrom string `json:"text_from"`
			} `json:"metadata"`
		} `json:"items"`
	}
	raw, err := json.Marshal(structured)
	if err != nil || json.Unmarshal(raw, &out) != nil || structured == nil {
		return untracedOrigin
	}
	origins := []sensitivity.Origin{ofCatalog}
	for _, item := range out.Items {
		switch item.Kind {
		case "asset", "term", "data_product", "team":
			if item.Metadata.TextFrom != "" {
				// Judged by the marks on its asset, as a knowledge entry is
				origins = append(origins, sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{item.ID}})
			}
		case "knowledge":
			origins = append(origins, entryIn(item.Text))
		case "agent":
			held, err := s.store.heldByAgent(ctx, item.ID)
			if err != nil {
				log.Warn().Err(err).Msg("Could not read what an agent's results hold, so they count as sensitive")
				held = sensitivity.Held{Class: sensitivity.Unknown}
			}
			origins = append(origins, derived(held))
		default:
			origins = append(origins, untracedOrigin)
		}
	}
	return together(ctx, origins...)
}

// catalogRoutes are the parts of the API that say what the catalogue says.
var catalogRoutes = []string{"assets", "glossary", "products", "land", "lineage", "mrn", "metrics", "search", "answers"}

// apiOrigin is where an operation's answer came from. path is the request's.
func (s *Service) apiOrigin(ctx context.Context, tr *transport, op *Operation, path string, res *apiResult) sensitivity.Origin {
	if res == nil || len(strings.TrimSpace(string(res.Body))) == 0 {
		return byMarmot
	}
	var body any
	if json.Unmarshal(res.Body, &body) != nil {
		return untracedOrigin
	}
	record := sensitivity.Origin{Kind: sensitivity.Record, Fields: append([]string{"answer of " + op.Path}, fieldsOf(body)...)}
	if res.Status >= 400 {
		return record
	}
	text := string(res.Body)
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(strings.TrimPrefix(path, "/api/v1/"), "/")
	switch {
	case strings.HasPrefix(op.Path, "/api/v1/knowledge/entries/"):
		return withAddresses(ctx, entryOrigin(ctx, tr, parts[2]), text)
	case op.Path == "/api/v1/knowledge/entries", strings.HasPrefix(op.Path, "/api/v1/knowledge/about/"), op.Path == "/api/v1/knowledge/kinds":
		return withAddresses(ctx, ofCatalog, text)
	case strings.HasPrefix(op.Path, "/api/v1/docs/"), strings.HasPrefix(op.Path, "/api/v1/assets/documentation/"):
		return withAddresses(ctx, docsOrigin(ctx, tr, parts, body), text)
	case op.Path == "/api/v1/query/history", op.Path == "/api/v1/query/history/{id}":
		// Marmot wrote all of it but what ownWords leaves out. Its credential field says how someone signed in and holds no secret.
		if outsideText(body) {
			return untracedOrigin
		}
		return withAddresses(ctx, ofCatalog, text)
	case strings.HasPrefix(op.Path, "/api/v1/assets/run-history/"):
	case op.Path == "/api/v1/teams", op.Path == "/api/v1/teams/{id}", slices.Contains(catalogRoutes, parts[0]):
		if parts[0] == "search" {
			return withAddresses(ctx, together(ctx, append(s.passagesIn(ctx, body), ofCatalog)...), text)
		}
		if parts[0] == "answers" {
			return withAddresses(ctx, together(ctx, append(entriesNamed(ctx, tr, body), ofCatalog)...), text)
		}
		from := withAddresses(ctx, ofCatalog, text)
		if parts[0] != "assets" {
			return from
		}
		id := ""
		if len(parts) > 2 {
			id = unescaped(parts[2])
		}
		return s.withCards(ctx, from, assetsToldOf(ctx, tr, id, body)...)
	}
	origins := []sensitivity.Origin{record}
	if outsideText(body) {
		origins = append(origins, untracedOrigin)
	}
	if slices.Contains([]string{"tasks", "task-runs", "task-proposals"}, parts[0]) {
		held, err := s.store.heldByRuns(ctx, writtenByRuns(body, nil))
		if err != nil {
			log.Warn().Err(err).Msg("Could not read what an agent's results hold, so they count as sensitive")
			held = sensitivity.Held{Class: sensitivity.Unknown}
		}
		origins = append(origins, derived(held))
	}
	return withAddresses(ctx, together(ctx, origins...), text)
}

// maxEntriesNamed is how many of the knowledge entries an answer names are looked up by themselves.
const maxEntriesNamed = 20

// entriesNamed is where the knowledge entries came from that an answer names, whose titles are judged as the entries are.
func entriesNamed(ctx context.Context, tr *transport, body any) []sensitivity.Origin {
	var from []sensitivity.Origin
	seen := map[string]bool{}
	eachObject(body, func(o map[string]any) bool {
		id, _ := o["id"].(string)
		kind, _ := o["type"].(string)
		if _, entry := knowledge.KindOfType(kind); !entry || seen[id] || len(from) > maxEntriesNamed {
			return true
		}
		seen[id] = true
		if len(from) == maxEntriesNamed {
			// The rest are as one that can't be looked up
			from = append(from, sensitivity.Origin{Kind: sensitivity.Knowledge})
			return true
		}
		from = append(from, entryOrigin(ctx, tr, id))
		return true
	})
	return from
}

// passagesIn is where the documents quoted in the results of a search came from: each is judged by the marks on its asset, as a knowledge entry is, and by whether its description says that it is sensitive, as the search tool does before it quotes one.
func (s *Service) passagesIn(ctx context.Context, body any) []sensitivity.Origin {
	s.mu.RLock()
	catalogue := s.catalogue
	s.mu.RUnlock()
	var from []sensitivity.Origin
	eachObject(body, func(o map[string]any) bool {
		if o["matched_passage"] != nil {
			entry := sensitivity.Origin{Kind: sensitivity.Knowledge}
			about, _ := o["metadata"].(map[string]any)
			if mrn, _ := about["mrn"].(string); mrn != "" {
				entry.MRNs = []string{mrn}
				if catalogue != nil {
					if a, err := catalogue.Asset(ctx, mrn); err == nil && a != nil && a.TextHeld() {
						entry = derived(sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read a document of " + a.Name + ", which is marked as sensitive"})
					}
				}
			}
			from = append(from, entry)
		}
		return true
	})
	return from
}

// docsOrigin is where documentation came from: a knowledge entry's write-up and what a source holds of an asset are judged by the marks on it, and any other's is the catalogue's. parts are the request's path, and a page in body says what it is about where the path does not.
func docsOrigin(ctx context.Context, tr *transport, parts []string, body any) sensitivity.Origin {
	var about []string
	add := func(kind, id string) {
		if kind == "asset" && id != "" && !slices.Contains(about, id) {
			about = append(about, id)
		}
	}
	named := false
	switch {
	case len(parts) > 2 && parts[0] == "assets":
		add("asset", unescaped(strings.Join(parts[2:], "/")))
		named = true
	case len(parts) > 4 && parts[1] == "entity":
		add(parts[2], unescaped(strings.Join(parts[3:len(parts)-1], "/")))
		named = true
	}
	eachObject(body, func(o map[string]any) bool {
		kind, _ := o["entity_type"].(string)
		id, _ := o["entity_id"].(string)
		add(kind, id)
		named = named || kind != ""
		return true
	})
	if !named {
		return untracedOrigin
	}
	origins := []sensitivity.Origin{ofCatalog}
	for _, mrn := range about {
		res, err := tr.do(ctx, "GET", "/api/v1/assets/qualified-name/"+url.QueryEscape(mrn), nil)
		var a struct {
			Type string `json:"type"`
		}
		known := err == nil && res.Status < 400 && json.Unmarshal(res.Body, &a) == nil && a.Type != ""
		if _, entry := knowledge.KindOfType(a.Type); entry || !known || parts[0] == "assets" {
			origins = append(origins, sensitivity.Origin{Kind: sensitivity.Knowledge, MRNs: []string{mrn}})
		}
	}
	if len(origins) == 1 {
		return ofCatalog
	}
	return together(ctx, origins...)
}

func unescaped(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

// entryOrigin is a knowledge entry's, which its routes name by the id of its asset.
func entryOrigin(ctx context.Context, tr *transport, assetID string) sensitivity.Origin {
	from := sensitivity.Origin{Kind: sensitivity.Knowledge}
	res, err := tr.do(ctx, "GET", "/api/v1/assets/"+assetID, nil)
	var a struct {
		MRN string `json:"mrn"`
	}
	if err == nil && res.Status < 400 && json.Unmarshal(res.Body, &a) == nil && a.MRN != "" {
		from.MRNs = []string{a.MRN}
	}
	return from
}

// fieldsOf is the name of every field in a JSON value, nested ones included. One that counts tokens or only says yes or no to a password is left out: neither max_tokens nor must_change_password holds a secret. So is an email field with nothing in it but an address, which is judged by its value.
func fieldsOf(v any) []string {
	var out []string
	eachObject(v, func(o map[string]any) bool {
		for name, value := range o {
			_, number := value.(float64)
			_, flag := value.(bool)
			if strings.Contains(strings.ToLower(name), "email") && onlyAddress(value) {
				continue
			}
			if number && strings.Contains(strings.ToLower(name), "tokens") || flag && strings.Contains(strings.ToLower(name), "password") {
				continue
			}
			out = append(out, name)
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// onlyAddress reports whether a field holds nothing, a yes or no, or one email address, which is found in the text and can be left out of it.
func onlyAddress(v any) bool {
	switch v := v.(type) {
	case nil, bool:
		return true
	case string:
		return v == "" || addressLike.FindString(v) == v
	}
	return false
}

// eachObject calls f with every object in a JSON value, outermost first, and leaves out what is inside one f returns false for.
func eachObject(v any, f func(map[string]any) bool) {
	switch v := v.(type) {
	case map[string]any:
		if f(v) {
			for _, inner := range v {
				eachObject(inner, f)
			}
		}
	case []any:
		for _, inner := range v {
			eachObject(inner, f)
		}
	}
}

// says reports whether an object has something other than nothing at one of names.
func hasAny(o map[string]any, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		switch v := o[name].(type) {
		case string:
			return strings.TrimSpace(v) != ""
		case []any:
			return len(v) > 0
		case map[string]any:
			return len(v) > 0
		}
		return false
	})
}

// outsideFields hold text written outside Marmot: why something failed, what a webhook or an alert sent, and what a plugin says a change will do.
var outsideFields = []string{"error", "errors", "error_message", "last_error", "failure", "failure_reason", "log", "logs", "output", "stderr", "trigger_detail", "plan", "waiting"}

func outsideText(v any) bool {
	found := false
	eachObject(v, func(o map[string]any) bool {
		found = found || hasAny(o, outsideFields)
		return !found
	})
	return found
}

// runFields hold what an agent's run wrote or quotes from what it read.
var runFields = []string{"result", "excerpt", "error", "step", "steps", "summary", "reason", "queries", "knowledge", "plan", "params"}

// writtenByRuns is the id of the run behind each object that has something a run wrote, or of the change it asked for, and "" for one with neither.
func writtenByRuns(v any, ids []string) []string {
	eachObject(v, func(o map[string]any) bool {
		if !hasAny(o, runFields) {
			return true
		}
		id, _ := o["run_id"].(string)
		if id == "" {
			id, _ = o["id"].(string)
		}
		ids = append(ids, id)
		return false
	})
	return ids
}

// unrecordedRun is what an agent's results hold where nothing recorded it.
var unrecordedRun = sensitivity.Held{Class: sensitivity.Unknown, Why: "Read what an agent wrote, and Marmot has no record of what that agent had read"}

func heldOf(class, why *string) sensitivity.Held {
	if class == nil || *class == "" {
		return unrecordedRun
	}
	held := sensitivity.Held{Class: sensitivity.Class(*class).Known()}
	if why != nil {
		held.Why = *why
	}
	return held
}

// heldByRuns is what the runs with these ids held together, or that asked for the changes with these ids. Any other id counts as unknown.
func (s *store) heldByRuns(ctx context.Context, ids []string) (sensitivity.Held, error) {
	held := sensitivity.Held{Class: sensitivity.Clean}
	valid := []string{}
	for _, id := range ids {
		if uuid.Validate(id) != nil {
			held = held.With(unrecordedRun)
			continue
		}
		valid = append(valid, id)
	}
	if len(valid) == 0 {
		return held, nil
	}
	return s.heldBy(ctx, held, `
		SELECT r.held_class, r.held_why FROM unnest($1::uuid[]) AS asked(id)
		LEFT JOIN task_action_proposals p ON p.id = asked.id
		LEFT JOIN task_runs r ON r.id = COALESCE(p.run_id, asked.id)`, valid)
}

// agentRuns is how many of an agent's latest runs count for what its card says, which has fewer.
const agentRuns = 20

func (s *store) heldByAgent(ctx context.Context, taskID string) (sensitivity.Held, error) {
	return s.heldBy(ctx, sensitivity.Held{Class: sensitivity.Clean}, `
		SELECT held_class, held_why FROM task_runs WHERE task_id::text = $1 ORDER BY created_at DESC LIMIT $2`, taskID, agentRuns)
}

func (s *store) heldBy(ctx context.Context, held sensitivity.Held, query string, args ...any) (sensitivity.Held, error) {
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return held, err
	}
	defer rows.Close()
	for rows.Next() {
		var class, why *string
		if err := rows.Scan(&class, &why); err != nil {
			return held, err
		}
		held = held.With(heldOf(class, why))
	}
	return held, rows.Err()
}

// titleOrigin is where a change's title came from in a conversation that held h. One of ExtraTools' may be in a plugin's words.
func titleOrigin(a *Action, h sensitivity.Held) sensitivity.Origin {
	if a.Ref != "" && a.Operation != toolDraftAgent {
		return untracedOrigin
	}
	return derived(h)
}

// unnamed stands for the title of a change where the model may not have it, which can be in a plugin's words.
const unnamed = "(what it is is left out, because this model may not receive it)"

// recap is something Marmot tells a model again of what was said and asked for, with the origin of its titles.
type recap struct {
	text string
	from sensitivity.Origin
	// plain is text without the titles that may not go everywhere.
	plain string
	// wanted is set when the question may be about what plain leaves out, so a model that may have all of it is the better one to ask.
	wanted bool
}

// lighter is a turn without what a model that may not have it can do without: the titles in its recaps, and the part of a result its label names. It is false when there is nothing to leave out. Titles come back with every message until something else is said or decided, so refusing them would leave the person unable to ask anything. move says that another model may have all of it, which is then asked instead when something wanted would go.
func lighter(ctx context.Context, turn modelconn.Turn, recaps []recap, move bool) (modelconn.Turn, bool) {
	out, changed := modelconn.Turn{Text: slices.Clone(turn.Text), Results: slices.Clone(turn.Results)}, false
	for i, r := range out.Results {
		if text, from, ok := without(r.Content, r.From); ok {
			out.Results[i].Content, out.Results[i].From, changed = text, from, true
		}
	}
	for i, p := range out.Text {
		if text, from, ok := without(p.Text, p.From); ok {
			out.Text[i], changed = modelconn.Piece{Text: text, From: from}, true
			continue
		}
		j := slices.IndexFunc(recaps, func(r recap) bool { return r.text != "" && r.text == p.Text })
		if j >= 0 && recaps[j].plain != p.Text && !clean(ctx, p.From) {
			if move && recaps[j].wanted {
				return turn, false
			}
			out.Text[i], changed = modelconn.Piece{Text: recaps[j].plain, From: byMarmot}, true
		}
	}
	return out, changed
}

// titles is the origin of a text that has the titles of several changes in it.
func titles(ctx context.Context, actions []*Action, h sensitivity.Held) sensitivity.Origin {
	origins := []sensitivity.Origin{derived(h)}
	for _, a := range actions {
		origins = append(origins, titleOrigin(a, h))
	}
	return together(ctx, origins...)
}

// label is an origin as a conversation keeps it beside what it is owed. Kind is stored by name, so a new kind never changes what an old label means.
type label sensitivity.Origin

var kindNames = map[sensitivity.Kind]string{
	sensitivity.Marmot: "marmot", sensitivity.Person: "person", sensitivity.Catalog: "catalog", sensitivity.Rows: "rows",
	sensitivity.Knowledge: "knowledge", sensitivity.Record: "record", sensitivity.Derived: "derived",
}

type storedLabel struct {
	Kind      string            `json:"kind"`
	MRNs      []string          `json:"mrns,omitempty"`
	Source    string            `json:"source,omitempty"`
	Statement string            `json:"statement,omitempty"`
	Columns   []string          `json:"columns,omitempty"`
	Fields    []string          `json:"fields,omitempty"`
	Class     sensitivity.Class `json:"class,omitempty"`
	Why       string            `json:"why,omitempty"`
	Beside    []label           `json:"beside,omitempty"`
}

func (l label) IsZero() bool { return l.Kind == sensitivity.Untraced && len(l.Beside) == 0 }

func (l label) MarshalJSON() ([]byte, error) {
	out := storedLabel{Kind: kindNames[l.Kind], MRNs: l.MRNs, Source: l.Source, Statement: l.Statement, Columns: l.Columns, Fields: l.Fields, Class: l.From.Class, Why: l.From.Why}
	for _, b := range l.Beside {
		out.Beside = append(out.Beside, label(b))
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads a kind it does not know, such as one a later release wrote, as untraced.
func (l *label) UnmarshalJSON(raw []byte) error {
	var in storedLabel
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	*l = label{MRNs: in.MRNs, Source: in.Source, Statement: in.Statement, Columns: in.Columns, Fields: in.Fields, From: sensitivity.Held{Class: in.Class, Why: in.Why}}
	for _, b := range in.Beside {
		l.Beside = append(l.Beside, sensitivity.Origin(b))
	}
	for kind, name := range kindNames {
		if name == in.Kind {
			l.Kind = kind
		}
	}
	return nil
}

// WithRefusals has tell called when a model was refused data and the answer stopped for it. An answer that went on without the data is no refusal.
func (s *Service) WithRefusals(tell func(ctx context.Context, d modelconn.Decision)) *Service {
	s.refusal = tell
	return s
}

// decisions records what the gate decided about a turn, and keeps the last for what the person is told.
type decisions struct {
	svc    *Service
	caller Caller
	convID string
	last   modelconn.Decision
	// open are the refusals and moves not recorded yet: a turn that goes on without what one was about never was refused or moved.
	open []modelconn.Decision
}

func (d *decisions) Decided(ctx context.Context, got modelconn.Decision) {
	d.last = got
	if got.Kind == modelconn.DecisionAllowed {
		d.record(ctx, got)
		return
	}
	d.open = append(d.open, got)
}

// settle records what was refused or moved.
func (d *decisions) settle(ctx context.Context) {
	for _, got := range d.open {
		d.record(ctx, got)
		if got.Kind == modelconn.DecisionRefused && d.svc.refusal != nil {
			d.svc.refusal(ctx, got)
		}
	}
	d.open = nil
}

func (d *decisions) record(ctx context.Context, got modelconn.Decision) {
	kind := map[modelconn.DecisionKind]string{
		modelconn.DecisionAllowed: "sensitive_allowed", modelconn.DecisionSwitched: "model_switched", modelconn.DecisionRefused: "sensitive_refused",
	}[got.Kind]
	if kind == "" {
		return
	}
	detail := map[string]any{"reason": string(got.Reason), "why": got.Why, "from": got.From.Name}
	if got.To.ID != "" {
		detail["to"] = got.To.Name
	}
	d.svc.audit(ctx, d.caller.UserID, d.convID, "", kind, detail)
}

// held is what the piece the last decision was about adds to the conversation.
func (d *decisions) held(why string) sensitivity.Held {
	switch d.last.Reason {
	case modelconn.ReasonUntraced:
		return sensitivity.Held{Class: sensitivity.UntracedText, Why: why}
	case modelconn.ReasonUnrecorded:
		return sensitivity.Held{Class: sensitivity.Unknown, Why: why}
	}
	return sensitivity.Held{Class: sensitivity.Sensitive, Why: why}
}

// moved is why the conversation goes on elsewhere, as a sentence after the notice that it does, and empty when it was not for what it holds.
func (d *decisions) moved(move *modelconn.MoveError) string {
	why := ""
	switch {
	case move != nil:
		why = move.Why
	case d.last.Kind == modelconn.DecisionSwitched:
		why = d.last.Why
	}
	if why == "" {
		return ""
	}
	return " The model before may not have what it holds now. " + strings.TrimRight(why, ".") + "."
}
