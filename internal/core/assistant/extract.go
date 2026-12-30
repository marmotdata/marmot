package assistant

import (
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// listOperations are the list-returning reads people most often ask about, whose results become rows under the answer when the model does not call show_items itself. Saved queries are left out: show_items has no kind for them.
var listOperations = map[string]func([]byte) []itemRef{
	"getRuns":           pluginRunRefs,
	"getIngestionRuns":  jobRunRefs,
	"getAssetsMyAssets": assetListRefs,
	"getAssetsStale":    staleAssetRefs,
	"listRecentItems":   recentRefs,
	"getTaskOverview":   agentOverviewRefs,
	"listTasks":         agentListRefs,
	"listTaskRuns":      agentRunRefs,
	"listTaskResults":   agentRunRefs,
	"listTaskProposals": agentChangeRefs,
}

// extractRefs reads the things a call_api result lists, as show_items refs, or nil for an operation that lists none of them.
func extractRefs(operation string, body []byte) []itemRef {
	f, ok := listOperations[operation]
	if !ok {
		return nil
	}
	return f(body)
}

// attentionLine is one line of what get_my_attention answers: the thing's name linked to its page, then what it waits for.
var attentionLine = regexp.MustCompile(`(?m)^- \[(?:\\.|[^\]\\])*\]\(([^)\s]+)\): (.*)$`)

// attentionStates are the words get_my_attention gives a thing's state in, with that state.
var attentionStates = []struct{ words, status string }{
	{"last run failed", "failed"}, {"review overdue", "overdue"}, {"due a review", "review_due"}, {"in review", "in_review"}, {"proposed", "proposed"}, {"draft", "draft"},
}

// attentionPages are the kinds of thing get_my_attention links to, by the part of a page's path before its id. A page of any other kind makes no row.
var attentionPages = map[string]string{"knowledge": "knowledge", "plugins": "pipeline", "runs": "pipeline"}

// attentionRefs reads what get_my_attention lists from the page each line links to. A line with no link, on an instance that does not know its own address, lists nothing.
func attentionRefs(text string) []itemRef {
	var out []itemRef
	for _, m := range attentionLine.FindAllStringSubmatch(text, -1) {
		u, err := url.Parse(m[1])
		if err != nil {
			continue
		}
		segs := pathSegments(u.Path)
		if len(segs) < 2 {
			continue
		}
		page := segs[len(segs)-2]
		ref := itemRef{Kind: attentionPages[page], ID: segs[len(segs)-1]}
		// Pipelines may be on a page of a build's own
		if page == path.Base(consolepages.Pipelines) {
			ref.Kind = "pipeline"
		}
		if ref.Kind == "" {
			continue
		}
		for _, st := range attentionStates {
			if strings.Contains(m[2], st.words) {
				ref.Status = st.status
				break
			}
		}
		out = append(out, ref)
	}
	return out
}

func agentOverviewRefs(body []byte) []itemRef {
	var r struct {
		Waiting []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			CreatedAt string `json:"created_at"`
		} `json:"waiting"`
		Running []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			StartedAt string `json:"started_at"`
		} `json:"running"`
		Upcoming []struct {
			TaskID string `json:"task_id"`
		} `json:"upcoming"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, w := range r.Waiting {
		out = append(out, itemRef{Kind: "change", ID: w.ID, Status: w.Status, Time: w.CreatedAt})
	}
	for _, run := range r.Running {
		out = append(out, itemRef{Kind: "agent_run", ID: run.ID, Status: run.Status, Time: run.StartedAt})
	}
	// An upcoming run's time is in the future, so the agent's own last run gives the row its time
	for _, u := range r.Upcoming {
		out = append(out, itemRef{Kind: "agent", ID: u.TaskID})
	}
	return out
}

func agentListRefs(body []byte) []itemRef {
	var r struct {
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, t := range r.Tasks {
		out = append(out, itemRef{Kind: "agent", ID: t.ID})
	}
	return out
}

func agentRunRefs(body []byte) []itemRef {
	refs := jobRunRefs(body)
	for i := range refs {
		refs[i].Kind = "agent_run"
	}
	return refs
}

func agentChangeRefs(body []byte) []itemRef {
	var r struct {
		Proposals []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			ProposedAt string `json:"proposed_at"`
		} `json:"proposals"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, p := range r.Proposals {
		out = append(out, itemRef{Kind: "change", ID: p.ID, Status: p.Status, Time: p.ProposedAt})
	}
	return out
}

func pluginRunRefs(body []byte) []itemRef {
	var r struct {
		Runs []struct {
			ID          string `json:"id"`
			Status      string `json:"status"`
			StartedAt   string `json:"started_at"`
			CompletedAt string `json:"completed_at"`
		} `json:"runs"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, run := range r.Runs {
		out = append(out, itemRef{Kind: "run", ID: run.ID, Status: run.Status, Time: firstOf(run.CompletedAt, run.StartedAt)})
	}
	return out
}

func jobRunRefs(body []byte) []itemRef {
	var r struct {
		Runs []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			CreatedAt  string `json:"created_at"`
			StartedAt  string `json:"started_at"`
			FinishedAt string `json:"finished_at"`
		} `json:"runs"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, run := range r.Runs {
		out = append(out, itemRef{Kind: "run", ID: run.ID, Status: run.Status, Time: firstOf(run.FinishedAt, run.StartedAt, run.CreatedAt)})
	}
	return out
}

// assetKind is show_items' kind for an asset of the given type: knowledge entries are assets underneath.
func assetKind(assetType string) string {
	if _, ok := knowledge.KindOfType(assetType); ok {
		return "knowledge"
	}
	return "asset"
}

func assetListRefs(body []byte) []itemRef {
	var r struct {
		Assets []struct {
			ID   string `json:"id"`
			MRN  string `json:"mrn"`
			Type string `json:"type"`
		} `json:"assets"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, a := range r.Assets {
		out = append(out, itemRef{Kind: assetKind(a.Type), ID: firstOf(a.ID, a.MRN)})
	}
	return out
}

func staleAssetRefs(body []byte) []itemRef {
	var r struct {
		Assets []struct {
			ID              string `json:"id"`
			MRN             string `json:"mrn"`
			LastRefreshedAt string `json:"last_refreshed_at"`
		} `json:"assets"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, a := range r.Assets {
		out = append(out, itemRef{Kind: "asset", ID: firstOf(a.ID, a.MRN), Status: "stale", Time: a.LastRefreshedAt})
	}
	return out
}

func recentRefs(body []byte) []itemRef {
	var r struct {
		Items []struct {
			Kind     string `json:"kind"`
			ID       string `json:"id"`
			MRN      string `json:"mrn"`
			Type     string `json:"type"`
			ViewedAt string `json:"viewed_at"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var out []itemRef
	for _, it := range r.Items {
		switch it.Kind {
		case "asset":
			out = append(out, itemRef{Kind: assetKind(it.Type), ID: firstOf(it.ID, it.MRN), Time: it.ViewedAt})
		case "glossary_term", "data_product":
			out = append(out, itemRef{Kind: it.Kind, ID: it.ID, Time: it.ViewedAt})
		}
		// A saved query has no row kind
	}
	return out
}

// searchHit is one result line of the catalogue's search as it renders them: "- name (kind, type) [flags]", then "  id: …" on the next line.
var searchHit = regexp.MustCompile(`^- (.*) \((asset|knowledge|term|data_product|team)(?:, [^()]*)?\)((?: \[[^\]]*\])*)$`)

// searchKinds maps the catalogue's search kinds to show_items' kinds.
var searchKinds = map[string]string{"asset": "asset", "knowledge": "knowledge", "term": "glossary_term", "data_product": "data_product", "team": "team"}

// searchRefs reads the results of the catalogue's search tool from its text.
func searchRefs(text string) []itemRef {
	var out []itemRef
	lines := strings.Split(text, "\n")
	for i := 0; i+1 < len(lines); i++ {
		m := searchHit.FindStringSubmatch(strings.TrimRight(lines[i], " \r"))
		if m == nil {
			continue
		}
		id, ok := strings.CutPrefix(strings.TrimRight(lines[i+1], " \r"), "  id: ")
		// Older output put the date on the id line ("id: …; updated 2026-12-07"), which made the id unreadable
		id, _, _ = strings.Cut(id, "; ")
		if !ok || strings.TrimSpace(id) == "" {
			continue
		}
		ref := itemRef{Kind: searchKinds[m[2]], ID: strings.TrimSpace(id), name: strings.TrimSpace(m[1]), listed: true}
		if strings.Contains(m[3], "[stale") {
			ref.Status = "stale"
		}
		out = append(out, ref)
	}
	return out
}

// fetchCard is the head of one card fetch renders: "# name", then the asset's type and providers or a glossary term, data product or team in brackets, then its mrn and id.
var fetchCard = regexp.MustCompile(`(?m)^# (.+?)(?: \((glossary term|data product|team)\))?\n(?:([^\n]+)\n)?(?:mrn: (\S+)\n)?id: (\S+)$`)

// fetchKinds maps the kinds fetch names in a card's heading to show_items' kinds.
var fetchKinds = map[string]string{"glossary term": "glossary_term", "data product": "data_product", "team": "team"}

// fetchRefs reads what fetch read in full, each with its name, so a row is shown only when the answer names it.
func fetchRefs(text string) []itemRef {
	var out []itemRef
	for _, m := range fetchCard.FindAllStringSubmatch(text, -1) {
		name := strings.TrimSpace(m[1])
		if kind := fetchKinds[m[2]]; kind != "" {
			// A term, product or team has its id straight after the heading
			if m[3] != "" || m[4] != "" {
				continue
			}
			out = append(out, itemRef{Kind: kind, ID: m[5], name: name})
			continue
		}
		if m[3] == "" {
			continue
		}
		// An asset's second line is its type, then " in " and its providers; the MRN is the id search gives, so both find the same row
		assetType, _, _ := strings.Cut(m[3], " in ")
		out = append(out, itemRef{Kind: assetKind(strings.TrimSpace(assetType)), ID: firstOf(m[4], m[5]), name: name})
	}
	return out
}

func firstOf(s ...string) string {
	for _, v := range s {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// maxFoundRefs bounds what one turn keeps for its rows, so resolving them stays a few reads.
const maxFoundRefs = 2 * maxItems

// turnRows is what one turn looked up that could be shown as rows, and whether the model showed rows or offered a page itself.
type turnRows struct {
	refs  []itemRef
	shown bool
	// held is the rows the model showed, kept until its answer is written
	held [][]Item
	// cards is the queries that ran, kept until the answer is written so each card follows the sentence that reads it
	cards     []*QueryCard
	navigated []string
	// learned is set once a search gave what Marmot worked out by itself
	learned bool
	// prepared counts the buttons to connect a source
	prepared int
	// docsRead is the documentation pages the turn read, by address
	docsRead []string
	// more is the last search that found more than it returned, as Discover's filters
	more *discoverInput
	// narrowed is set when the rows were cut to what the answer names, so the rest of a search is not offered
	narrowed bool
	// searches counts the catalogue searches the turn ran, found is set once one found something, and wordSearches counts the extra searches run word by word
	searches     int
	found        bool
	wordSearches int
	// catalogue is the providers and types search filters are spelled as, read once a turn when namesRead is set
	catalogue *catalogueNames
	namesRead bool
	// tables is what the turn read of the tables its queries read, for the note beside each query's result
	tables *noteTables
	// asked is what the person wrote, empty in a turn that carries on after a decision
	asked string
	// now is when the turn began
	now time.Time
	// read is what the conversation has read
	read *evidence
	// values is what the turn's results have shown the columns of its queries to hold (querychecks.go)
	values map[string]*heldValues
	// look runs a statement that lists a column's values, or gives nil when it may not or could not, and looks is how many it ran (querychecks.go)
	look  func(source, statement, column string) *queryResult
	looks int
	// listed is where the values that those statements gave came from
	listed []sensitivity.Origin
	// from is where the result being read came from, and drew is the origins of the earlier results that the note on it repeats something of (querychecks.go)
	from sensitivity.Origin
	drew []sensitivity.Origin
	// mayHave reports whether the turn may go on with what another statement gives, or with here set whether the model in use may have it itself. It is nil when anything may be had
	mayHave func(from sensitivity.Origin, here bool) bool
	// stays is set once the turn can no longer begin again on another model
	stays bool
}

const knownIDsHeading = "\n\nThe ids found so far, to copy whole:"

// knownIDs is what a lookup by an id that is not one is told: the ids the turn's searches found. gpt-oss cuts a long MRN short, as mrn://asset/table/post..., and then guesses at the rest of it.
func (t *turnRows) knownIDs() string {
	var ids []string
	for _, r := range t.refs {
		if r.Kind == "asset" && !slices.Contains(ids, r.ID) && len(ids) < 10 {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	return knownIDsHeading + "\n- " + strings.Join(ids, "\n- ")
}

// searchMore is how the catalogue's search says it returned only some of what matched.
var searchMore = regexp.MustCompile(`(?m)^(?:Results \d+ to \d+ for .*; there are more\.|(\d+) results match .*; showing \d+ to (\d+)\.)$`)

// searched notes a search that matched more than it returned, so the rest can be offered on Discover.
func (t *turnRows) searched(input []byte, text string) {
	m := searchMore.FindStringSubmatch(text)
	if m == nil || (m[1] != "" && m[1] == m[2]) {
		return
	}
	var in struct {
		Query     string   `json:"query"`
		Kinds     []string `json:"kinds"`
		Types     []string `json:"types"`
		Providers []string `json:"providers"`
		Tags      []string `json:"tags"`
		Owner     string   `json:"owner"`
	}
	if json.Unmarshal(input, &in) != nil {
		return
	}
	d := discoverInput{Query: in.Query, Types: in.Types, Providers: in.Providers, Tags: in.Tags, Owner: in.Owner}
	if len(in.Kinds) == 1 {
		d.Kind = in.Kinds[0]
	}
	t.more = &d
}

func (t *turnRows) add(refs []itemRef) {
	for _, r := range refs {
		if len(t.refs) >= maxFoundRefs {
			return
		}
		if r.Kind != "" && strings.TrimSpace(r.ID) != "" {
			t.refs = append(t.refs, r)
		}
	}
}

// autoRows are the rows to put under an answer the model gave without showing rows itself: what the turn's reads found, resolved as the person. Things it only read in full count when the answer names them, and so do a search's hits when the answer came from a query, whose card shows the source: the search only found the table. None when the model showed rows itself, when nothing was found, or when the answer is about one thing it already offered a button to.
func (t *turnRows) autoRows(answer string, resolve func([]itemRef) []Item) []Item {
	if t == nil || t.shown || len(t.refs) == 0 {
		return nil
	}
	// Markdown escapes such as sessions\_daily would hide a name
	lower := strings.ToLower(strings.ReplaceAll(answer, `\`, ""))
	named := make([]bool, len(t.refs))
	anyNamed := false
	for i, r := range t.refs {
		named[i] = r.name != "" && mentions(lower, strings.ToLower(r.name))
		anyNamed = anyNamed || named[i]
	}
	refs := make([]itemRef, 0, len(t.refs))
	for i, r := range t.refs {
		switch {
		case r.name == "" || named[i]:
			refs = append(refs, r)
		case r.listed && !anyNamed && len(t.cards) == 0:
			refs = append(refs, r)
		case r.listed:
			t.narrowed = true
		}
	}
	if len(refs) == 0 {
		return nil
	}
	items := resolve(refs)
	if len(items) == 1 {
		for _, p := range t.navigated {
			if items[0].Href != "" && pathOnly(p) == pathOnly(items[0].Href) {
				return nil
			}
		}
	}
	return items
}

// mentions reports whether text names name as a whole word, so an answer about sessions_daily does not also name sessions or web_sessions_daily. Both are lower case.
func mentions(text, name string) bool {
	for from := 0; ; {
		at := strings.Index(text[from:], name)
		if at < 0 {
			return false
		}
		at += from
		end := at + len(name)
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if (at == 0 || !wordRune(before)) && (end == len(text) || !wordRune(after)) {
			return true
		}
		from = at + 1
	}
}

func wordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
