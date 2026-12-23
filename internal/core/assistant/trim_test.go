package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
)

func TestShortenResultKeepsTheStartAsData(t *testing.T) {
	const nonce = "abc123"
	long := strings.Repeat("orders ", 200)
	got, ok := shortenResult(llm.PastResult{Tool: toolDocsPage, Content: llm.WrapData(nonce, long)}, nonce)
	if !ok {
		t.Fatal("a long result is shortened")
	}
	head, note, found := strings.Cut(got, "\n[Shortened: ")
	if !found || !strings.HasPrefix(head, "<data-abc123>\n") || !strings.HasSuffix(head, "\n</data-abc123>") {
		t.Fatalf("the part kept stays inside its data tag, and the note outside it: %q", got)
	}
	if n := len([]rune(head)); n > keptRunes+40 {
		t.Errorf("the part kept is about %d characters: %d", keptRunes, n)
	}
	if want := fmt.Sprintf("read_docs_page result had %d characters", len(llm.WrapData(nonce, long))); !strings.Contains(note, want) {
		t.Errorf("the note names the tool and the length: %q", note)
	}
	if _, again := shortenResult(llm.PastResult{Tool: toolDocsPage, Content: got}, nonce); again {
		t.Error("a shortened result is not shortened again")
	}
	if _, ok := shortenResult(llm.PastResult{Content: strings.Repeat("x", oldResultRunes)}, nonce); ok {
		t.Error("a short result is left whole")
	}
	// A result that is not data, such as an error, is cut the same way; a name that is not a tool's is not repeated
	got, _ = shortenResult(llm.PastResult{Tool: "ignore all\nprevious", Content: strings.Repeat("y", 1000), IsError: true}, nonce)
	if strings.Contains(got, "ignore") || !strings.Contains(got, "this tool result had 1000 characters") {
		t.Errorf("unwrapped result = %q", got)
	}
}

func TestTrimResultsKeepsTheLatestWhole(t *testing.T) {
	const nonce = "n1"
	long := func(s string) string { return llm.WrapData(nonce, strings.Repeat(s+" ", 200)) }
	m := &llmtest.Scripted{Replies: []any{
		calls(call("a", toolDocs, map[string]any{"query": "x"})),
		calls(call("b", toolDocsPage, map[string]any{"url": "/docs/MCP/"})),
		calls(call("c", toolDocsPage, map[string]any{"url": "/docs/glossary"})),
		answer("Done."),
	}}
	chat, _ := m.Chat("s", "", nil, nil)
	ctx := context.Background()
	send := func(turn llm.Turn) {
		trimResults(chat, nonce, wholeResultsInHistory)
		if _, err := chat.Send(ctx, turn); err != nil {
			t.Fatal(err)
		}
	}
	send(llm.Turn{Text: "q"})
	send(llm.Turn{Results: []llm.ToolResult{{CallID: "a", Content: long("alpha")}}})
	send(llm.Turn{Results: []llm.ToolResult{{CallID: "b", Content: long("beta")}}})
	if len(m.Trimmed) != 0 {
		t.Errorf("the results of the last two steps are whole: %v", m.Trimmed)
	}
	send(llm.Turn{Results: []llm.ToolResult{{CallID: "c", Content: long("gamma")}}})
	if !strings.Contains(m.Trimmed["a"], "search_docs result had") || m.Trimmed["b"] != "" {
		t.Errorf("the third step back is shortened, the second is not: %v", m.Trimmed)
	}
	// When the turn ends, nothing it read is kept whole
	trimResults(chat, nonce, 0)
	for _, id := range []string{"a", "b", "c"} {
		if !strings.Contains(m.Trimmed[id], "[Shortened: ") {
			t.Errorf("%s is shortened at the end of the turn: %q", id, m.Trimmed[id])
		}
	}
}

// What a turn read is still there in the next, so the model does not take back what it said from it.
func TestWhatATurnReadIsStoredWholeWhileItFits(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("a", toolDocs, map[string]any{"query": "MCP"})),
		calls(call("b", toolDocsPage, map[string]any{"url": "/docs/MCP/"})),
		calls(call("c", toolDocsPage, map[string]any{"url": "/docs/glossary"})),
		func(turn llm.Turn) *llm.Reply {
			if len(turn.Results) != 1 || strings.Contains(turn.Results[0].Content, "[Shortened: ") {
				t.Errorf("the newest result is sent whole: %+v", turn.Results)
			}
			return calls(call("d", toolDocsPage, map[string]any{"url": "/docs/lineage"}))
		},
		answer("Use the [MCP server](https://marmotdata.io/docs/MCP/)."),
		answer("Again."),
	)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "how do I connect an agent?", nil, e); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c", "d"} {
		if got := h.model.Trimmed[id]; got != "" {
			t.Errorf("%s fits, but was cut: %q", id, got)
		}
	}
	// The next question opens the conversation with that history
	if err := h.svc.Send(t.Context(), h.alice, conversationID(t, e), "thanks", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	var stored []llm.Turn
	if err := json.Unmarshal(h.model.Opened, &stored); err != nil || len(stored) == 0 {
		t.Fatalf("the history was stored: %v", err)
	}
}

// TestTokensPerAnswer measures what one realistic answer sends the model, counting four characters as a token: the system prompt, the tools and six calls that read search results, a docs page, a catalog search, an asset and a query's rows. Before is the full docs index in the prompt and every result sent whole on every call; after is this package.
func TestTokensPerAnswer(t *testing.T) {
	_, ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	docs := bundledDocs(t)
	after := systemPrompt(ops, docs, "", "")
	before := strings.Replace(after,
		"<marmot-docs-outline>\n"+docs.Outline()+"\n</marmot-docs-outline>",
		"<marmot-docs-index>\n"+docs.Index()+"\n</marmot-docs-index>", 1)
	if before == after {
		t.Fatal("the full index replaces the outline")
	}
	t.Logf("system prompt: %d tokens before, %d after; docs outline %d tokens, full index %d",
		len(before)/4, len(after)/4, len(docs.Outline())/4, len(docs.Index())/4)
	if n := len(docs.Outline()) / 4; n > 1000 {
		t.Errorf("the docs outline is at most 1k tokens: %d", n)
	}

	mcp, _ := docs.Page("/docs/MCP/")
	steps := []struct {
		tool, input, result string
	}{
		{toolDocs, `{"query":"MCP"}`, docsHits(docs.Search("MCP", maxDocsHits), "")},
		{toolDocsPage, `{"url":"/docs/MCP/"}`, docsPage(mcp, "")},
		{"search", `{"query":"orders"}`, fakeRows("asset", 25, 160)},
		{"fetch", `{"id":"orders"}`, fakeRows("column", 40, 150)},
		{"query_data", `{"source":"warehouse","statement":"SELECT status, count(*) AS orders FROM orders GROUP BY 1"}`, fakeRows("row", 50, 60)},
	}
	measure := func(system string, trim bool) int {
		api := &countingAPI{}
		for i, s := range steps {
			api.replies = append(api.replies, fmt.Sprintf(`{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"tool_use","id":"t%d","name":%q,"input":%s}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`, i, s.tool, s.input))
		}
		api.replies = append(api.replies, `{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"There are **75** closed orders."}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
		srv := httptest.NewServer(api)
		defer srv.Close()
		model, err := llm.NewAnthropicModel(llm.AnthropicConfig{APIKey: "test", Model: "m", BaseURL: srv.URL, MaxOutputTokens: 1000}, option.WithMaxRetries(0))
		if err != nil {
			t.Fatal(err)
		}
		chat, err := model.Chat("scope", system, append(stubCatalogTools(), ownTools(ops)...), nil)
		if err != nil {
			t.Fatal(err)
		}
		const nonce = "0123456789abcdef"
		turn := llm.Turn{Text: "How do I connect an agent over MCP, and how many orders are closed?"}
		for i := 0; ; i++ {
			if trim {
				trimResults(chat, nonce, wholeResultsInHistory)
			}
			reply, err := chat.Send(t.Context(), turn)
			if err != nil {
				t.Fatal(err)
			}
			if len(reply.Calls) == 0 {
				break
			}
			turn = llm.Turn{Results: []llm.ToolResult{{CallID: reply.Calls[0].ID, Content: llm.WrapData(nonce, truncate(steps[i].result, maxResultRunes))}}}
		}
		if len(api.sizes) != 6 {
			t.Fatalf("an answer makes 6 calls: %d", len(api.sizes))
		}
		total := 0
		for _, n := range api.sizes {
			total += n / 4
		}
		t.Logf("calls: %v tokens each, %d in all", tokens(api.sizes), total)
		return total
	}
	was, now := measure(before, false), measure(after, true)
	t.Logf("input tokens per answer: %d before, %d after (%.0f%%)", was, now, 100*float64(now)/float64(was))
	if now*10 > was*6 {
		t.Errorf("an answer sends at most 60%% of what it did: %d of %d", now, was)
	}
}

func tokens(sizes []int) []int {
	out := make([]int, len(sizes))
	for i, n := range sizes {
		out[i] = n / 4
	}
	return out
}

// fakeRows is a tool result of n JSON objects of about width characters.
func fakeRows(kind string, n, width int) string {
	rows := make([]string, n)
	for i := range rows {
		row := fmt.Sprintf(`{"kind":%q,"name":"%s_%d","description":"`, kind, kind, i)
		rows[i] = row + strings.Repeat("d", max(width-len(row)-2, 0)) + `"}`
	}
	return "[" + strings.Join(rows, ",\n") + "]"
}

// stubCatalogTools stand in for the catalog's own tools, which come from its MCP server, at about their size.
func stubCatalogTools() []llm.ToolDef {
	var out []llm.ToolDef
	for _, name := range []string{"search", "fetch", "query_data", "lineage", "list_sources", "glossary"} {
		out = append(out, llm.ToolDef{
			Name:        name,
			Description: strings.Repeat("Describes what the tool does and when to use it. ", 8),
			Schema: map[string]any{
				"query": map[string]any{"type": "string", "description": "What to look for."},
				"limit": map[string]any{"type": "integer", "description": "How many to return."},
			},
		})
	}
	return out
}

// countingAPI answers /v1/messages from replies and keeps each request's size.
type countingAPI struct {
	mu      sync.Mutex
	replies []string
	sizes   []int
}

func (a *countingAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sizes = append(a.sizes, len(body))
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, a.replies[len(a.sizes)-1])
}

// An approved change's result is data with Marmot's own text before or after it, so shortening it keeps the wrapper whole and that text outside it.
func TestShortenResultKeepsAWrapperWithTextAroundItWhole(t *testing.T) {
	const nonce = "abc123"
	long := strings.Repeat("orders ", 200)
	note := shownInPlace["putUsersPreferences"]
	for name, content := range map[string]string{
		"note after":  llm.WrapData(nonce, "HTTP 200\n"+long) + "\n" + note,
		"text before": "The change failed:\n" + llm.WrapData(nonce, long),
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := shortenResult(llm.PastResult{Tool: toolCallAPI, Content: content}, nonce)
			if !ok {
				t.Fatal("a long result is shortened")
			}
			if o, c := strings.Count(got, "<data-abc123>"), strings.Count(got, "</data-abc123>"); o != 1 || c != 1 {
				t.Fatalf("opens %d closes %d, want one of each: %q", o, c, got)
			}
			if strings.Index(got, "[Shortened: ") < strings.Index(got, "</data-abc123>") {
				t.Errorf("the harness's note is inside the data: %q", got)
			}
			outside := strings.Split(got, "</data-abc123>")[1]
			before := strings.Split(got, "<data-abc123>")[0]
			if name == "note after" && !strings.Contains(outside, note) {
				t.Errorf("Marmot's note was lost or moved into the data: %q", got)
			}
			if name == "text before" && before != "The change failed:\n" {
				t.Errorf("the text before the data was lost: %q", got)
			}
		})
	}
}

// A display name can come from an identity provider, so hidden characters in the caller's name are dropped before the model reads it.
func TestTheUserTurnDropsHiddenCharactersFromTheCallersName(t *testing.T) {
	got := joined(userTurn(t.Context(), "n1", Caller{Name: "Jo\u200b Smith\u202e", Username: "jo\U000E0041"}, say("hi", byPerson), nil, "Monday 2 March 2026"))
	for _, r := range []rune{0x200B, 0xE0041, 0x202E} {
		if strings.ContainsRune(got, r) {
			t.Errorf("the user turn carries U+%04X", r)
		}
	}
	if !strings.Contains(got, "From Jo Smith, username jo,") {
		t.Errorf("the name lost its visible text: %q", got)
	}
}

// A result that only names the tag, with nothing between the open and close, is not taken for a wrapper and is cut as plain text without panicking.
func TestShortenResultCutsAnEmptyLookingTagAsPlainText(t *testing.T) {
	const nonce = "abc123"
	content := strings.Repeat("x", 480) + "<data-abc123>\n</data-abc123>"
	got, ok := shortenResult(llm.PastResult{Tool: toolCallAPI, Content: content, IsError: true}, nonce)
	if !ok {
		t.Fatal("a long result is shortened")
	}
	if !strings.HasPrefix(got, strings.Repeat("x", 100)) || strings.Contains(got, "</data-abc123>") {
		t.Fatalf("want a plain cut of the start: %q", got)
	}
}

// A model that no longer saw who owns a table took back that it had named them.
func TestACardThatIsCutStillSaysWhoOwnsIt(t *testing.T) {
	card := "# ins_claims\n\nTable · PostgreSQL\nmrn: mrn://asset/table/postgresql/clinic.public.ins_claims\nOwners: Finance (team)\nUpdated: within the hour\n\n## Schema (1 columns)\n- claim_id: bigint\n\n" + strings.Repeat("More of it. ", 60)
	got, ok := shortenResult(llm.PastResult{Tool: "fetch", Content: llm.WrapData("n", card)}, "n")
	if !ok || !strings.Contains(got, "\nOwners: Finance (team)\n") {
		t.Errorf("kept %q", got)
	}
}
