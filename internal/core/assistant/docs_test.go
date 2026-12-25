package assistant

import (
	"reflect"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/marmotdocs"
)

func bundledDocs(t *testing.T) *marmotdocs.Docs {
	t.Helper()
	docs, err := marmotdocs.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

// A prompt cache matches byte for byte, so the prompt is the same on every turn, and with it the tools.
func TestTheSystemPromptNeverChanges(t *testing.T) {
	first := systemPrompt()
	h := newHarness(t, PlanLimits{}, answer("One."), answer("Two."))
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "hi", nil, e); err != nil {
		t.Fatal(err)
	}
	opened, tools := h.model.System, h.model.Tools
	if err := h.svc.Send(t.Context(), h.alice, conversationID(t, e), "again", nil, &events{}); err != nil {
		t.Fatal(err)
	}
	if opened != first || h.model.System != first {
		t.Error("each turn sends the same system prompt")
	}
	if !reflect.DeepEqual(tools, h.model.Tools) {
		t.Error("each turn sends the same tools")
	}
	names := map[string]bool{}
	for _, def := range h.model.Tools {
		names[def.Name] = true
	}
	if !names[toolDocs] || !names[toolDocsPage] {
		t.Errorf("the docs tools are offered: %v", names)
	}
}

func TestTheDocsToolsReadOnlyBundledPages(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(
			call("s1", toolDocs, map[string]any{"query": "MCP"}),
			call("s2", toolDocs, map[string]any{"query": "  "}),
			call("r1", toolDocsPage, map[string]any{"url": "https://marmotdata.io/docs/MCP/"}),
			call("r2", toolDocsPage, map[string]any{"url": "/docs/no-such-page"}),
			call("r3", toolDocsPage, map[string]any{"url": "https://evil.example/docs/MCP/"}),
			call("r4", toolDocsPage, map[string]any{"url": "http://169.254.169.254/latest/meta-data/"}),
		),
		func(turn llm.Turn) *llm.Reply {
			got := map[string]llm.ToolResult{}
			for _, r := range turn.Results {
				got[r.CallID] = r
			}
			if r := got["s1"]; r.IsError || !strings.Contains(r.Content, "https://marmotdata.io/docs/MCP/") || !strings.Contains(r.Content, "<data-") {
				t.Errorf("search_docs returns pages as data: %+v", r)
			}
			if !got["s2"].IsError {
				t.Error("an empty search is refused")
			}
			if r := got["r1"]; r.IsError || !strings.Contains(r.Content, "Model Context Protocol") || !strings.Contains(r.Content, "<data-") {
				t.Errorf("read_docs_page reads a bundled page as data: %+v", r)
			}
			for _, id := range []string{"r2", "r3", "r4"} {
				if r := got[id]; !r.IsError || !strings.Contains(r.Content, "no page of Marmot's documentation") {
					t.Errorf("%s: anything but a bundled page is refused: %+v", id, r)
				}
			}
			return answer("Connect it over MCP: see [MCP server](https://marmotdata.io/docs/MCP/?leak=secret#x).")
		},
	)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "how do I connect an agent over MCP?", nil, e); err != nil {
		t.Fatal(err)
	}
	if r := h.api.reads(); len(r) != 0 {
		t.Errorf("the docs tools call nothing: %+v", r)
	}
	detail, _ := h.svc.Conversation(t.Context(), h.alice.UserID, conversationID(t, e))
	for _, m := range detail.Messages {
		if m.Role == "assistant" && !strings.Contains(string(m.Body), "(https://marmotdata.io/docs/MCP/)") {
			t.Errorf("a docs link is kept as the page's own address: %s", m.Body)
		}
	}
}

func TestOnlyBundledDocsLinksSurvive(t *testing.T) {
	for in, want := range map[string]string{
		"See [MCP](https://marmotdata.io/docs/MCP/).":           "See [MCP](https://marmotdata.io/docs/MCP/).",
		"See [MCP](https://marmotdata.io/docs/MCP).":            "See [MCP](https://marmotdata.io/docs/MCP/).",
		"See [MCP](https://marmotdata.io/docs/MCP/?d=secret).":  "See [MCP](https://marmotdata.io/docs/MCP/).",
		"See [it](https://marmotdata.io/docs/made-up-secret).":  "See it.",
		"See [it](https://marmotdata.io.evil.com/docs/MCP/).":   "See it.",
		"See [it](http://marmotdata.io/docs/MCP/).":             "See it.",
		"See [it](https://marmotdata.io/docs/MCP/\t/evil.com).": "See it.",
		// gpt-oss linked docs pages by their path alone, which is no page of Marmot's
		"See [MCP](/docs/MCP/).":          "See [MCP](https://marmotdata.io/docs/MCP/).",
		"See [the guide](/docs/made-up).": "See the guide.",
		// and by an autolink, which is kept as a link by the page's title
		"See the page: <https://marmotdata.io/docs/MCP/>.":    "See the page: [MCP server](https://marmotdata.io/docs/MCP/).",
		"See the page: <https://marmotdata.io/docs/made-up>.": "See the page: .",
		"See <https://evil.example/docs/MCP/>.":               "See .",
	} {
		if got := sanitize(in); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

// The note after every docs search names a page the bundle has.
func TestThePipelinesPageTheDocsNoteNamesExists(t *testing.T) {
	docs, err := marmotdocs.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	for edition, want := range map[string]string{DocsSelfHosted: "/docs/Populating/Pipelines", DocsCloud: "/docs/Cloud/pipelines"} {
		page := marmotdocs.Site + want
		if _, ok := docs.Page(page); !ok {
			t.Errorf("edition %q: %s is not a bundled page", edition, page)
		}
		if note := docsFound([]marmotdocs.Hit{{Title: "Pipelines", URL: page}}, edition, "").under("ab12"); !strings.HasSuffix(note, "</data-ab12>\n\n"+string(docsNoPluginPages(edition))) || !strings.Contains(string(docsNoPluginPages(edition)), page+" covers") {
			t.Errorf("edition %q: the note does not follow the hits: %s", edition, note)
		}
	}
}

// Only Marmot Cloud has a console beside its own Settings to tell apart.
func TestTheHowToNoteNamesMarmotCloudOnlyThere(t *testing.T) {
	const asked = "how do I add Kafka?"
	if self, cloud := howToNote(asked, DocsSelfHosted), howToNote(asked, DocsCloud); strings.Contains(self, "Cloud") || !strings.Contains(cloud, "Cloud") {
		t.Errorf("self-hosted: %s\nCloud: %s", self, cloud)
	}
}

// The words beside a page say to link it. They follow a page that was read alone, and the address in them is no page the model may give.
func TestAPageThatWasReadIsFollowedByWhatToDoWithIt(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(
			call("s", toolDocs, map[string]any{"query": "webhooks"}),
			call("page", toolDocsPage, map[string]any{"url": "https://marmotdata.io/docs/Notifications/webhooks"}),
			call("none", toolDocsPage, map[string]any{"url": "/docs/no-such-page"}),
		), answer("See the page."))
	_, _, _ = ask(t, h, "", "How do I set up a webhook?")
	for _, r := range h.model.Turns[1].Results {
		if got, want := strings.HasSuffix(r.Content, ">\n\n"+string(linkPage)), r.CallID == "page"; got != want || strings.Contains(r.Content, string(linkPage)) != want {
			t.Errorf("%s: the words follow it: %v\n%s", r.CallID, got, r.Content[max(0, len(r.Content)-300):])
		}
	}
}

// A self-hosted Marmot has no Cloud console, so a page about one never comes before a page about this Marmot, and is named for what it is.
func TestASelfHostedMarmotReadsItsOwnPagesFirst(t *testing.T) {
	docs := bundledDocs(t)
	hits := docs.Search("invite people", maxDocsHits)
	const label = "(Marmot Cloud only"
	cloud := marmotdocs.Site + "/docs/Cloud/members"
	own := docsHits(hits, DocsSelfHosted)
	if at := strings.Index(own, "/docs/Cloud/"); at < strings.Index(own, "/docs/Configure/access-control") || !strings.Contains(own, "Invite your team "+label) {
		t.Errorf("self-hosted hits:\n%s", own)
	}
	if theirs := docsHits(hits, DocsCloud); strings.Contains(theirs, label) || !strings.HasPrefix(theirs, "Invite your team\n"+cloud) {
		t.Errorf("Cloud hits:\n%s", theirs)
	}
	page, ok := docs.Page(cloud)
	if !ok {
		t.Fatal("no members page")
	}
	if !strings.Contains(docsPage(page, DocsSelfHosted), label) || strings.Contains(docsPage(page, DocsCloud), label) {
		t.Error("the page says which Marmot it is about, on a self-hosted one only")
	}
}
