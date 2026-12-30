package assistant

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/marmotdata/marmot/internal/core/learned"
)

// A candidate is a tool or an operation that may fit what the person wrote. Weak models pick tools far better from a short list beside the question than from a long one before the conversation, so each turn names the few that fit best, scored on words alone with no extra model call.
type candidate struct {
	Name string
	// Tool is a tool of its own; otherwise an operation for call_api.
	Tool    bool
	UseWhen string
	// Body is a minimal example of a change's body, when it is short enough to show beside it.
	Body string
	// Mark is [change] or [remove] for an operation that is one.
	Mark  string
	terms map[string]float64
}

// toolNote is a tool's line in the hints, and the words people use for it.
type toolNote struct {
	Name, UseWhen, Keywords string
}

// toolNotes are the tools besides call_api. The catalog tools are the MCP server's; the rest are the assistant's own.
var toolNotes = []toolNote{
	{"search", "find anything in the catalogue by words, kind, type, provider, tag or owner (owner=me for mine): tables, topics, dashboards, glossary terms, data products, teams and knowledge", "find search look where which tables table topic dashboard assets owner owns owned who team product glossary term mean meaning definition define about pii tagged"},
	{"fetch", "read anything in full by the id search returned, an MRN or an exact name: an asset with its owners, schema, metadata such as its row count and size, docs, lineage and terms, a term, a product or a team with its people", "read detail details owner owns who describe schema columns column fields docs about this tell more size big rows metadata"},
	{"get_lineage", "what feeds an asset (upstream) and what it feeds (downstream)", "lineage upstream downstream depends dependency dependencies feeds feed break breaks impact source sources come from"},
	{"search_knowledge", "the company's written knowledge, such as policies, decisions, runbooks and guides, and what applies to one asset", "knowledge policy policies decision decisions runbook runbooks guide guides incident rule rules how do we decided retention"},
	{"read_knowledge", "one knowledge entry in full, by the id search_knowledge returned", "read knowledge entry policy runbook full"},
	{"get_my_attention", "what needs the person's attention or is waiting on them: knowledge they own that is due a review, and failed pipelines they or their teams own", "attention today waiting todo inbox urgent pending need do first priorities"},
	{"list_queryable_sources", "the sources the person may run SQL against, before query_data", "query sources sql database data rows"},
	{"query_data", "run one read-only SQL statement to read the data itself, such as sums or rows; a table's size or row count is in its metadata, which fetch reads first", "query sql select rows count data run values sample average sum total revenue sales placed month year week numbers many much daily users customers tenants instances spend spent cost costs"},
	{"search_docs", "find the pages of Marmot's own documentation that say how to use or set up Marmot: connecting sources, sign-in, agents and MCP, deployment; and what Marmot has learned by itself, with the numbers", "docs documentation how do set up setup configure install connect guide help explain works marmot mcp agent agents warehouse snowflake sso single sign ontology semantic layer graph learn learned learning yourself background"},
	{"read_docs_page", "read one page of Marmot's documentation in full, by its address", "docs documentation page read"},
	{"find_operation", "the right call_api operation when none listed fits, with its parameters and an example call", "operation api"},
	{"navigate", "offer a button to a page of Marmot, for what only the person can do or to see something", "open page go take link connect add invite set up configure"},
	{"discover_link", "offer a button to Discover listing everything that matches, by kind, type, provider, tag, owner or query, when there are more than the rows show", "all every list find discover browse many more whole"},
	{"show_items", "show a list of things you looked up as rows with their name, status and a link, after one short sentence, instead of writing them out", "rows"},
}

// extraNotes are the tools of ExtraTools the hints know, for the people who are offered them.
var extraNotes = []toolNote{
	{toolDraftAgent, "draft an agent that Marmot runs on its own, for the person to save", "agent agents automate automation automatic automatically schedule scheduled monitor watch alert every day daily morning week weekly hourly regularly whenever create make build set up new"},
	{toolPrepare, "offer the page to connect a source with its address filled in, when they ask to connect or add one", "connect add source sources database warehouse pipeline ingest catalog plug hook link set up everything"},
	{toolFindActions, "find what can be done to a live system behind the catalogue, such as pausing a DAG, scaling a workload or reading its logs, before you say it cannot be done", "pause unpause resume trigger rerun retry restart scale stop start clear purge drain kill cancel rollback dag workload deployment pod queue consumer replicas logs live system cluster"},
}

// ownTool reports whether name is one of the assistant's own tools.
func ownTool(name string) bool {
	return name == toolFind || name == toolCallAPI || name == toolNavigate || name == toolShowItems || name == toolDiscover ||
		name == toolDocs || name == toolDocsPage || name == toolPrepare
}

// pageKind says what a kind of page shows: what its id is and the tools and operations that fit it best. The browser names the kind (web/marmot/src/lib/assistant/pageContext.ts).
type pageKind struct {
	ID   string
	Fits []string
}

var pageKinds = map[string]pageKind{
	"home":                  {Fits: []string{"get_my_attention", "listRecentItems", "getTaskOverview"}},
	"catalog search":        {Fits: []string{"search", "fetch"}},
	"asset":                 {ID: "the asset's type/service/name; getAssetsLookupTypeServiceName with those three gives the id a change needs, and fetch reads it by name", Fits: []string{"fetch", "get_lineage", "getAssetsLookupTypeServiceName", "postAssetsTagsID", "putAssetsFieldAnnotationsID", "getDocsEntityPages", "putAssetsID", "search_knowledge"}},
	"glossary":              {Fits: []string{"search", "postGlossary"}},
	"glossary term":         {ID: "the glossary term's id", Fits: []string{"fetch", "putGlossaryID", "getGlossaryChildrenID", "getGlossarySuggestedAssetsID"}},
	"data products":         {Fits: []string{"search", "postProducts"}},
	"data product":          {ID: "the data product's id", Fits: []string{"fetch", "getProductsResolvedAssetsID", "putProductsID", "postProductsAssetsID", "getDocsEntityPages"}},
	"knowledge":             {Fits: []string{"getKnowledgeEntries", "search_knowledge"}},
	"knowledge entry":       {ID: "the entry's id, for read_knowledge and as asset_id", Fits: []string{"read_knowledge", "postKnowledgeEntryReviewed", "putKnowledgeEntry", "postKnowledgeEntryStatus"}},
	"knowledge about asset": {ID: "the asset's id, for search_knowledge's about", Fits: []string{"search_knowledge", "fetch"}},
	"query editor":          {ID: "the saved query's id, when one is open", Fits: []string{"query_data", "list_queryable_sources", "getSavedQuery", "createSavedQuery", "updateSavedQuery", "getQueryHistory"}},
	"query log":             {Fits: []string{"getQueryHistory"}},
	"pipelines":             {Fits: []string{"getRuns", "getIngestionRuns", "getAssetsStale"}},
	"pipeline":              {ID: "the pipeline's id, which getIngestionRuns takes as schedule_id", Fits: []string{"getIngestionRuns", "getRuns"}},
	"agents":                {Fits: []string{"getTaskOverview", "listTasks", "listTaskResults", toolDraftAgent}},
	"agent":                 {ID: "the agent's id", Fits: []string{"getTask", "listTaskRuns", "listTaskProposals"}},
	"agent run":             {ID: "the run's id", Fits: []string{"getTaskRun", "getTask"}},
	"insights":              {Fits: []string{"getMetricsAssetsTotal", "getMetricsAssetsByType", "getMetricsAssetsByOwner", "getMetricsTopAssets", "getAssetsStale"}},
	"team":                  {ID: "the team's id", Fits: []string{"fetch", "putTeamsID", "search"}},
	"notifications":         {Fits: []string{"get_my_attention", "postNotificationsItemIDMarkUnread"}},
	"settings":              {Fits: []string{"putUsersPreferences", "getUsersMe"}},
}

// Weights of where a word appears in a candidate.
const (
	weightName    = 3
	weightKeyword = 3
	weightUseWhen = 2
	weightSummary = 1
	// pageBonus is added to what fits the open page.
	pageBonus = 2.5
	// howToBonus is added to search_docs for a question that asks how to do something.
	howToBonus = 8.0
	// minScore is the least a candidate needs to be named.
	minScore = 2.0
	// maxHints is how many are named.
	maxHints = 5
	// maxHintBody is the longest example body a hint shows; a longer one is left to find_operation.
	maxHintBody = 120
)

// howTo is a question that asks how to do something, which Marmot's documentation answers.
var howTo = regexp.MustCompile(`(?i)^\s*(?:how (?:do|can|should|would) (?:i|we|you|one)|how to)\b`)

var (
	indexOnce  sync.Once
	candidates []*candidate
	byName     map[string]*candidate
	idf        map[string]float64
)

// buildCandidates indexes every tool and every listed operation.
func buildCandidates() {
	_, ops, _ := Operations() //nolint:errcheck // an index that failed to load leaves only the tools
	candidates = nil
	byName = map[string]*candidate{}
	add := func(c *candidate) {
		candidates = append(candidates, c)
		byName[c.Name] = c
	}
	for _, t := range slices.Concat(toolNotes, extraNotes) {
		c := &candidate{Name: t.Name, Tool: true, UseWhen: t.UseWhen, terms: map[string]float64{}}
		c.addWords(t.Name, weightName)
		c.addWords(t.Keywords, weightKeyword)
		c.addWords(t.UseWhen, weightUseWhen)
		add(c)
	}
	for _, op := range ops {
		if op.Covered != "" {
			continue
		}
		c := &candidate{Name: op.Name, UseWhen: useWhen(op), Mark: effectMark(op.Effect), terms: map[string]float64{}}
		if body := exampleBody(op); body != nil && op.Effect != EffectRead {
			if raw := plainJSON(body); len(raw) <= maxHintBody {
				c.Body = raw
			}
		}
		c.addWords(op.Name, weightName)
		c.addWords(op.Keywords, weightKeyword)
		c.addWords(op.UseWhen, weightUseWhen)
		c.addWords(op.Summary, weightSummary)
		c.addWords(firstSentence(op.Description), weightSummary)
		add(c)
	}
	df := map[string]int{}
	for _, c := range candidates {
		for w := range c.terms {
			df[w]++
		}
	}
	idf = make(map[string]float64, len(df))
	for w, n := range df {
		idf[w] = math.Log(1 + float64(len(candidates))/float64(n))
	}
}

func index() []*candidate {
	indexOnce.Do(buildCandidates)
	return candidates
}

func (c *candidate) addWords(text string, weight float64) {
	for _, w := range words(text) {
		if weight > c.terms[w] {
			c.terms[w] = weight
		}
	}
}

// useWhen is an operation's line: its use-when, or the first sentence of what the spec says.
func useWhen(op *Operation) string {
	if op.UseWhen != "" {
		return op.UseWhen
	}
	if s := firstSentence(op.Description); s != "" {
		return s
	}
	return strings.TrimSuffix(op.Summary, ".")
}

func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSuffix(s, ".")
}

// stopWords carry no sense of which tool fits.
var stopWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the and or but of to in on for at by with from about as into onto than then so if is are was were be been being am do does did done can could would should will shall may might must
	what which who whom whose where when why how this that these those it its i me you your we our us they them their there here please tell show give list get find any some all
	have has had not no yes just also more most less very much many one ones thing things anything something everything let lets want like know see look use using via up out over off again there's what's it's i'm
	hi hello hey thanks thank cheers ok okay`) {
		stopWords[w] = true
	}
}

var camelBreak = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// words are text's meaningful words, lower case and roughly stemmed, with camelCase names split.
func words(text string) []string {
	text = camelBreak.ReplaceAllString(text, "$1 $2")
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if stopWords[f] || len(f) < 2 {
			continue
		}
		out = append(out, stem(f))
	}
	return out
}

// stem folds the common English endings, enough for "failed", "failing" and "fails" to meet.
func stem(w string) string {
	switch w {
	case "mine":
		return "my"
	case "catalog":
		return "catalogue"
	case "id", "ids":
		return "id"
	}
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 5 && strings.HasSuffix(w, "ing"):
		w = w[:len(w)-3]
	case len(w) > 4 && strings.HasSuffix(w, "ed"):
		w = w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		w = w[:len(w)-1]
	}
	// "tagged" and "tagging" meet "tag"
	if n := len(w); n > 3 && w[n-1] == w[n-2] && !strings.ContainsRune("aeiouls", rune(w[n-1])) {
		w = w[:n-1]
	}
	return w
}

// match is what fits a message on a page, best first. available, when set, keeps only the tools that exist this turn. lexical reports whether any of it fits the words themselves rather than only the page.
func match(text string, page *PageContext, available func(string) bool) (out []*candidate, lexical bool) {
	all := index()
	qs := map[string]bool{}
	for _, w := range words(text) {
		qs[w] = true
	}
	var fits map[string]bool
	if page != nil {
		if k, ok := pageKinds[page.Kind]; ok {
			fits = map[string]bool{}
			for _, n := range k.Fits {
				fits[n] = true
			}
		}
	}
	type scored struct {
		c     *candidate
		score float64
		words float64
	}
	var list []scored
	for _, c := range all {
		if c.Tool && available != nil && !available(c.Name) {
			continue
		}
		var s float64
		for w := range qs {
			s += c.terms[w] * idf[w]
		}
		ws := s
		if fits[c.Name] {
			s += pageBonus
		}
		// "How do I add Kafka?" shares no word with the docs tool's but "how"; Qwen answered it from memory
		if c.Name == toolDocs && (howTo.MatchString(text) || learned.Asks(text)) {
			s += howToBonus
		}
		if s >= minScore {
			list = append(list, scored{c, s, ws})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })
	// A question whose answer is a list of things gets show_items among the hints, last, so it is named without crowding out what finds the things
	room := maxHints
	show := byName[toolShowItems]
	listed := show != nil && listShaped(text) && (available == nil || available(toolShowItems))
	if listed {
		room--
	}
	for _, s := range list {
		if len(out) >= room {
			break
		}
		if listed && s.c == show {
			continue
		}
		if s.words >= minScore {
			lexical = true
		}
		out = append(out, s.c)
	}
	if listed {
		out = append(out, show)
	}
	// A question about how big tables are is answered from the catalogue's metadata first, so search and fetch lead, ahead of a query
	if sizeShaped(text) {
		var lead []*candidate
		for _, n := range []string{"search", "fetch"} {
			if c := byName[n]; c != nil && (available == nil || available(n)) {
				lead = append(lead, c)
			}
		}
		rest := out[:0:0]
		for _, c := range out {
			if !slices.Contains(lead, c) {
				rest = append(rest, c)
			}
		}
		lead = append(lead, rest...)
		out = lead
		if len(out) > maxHints {
			out = out[:maxHints]
		}
		lexical = true
	}
	return out, lexical
}

// sizeQuestion matches a question about how big tables are: the biggest, the smallest, their size or how many rows they hold.
var sizeQuestion = regexp.MustCompile(`(?i)\b(biggest|largest|smallest|size|sizes|how (many|much) (rows|records|data)|row counts?|number of rows|how big)\b`)

func sizeShaped(text string) bool {
	return sizeQuestion.MatchString(text)
}

// sizeNote is added to a question about how big tables are: where the answer usually is, and to say how far it reaches.
func sizeNote(text string) string {
	if !sizeShaped(text) {
		return ""
	}
	return "\n\n(Row counts and sizes are in the catalogue's metadata: read them with fetch, or list tables with getAssetsSearch, before running a query. If the answer covers only some tables, say which.)"
}

// credentialNote is added to a message that looks like it held a credential, which a line beside it tells the person.
func credentialNote(credential bool) string {
	if !credential {
		return ""
	}
	return "\n\n(Their message looks like it holds a password, key or token, and Marmot marks it for them. Where … stands for a password, Marmot took it out. Never write one in your answer, a lookup, a query or a change. To connect a source, offer its page, where they enter it. Answer the rest as usual.)"
}

// howToNote is added to a question that asks how to do something. gpt-oss answered "How do I connect my AI agents over MCP?" with five clients set up in turn, and described menus in the console the page it read does not name. The rule stands in the person's own message, which a model weighs far more than the system prompt.
func howToNote(text, edition string) string {
	if !howTo.MatchString(text) {
		return ""
	}
	places := ""
	if edition == DocsCloud {
		places = ": where it names two places, such as the Marmot Cloud console and the instance's own Settings, keep each step in its own"
	}
	return "\n\n(Answer from the documentation page you read, in under 120 words: a sentence or two, or at most five short steps, with only what they need to do next. Name only the screens, menus, buttons and settings that page names, as it names them, in the place it puts them" + places + ". Leave out other ways to do it, other tools and anything the page does not say.)"
}

// periodAverage matches a question for an average per day, week, month or other period.
var periodAverage = regexp.MustCompile(`(?i)\b(?:average|mean)\b.*\b(?:daily|weekly|monthly|hourly|yearly|per (?:day|week|month|hour|year)|a (?:day|week|month)|each (?:day|week|month))\b|\b(?:daily|weekly|monthly|hourly) (?:average|mean)\b`)

// averageNote is added to a question for an average per period. Qwen answered a question for an average daily cost with avg(cost_usd) over a table with a row per day and model, which averages rows, half the daily figure, in every run.
func averageNote(text string) string {
	if !periodAverage.MatchString(text) {
		return ""
	}
	return "\n\n(An average per day, or per any period, is each period's total averaged over the periods. Where a table holds several rows for each period, such as one per day and model, avg() over its rows averages the rows: sum each period first, or divide the total by the number of periods.)"
}

// figureQuestion matches a question for a figure: a count, an amount, a share or an average.
var figureQuestion = regexp.MustCompile(`(?i)\b(?:how (?:many|much)|percentage|percent|proportion|average|mean|total|sum|number of)\b`)

// asksForData reports whether a message asks for a figure that query_data fits, as against a table's size, which the catalogue's metadata holds.
func asksForData(text string, matches []*candidate) bool {
	if !figureQuestion.MatchString(text) || sizeShaped(text) {
		return false
	}
	return fitsQuery(matches)
}

// readsOnlyCatalogue goes with every message of someone whose role allows no queries, whatever they ask. The model has no tool for one then, and answered that no figure could be found without saying why.
const readsOnlyCatalogue = "(As of this message the person may not query data, though they can read the catalogue, and an administrator can give them the analyst role.)\n"

// noQueryAccess is what the model hears when it asks for a query that the person's role does not allow, or gives a figure without one.
const noQueryAccess = "As of this message the person's role does not allow them to query data, so you have no tool that reads the data itself. If the catalogue does not answer them, tell them that their role does not allow it and that an administrator can get the figure for them or give them the analyst role. Give no figure you have not read."

// claimsChange matches a reply that says a change was made.
var claimsChange = regexp.MustCompile(`(?i)\b(i('ve|’ve| have)? (added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|archived|removed|linked)|(has|have) been (added|tagged|updated|changed|marked|created|set|switched|renamed|deleted|archived|removed|linked)|(is|are) now (tagged|marked|set|named|linked))\b`)

// notChanged is what the model hears when it says it made a change it never asked for.
const notChanged = "You wrote that a change was made, but you did not ask for one in this turn, so nothing changed. If they asked for a change, make the call now, with call_api or the tool that does it: they approve it on a card. If you mean one made earlier in this conversation, say that it was made then. Otherwise do not say that anything was changed."

// mayChange reports whether what fits a message includes a change: an operation that makes one, or a tool of ExtraTools that asks for one.
func mayChange(matches []*candidate, ops map[string]*Operation) bool {
	return slices.ContainsFunc(matches, func(c *candidate) bool {
		if c.Name == toolDraftAgent {
			return true
		}
		op := ops[c.Name]
		return op != nil && op.Effect != EffectRead
	})
}

// queryFirst is what the model hears when it ends a turn that asks for a figure from the data after searches that all found nothing and no other read. Its reply is already shown, so it is asked to add to it, not repeat it.
const queryFirst = "Your reply is shown to the person. Your searches found nothing and nothing else was read, but this may ask for a figure from the company's own data. Search again with one or two words for the thing being counted, read the table you find with fetch, and answer with query_data. If you still find no table that holds it, say so in one short sentence and don't repeat your reply."

// asksBack reports whether a reply asks the person something: a question mark outside code, in any script. A model that asks which period or table is meant has done its job and is never sent back to search.
func asksBack(text string) bool {
	return strings.ContainsAny(withoutCode(text), "?？؟")
}

// withoutCode is text with its fenced code blocks and inline code removed.
func withoutCode(text string) string {
	var b strings.Builder
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		parts := strings.Split(line, "`")
		for i := 0; i < len(parts); i += 2 {
			b.WriteString(parts[i])
		}
		b.WriteString("\n")
	}
	return b.String()
}

// listNouns are the things in Marmot a list answer is made of, and the words for what waits on someone.
var listNouns = regexp.MustCompile(`(?i)\b(attention|waiting|pipelines|assets|tables|topics|dashboards|agents|approvals|runs|failures|terms|products|teams|entries|policies|runbooks|decisions|knowledge)\b`)

// countQuestion is a question for a number, which is answered in words.
var countQuestion = regexp.MustCompile(`(?i)^\W*how (many|much)\b`)

// listShaped reports whether a message asks for a list of things, such as what needs attention, failed pipelines or my assets.
func listShaped(text string) bool {
	return listNouns.MatchString(text) && !countQuestion.MatchString(text)
}

// hintLines lists candidates one to a line.
func hintLines(list []*candidate) string {
	var b strings.Builder
	for _, c := range list {
		if c.Tool {
			fmt.Fprintf(&b, "- %s (tool): %s\n", c.Name, c.UseWhen)
		} else {
			fmt.Fprintf(&b, "- %s (call_api operation): %s%s", c.Name, c.UseWhen, c.Mark)
			if c.Body != "" {
				fmt.Fprintf(&b, "; body such as %s", c.Body)
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// hintText is what the person's turn ends with: what may fit, and what the open page's id is.
func hintText(list []*candidate, page *PageContext) string {
	var b strings.Builder
	if page != nil {
		if k, ok := pageKinds[page.Kind]; ok && k.ID != "" && page.ID != "" {
			fmt.Fprintf(&b, "\n\n(The page's id is %s.)", k.ID)
		}
	}
	if len(list) > 0 {
		b.WriteString("\n\nOperations that may fit:\n")
		b.WriteString(strings.TrimRight(hintLines(list), "\n"))
	}
	return b.String()
}

// smallTalk matches a message that is only a greeting, thanks or acknowledgement.
var smallTalk = regexp.MustCompile(`(?i)^\W*(hi|hello|hey|hiya|morning|good (morning|afternoon|evening)|thanks?( you)?( so much| a lot)?|thx|ta|cheers|ok(ay)?|cool|great|nice|perfect|lovely|got it|brilliant|bye|goodbye|see you)\b[\s\W]*(marmot)?[\s\W]*$`)

// selfCheck is what a turn that ended without a tool call is checked against: whether the message was about Marmot, and what may fit it.
type selfCheck struct {
	about   bool
	matches []*candidate
}

func newSelfCheck(text string, matches []*candidate, lexical bool) *selfCheck {
	return &selfCheck{about: lexical && !smallTalk.MatchString(strings.TrimSpace(text)), matches: matches}
}

// nudge asks the model to look before it answers, once.
func (c *selfCheck) nudge(leaked bool) spoken {
	var said spoken
	if leaked {
		said = told("Your reply wrote a tool call out as text, so nothing ran and the person saw nothing. Make the call with the tool itself.")
	} else {
		said = told("Before you answer: this is about Marmot and you have not looked anything up since the person wrote it. Do not say you cannot until you have looked.")
	}
	if len(c.matches) > 0 {
		said = said.and(told(" Call one of these, or repeat your answer if none fits:\n%s", ownWords(strings.TrimRight(hintLines(c.matches), "\n"))))
	} else {
		said = said.and(told(" Call a tool, or repeat your answer if none fits."))
	}
	return said.and(told(afresh))
}

// assistantTools are the names of every tool the assistant offers, as a regexp alternation.
const assistantTools = plainTools + `|` + ourTools

const (
	// plainTools have a name that could be somebody's table or column, or a word of an answer.
	plainTools = `search|fetch|answer|navigate`
	ourTools   = `get_lineage|search_knowledge|read_knowledge|get_my_attention|list_queryable_sources|query_data|call_api|find_operation|describe_operation|show_items|discover_link|search_docs|read_docs_page|draft_agent|prepare_connection`
	// callOpens is what stands between a tool's name and its first field in a call written as text.
	callOpens = "[*_`]*\\s*(?:(?:```)?json\\s*)?(?:\\(\\s*\\{?|\\{)\\s*[\"']?"
	// plainFields are the fields of the plain tools.
	plainFields = `(?:query|q|kinds?|types?|providers?|tags?|owner|limit|cursor|ids?|question|about|path|label)`
)

// ownItem is one of Marmot's tools or operations in a list, with what the model says of it in brackets, when that has no figure in it. ownName is a tool whose name cannot be somebody's own word, as search can: it is in code marks or is made of several words.
const (
	ownRemark = `(?:[ \t]*\([^\n0-9]*?\))?`
	ownItem   = "`?(?:" + assistantTools + "|(?:get|post|put|patch|delete)[A-Z][A-Za-z]+)\\b`?" + ownRemark
	ownName   = "(?:`(?:" + assistantTools + ")`|(?:" + ourTools + ")\\b)" + ownRemark
)

var (
	// toolCallText matches a bare call to one of the tools followed by JSON at the start of a reply, written as text instead of made.
	toolCallText = regexp.MustCompile(`^\s*<?(?:` + assistantTools + `)\b[^\n]*\{`)
	// toolMarkup matches the chat or tool-call markup a model leaks into its text anywhere: gpt-oss's harmony tokens ("<|channel|>commentary to=functions.search"), a tool written as a tag ("<show_items items=...] />"), and chat or tool tags such as </assistant> or <tool_call>.
	// toolCallFunc matches a tool written as a function call at the start of a line, as Qwen wrote .navigate(path="/pipelines/new?plugin=kafka", label="Add Kafka"), or with its input as JSON after its name, as in navigate({"label": …}) and search {"query": …}. A name that could be somebody's own, as in JavaScript's fetch({url: …}) or a column fetch (type: date), counts with a field of the tool's alone that has a quoted value or a list. The group is a call further on in a line, which is no value of somebody's own code.
	toolCallFunc = regexp.MustCompile(`(?m)^[ \t>\[*_.-]*(?:functions\.)?(?:` +
		`(?:` + plainTools + `)[*_` + "`" + `]*(?:\(\s*` + plainFields + `\s*[=:]|:?\s*(?:(?:` + "```" + `)?json\s*)?(?:\(\s*)?\{\s*["']` + plainFields + `["']\s*:)\s*["'\[{]` +
		`|navigate[*_` + "`" + `]*\s*\(?\s*\{\s*(?:path|label)\s*:\s*["']` +
		`|(?:` + ourTools + `)(?:` + callOpens + `[A-Za-z_]+["']?\s*[=:]|[*_` + "`" + `]*(?:\(["'\[{]|\s*\(?\s*[\[{])))` +
		`|(?:^|[^=\s]\s+|[^\w` + "`" + `=\s])((?:` + ourTools + `)\(\s*[a-z_]+\s*=\s*["'\[{])`)
	// leakedPath is the page a navigate written out names, as path="/plugins" or path: '/plugins'.
	leakedPath  = regexp.MustCompile(`(?i)\bpath["']?\s*[=:]\s*["']([^"'\s]+)["']`)
	leakedLabel = regexp.MustCompile(`(?i)\blabel["']?\s*[=:]\s*["']([^"'\n]{1,60})["']`)
	toolMarkup  = regexp.MustCompile(`(?i)(?:<commentary\s+)?to=functions\.|<\|[a-z_]*\|?>|</?\s*(?:` + assistantTools + `|assistant|user|system|tool|tools|tool_call|tool_calls|tool_use|tool_result|function|functions|function_call|function_calls|invoke|parameter|antml:[a-z_]+|im_start|im_end|start_of_turn|end_of_turn)\b`)
	// foreignCall matches the tool-call markup of other model families, which a gateway can pass through as text: DeepSeek's ｜DSML｜ and <｜ tokens, Mistral's [TOOL_CALLS], and a call written as a bare JSON object.
	foreignCall = regexp.MustCompile(`｜DSML｜|<｜|\[TOOL_CALLS\]|\{\s*"(?:name|tool|function)"\s*:\s*"[a-z_]+"\s*,\s*"(?:arguments|input|parameters)"\s*:|\{\s*"type"\s*:\s*"function"\s*,\s*"name"\s*:\s*"[a-z_]+"\s*,\s*"(?:arguments|input|parameters)"\s*:\s*["{]`)
	// reasoningBlock is a model's reasoning written into its reply, whole; reasoningEnd is the close of one whose opening the gateway dropped, everything before which is reasoning too.
	reasoningBlock = regexp.MustCompile(`(?is)<(think|thinking|reasoning|analysis)\b[^>]*>.*?</(?:think|thinking|reasoning|analysis)\s*>`)
	reasoningEnd   = regexp.MustCompile(`(?is)^.*</(?:think|thinking|reasoning|analysis)\s*>`)
	// reasoningOpen is reasoning that never closed: nothing after it is the answer.
	reasoningOpen = regexp.MustCompile(`(?i)<(?:think|thinking|reasoning|analysis)\b`)
	// ownList is a list of Marmot's own tools or operations in a reply: the heading Marmot gives its hints, which several models copied out with a list under it, and a line that says which tools were used. It must begin with a name no company's own tools or operations have and hold nothing but the list.
	ownList = regexp.MustCompile(`(?m)(?:[ \t]{0,4}[*_]{0,3}\bOperations that may fit:|(?:^|\n{1,3})[ \t>*_-]{0,8}(?:Tools?|Query) used[ \t*_]*:)[\s*_•-]*(?:` + ownName + `|` + ownItem + ` \(tool\)[^\n0-9]*)(?:(?:,| and|, and)[ \t]*` + ownItem + `)*[ \t.*_]*$(?:\n[ \t]*[-*•][ \t]+` + ownItem + `[ \t.]*$)*`)
)

// leakedToolCall reports whether text is or holds a tool call or chat markup written out instead of made.
func leakedToolCall(text string) bool {
	return toolCallText.MatchString(text) || toolMarkup.MatchString(text) || toolCallFunc.MatchString(text) || foreignCall.MatchString(text)
}

// brokenInput is one line that opens as a JSON object with a named field and ends in a brace or quote, however mangled it is between: gpt-oss wrote {"cursor":"","kinds":["asset","..??"],"providers":[]?"}.
var brokenInput = regexp.MustCompile(`^\s*\{\s*"[A-Za-z_]+"\s*:[^\n]*["}\]]\s*$`)

// bareInput reports whether a whole reply is one JSON object, which is a tool's input written out with no tool named, or was meant as one.
func bareInput(text string) bool {
	var in map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &in) == nil {
		return len(in) > 0
	}
	return brokenInput.MatchString(text) || plansCall.MatchString(text)
}

// plansCall is a reply that ends with the call the model means to make next, as gpt-oss wrote "We need to provide ids array of strings. Let's call fetch again." for its answer.
var plansCall = regexp.MustCompile(`(?i)\b(?:let['’]s|let me|we (?:need to|should|will|can)|I (?:need to|should|will|['’]ll))\s+(?:now\s+)?(?:call|run|query|fetch|search|try|use|do)\b[^.!?\n]*[.!?…]?\s*$`)

// leakedNavigate is the page a navigate the model wrote out as text names, when it is a page of Marmot.
func leakedNavigate(text string) (path, label string, ok bool) {
	at := strings.Index(text, "navigate")
	if at < 0 {
		return "", "", false
	}
	rest := text[at:]
	m := leakedPath.FindStringSubmatch(rest)
	if m == nil {
		return "", "", false
	}
	path, ok = cleanPath(m[1])
	if !ok || !KnownPage(path) {
		return "", "", false
	}
	label = path
	if l := leakedLabel.FindStringSubmatch(rest); l != nil {
		label = truncate(oneLine(l[1]), 60)
	}
	return path, label, true
}

// withoutLeaks is text cut where leaked tool or chat markup starts, which is never meant for the person: the prose before it is the answer. A list of Marmot's own tools goes too, and what follows it stays.
func withoutLeaks(text string) string {
	if strings.Contains(text, "</") {
		text = reasoningBlock.ReplaceAllString(text, "")
		text = reasoningEnd.ReplaceAllString(text, "")
	}
	text = strings.TrimLeft(text, " \t\r\n")
	if toolCallText.MatchString(text) {
		return ""
	}
	cut := -1
	// It is read again with every piece of a reply that streams, so each pattern runs only where there is a sign it can match
	for signs, re := range map[string]*regexp.Regexp{"<=": toolMarkup, "({": toolCallFunc, "{｜[": foreignCall, "<": reasoningOpen} {
		if !strings.ContainsAny(text, signs) {
			continue
		}
		loc := re.FindStringSubmatchIndex(text)
		if loc == nil {
			continue
		}
		at := loc[0]
		if len(loc) > 2 && loc[2] >= 0 {
			at = loc[2]
		}
		if cut < 0 || at < cut {
			cut = at
		}
	}
	if cut >= 0 {
		before := strings.TrimRight(text[:cut], " \t\r\n")
		// What follows a code block with a call in it is said to the person again
		if out := withoutOpenFence(before); out != before {
			if end := closedFence.FindStringIndex(text[cut:]); end != nil {
				if after := strings.TrimSpace(text[cut+end[1]:]); after != "" {
					return withoutLeaks(out + "\n\n" + after)
				}
			}
			before = out
		}
		text = before
	}
	// Someone who asks which tools were used gets the list
	if strings.Contains(text, " used") || strings.Contains(text, " may fit") {
		if left := strings.TrimSpace(ownList.ReplaceAllString(text, "")); left != "" && ownList.MatchString(text) {
			return left
		}
	}
	return text
}

// findOperations answers find_operation: the operations that fit a query or are named by it, best first, each with its parameters and an example call. An exact name comes back first with its whole body schema, which is what describe_operation used to give.
func findOperations(query string) string {
	ops, list, err := Operations()
	if err != nil {
		return err.Error()
	}
	var found []*Operation
	if op := lookupOperation(ops, list, strings.TrimSpace(query)); op != nil {
		found = append(found, op)
	}
	matched, _ := match(query, nil, func(string) bool { return false })
	for _, c := range matched {
		if op := ops[c.Name]; op != nil && (len(found) == 0 || found[0] != op) {
			found = append(found, op)
		}
	}
	if len(found) > maxHints {
		found = found[:maxHints]
	}
	if len(found) == 0 {
		return "No operation fits that. Try other words, or one of the catalogue tools."
	}
	type param struct {
		Name        string `json:"name"`
		In          string `json:"in"`
		Required    bool   `json:"required,omitempty"`
		Description string `json:"description,omitempty"`
	}
	type entry struct {
		Name    string          `json:"name"`
		Effect  Effect          `json:"effect"`
		UseWhen string          `json:"use_when"`
		Covered string          `json:"use_instead,omitempty"`
		Params  []param         `json:"params,omitempty"`
		Body    json.RawMessage `json:"body,omitempty"`
		Fields  []string        `json:"body_fields,omitempty"`
		Example map[string]any  `json:"example_call"`
	}
	out := make([]entry, 0, len(found))
	for i, op := range found {
		e := entry{Name: op.Name, Effect: op.Effect, UseWhen: useWhen(op), Covered: op.Covered, Example: exampleCall(op)}
		for _, p := range op.Params {
			e.Params = append(e.Params, param{p.Name, p.In, p.Required, truncate(p.Description, 120)})
		}
		if len(op.Body) > 0 {
			if i == 0 {
				e.Body = op.Body
			} else {
				e.Fields = bodyFields(op.Body)
			}
		}
		out = append(out, e)
	}
	raw, _ := json.Marshal(out) //nolint:errcheck // plain values always marshal
	return string(raw)
}

func bodyFields(schema json.RawMessage) []string {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return nil
	}
	out := make([]string, 0, len(s.Properties))
	for k := range s.Properties {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// exampleCall is call_api's input for an operation, with placeholders for its values.
func exampleCall(op *Operation) map[string]any {
	ex := map[string]any{"operation": op.Name}
	path, query := map[string]string{}, map[string]string{}
	for _, p := range op.Params {
		switch {
		case p.In == "path":
			path[p.Name] = "<" + p.Name + ">"
		case p.Required:
			query[p.Name] = "<" + p.Name + ">"
		}
	}
	if len(path) > 0 {
		ex["path_params"] = path
	}
	if len(query) > 0 {
		ex["query"] = query
	}
	if body := exampleBody(op); body != nil {
		ex["body"] = body
	}
	if op.Effect != EffectRead {
		ex["reason"] = "One short sentence on what this changes and why."
	}
	return ex
}

var notAlnum = regexp.MustCompile(`[^a-z0-9]`)

func normalName(s string) string { return notAlnum.ReplaceAllString(strings.ToLower(s), "") }

// lookupOperation finds an operation by its name, by an alias, or by either written another way, such as get_assets_stale.
func lookupOperation(ops map[string]*Operation, list []*Operation, name string) *Operation {
	if op, ok := ops[name]; ok {
		return op
	}
	n := normalName(name)
	if n == "" {
		return nil
	}
	for _, op := range list {
		if normalName(op.Name) == n {
			return op
		}
		for _, a := range op.Alias {
			if normalName(a) == n {
				return op
			}
		}
	}
	return nil
}

// nearOperations names the operations closest to a name the model made up.
func nearOperations(name string) []string {
	matched, _ := match(name, nil, func(string) bool { return false })
	out := make([]string, 0, 3)
	for _, c := range matched {
		if len(out) == 3 {
			break
		}
		out = append(out, c.Name)
	}
	return out
}

// fitScore is the least a question's own words must score for a tool it is meant to lead to: a little above minScore, so a suggested question is one Marmot would clearly know how to answer.
const fitScore = 3.0

// Fit reports whether a question asked on Home would be pointed at one of tools: one of them is among the hints Marmot names for it there, and the question's words alone score at least fitScore for it. A greeting or thanks fits nothing. Suggested questions are held to it, so each one offered is one Marmot is steered to answer well.
func Fit(text string, tools []string) bool {
	if smallTalk.MatchString(strings.TrimSpace(text)) {
		return false
	}
	matched, _ := match(text, &PageContext{Kind: "home"}, nil)
	qs := map[string]bool{}
	for _, w := range words(text) {
		qs[w] = true
	}
	for _, c := range matched {
		if !slices.Contains(tools, c.Name) {
			continue
		}
		var s float64
		for w := range qs {
			s += c.terms[w] * idf[w]
		}
		if s >= fitScore {
			return true
		}
	}
	return false
}

// effectMark says in a list of operations that one changes or removes something, which waits for the person on a card.
func effectMark(e Effect) string {
	if e == EffectRead {
		return ""
	}
	return " [" + string(e) + "]"
}
