package assistant

import (
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/marmotdocs"
)

// A menu path the answer bolds must be one a page it read names, however the arrow is written
func TestUngroundedPaths(t *testing.T) {
	pages := []*marmotdocs.Page{{Text: "Create one under **Account → API keys**.\n\n1. Under **Settings → Service accounts**, select **Create service account**."}}
	reply := "Open **Account -> API keys**, then **Settings → Service accounts**, then **Settings → OAuth** and **Allow**."
	if got := ungroundedPaths(reply, pages); !slices.Equal(got, []string{"Settings → OAuth"}) {
		t.Errorf("ungrounded = %q", got)
	}
	if got := ungroundedPaths(reply, nil); got != nil {
		t.Errorf("a turn that read no page has nothing to check: %q", got)
	}
}

// An answer that names a menu the page it read does not is asked for again once, and only the second answer is kept
func TestADocsAnswerNamingAnUnreadPlaceIsAskedForAgain(t *testing.T) {
	h := newHarness(t, PlanLimits{},
		calls(call("r1", toolDocsPage, map[string]any{"url": "https://marmotdata.io/docs/MCP/"})),
		answer("Create a key under **Account → API keys**, then register the redirect under **Settings → OAuth**."),
		answer("Create a key under **Account → API keys** and add it to the client."),
	)
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "how do I connect an agent over MCP?", nil, e); err != nil {
		t.Fatal(err)
	}
	if len(h.model.Turns) != 3 || !strings.Contains(h.model.Turns[2].Text, "Settings → OAuth") {
		t.Fatalf("turns = %+v", h.model.Turns)
	}
	if got := replies(t, h, e); !slices.Equal(got, []string{"Create a key under **Account → API keys** and add it to the client."}) {
		t.Errorf("replies = %q", got)
	}
	if !slices.Contains(e.list, "retract") {
		t.Errorf("the streamed answer was not dropped: %v", e.list)
	}
}
