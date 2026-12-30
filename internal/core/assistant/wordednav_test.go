package assistant

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/marmotdata/marmot/internal/core/marmotdocs"
)

// gpt-oss ended answers with "navigate to API reference" in prod, as words or as a link to a page that does not exist.
func TestALastLineThatSaysWhereToNavigateIsSplitOff(t *testing.T) {
	for _, tc := range []struct {
		in, rest, label, dest string
		ok                    bool
	}{
		{"Use the REST API.\n\nnavigate to API reference", "Use the REST API.", "API reference", "", true},
		{"Steps.\n\n[navigate to Single sign‑on page](/settings/authentication)", "Steps.", "Single sign‑on", "/settings/authentication", true},
		{"Steps.\n**Navigate to the MCP page.**\n", "Steps.", "MCP", "", true},
		{"navigate to the SSO setup page", "", "SSO setup", "", true},
		{"Open Settings, then navigate to Members to invite them.\n\nDone.", "Open Settings, then navigate to Members to invite them.\n\nDone.", "", "", false},
		{"You can navigate to the members page and invite them.", "", "", "", false},
		{"Steps.\n\n**Next step:**\u202fCreate or view your API key\u202f→\u202fnavigate", "Steps.", "Create or view your API key", "", true},
		{"Steps.\nPlugins -> navigate.", "Steps.", "Plugins", "", true},
	} {
		rest, label, dest, ok := trailingNavigate(tc.in)
		if ok != tc.ok || (ok && (rest != tc.rest || label != tc.label || dest != tc.dest)) {
			t.Errorf("trailingNavigate(%q) = %q, %q, %q, %v", tc.in, rest, label, dest, ok)
		}
	}
}

func TestAPageNamedInWordsIsFoundByItsName(t *testing.T) {
	docs, err := marmotdocs.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	sso := "https://marmotdata.io/docs/Cloud/single-sign-on"
	for _, tc := range []struct {
		label, dest string
		read        []string
		path, docs  string
	}{
		{label: "API keys", path: "/account/api-keys"},
		{label: "Members", path: "/settings/members"},
		{label: "Plugins", path: "/settings/plugins"},
		{label: "Anything", dest: "/settings/authentication", path: "/settings/authentication"},
		{label: "API reference", docs: "https://marmotdata.io/docs/api-reference"},
		{label: "MCP", docs: "https://marmotdata.io/docs/MCP/"},
		{label: "Claude Agent SDK", dest: "/docs/Agents/claude-agent", docs: "https://marmotdata.io/docs/Agents/claude-agent"},
		{label: "SSO setup", read: []string{sso}, docs: sso},
		{label: "SSO setup"},
		{label: "Billing portal"},
		{label: "Anything", dest: "/settings/sso"},
	} {
		got, ok := resolveWorded(docs, tc.label, tc.dest, tc.read)
		var gotDocs string
		if got.docs != nil {
			gotDocs = got.docs.URL
		}
		if ok != (tc.path != "" || tc.docs != "") || got.path != tc.path || gotDocs != tc.docs {
			t.Errorf("resolveWorded(%q, %q) = %q, %q, %v; want %q, %q", tc.label, tc.dest, got.path, gotDocs, ok, tc.path, tc.docs)
		}
	}
}

// A name the turn's reading explains is the page it read, ahead of another page with that title.
func TestAPageNamedInWordsIsThePageTheTurnRead(t *testing.T) {
	docs, err := marmotdocs.Bundled()
	if err != nil {
		t.Fatal(err)
	}
	sso := "https://marmotdata.io/docs/Cloud/single-sign-on"
	got, ok := resolveWorded(docs, "Single sign‑on", "", []string{sso})
	if !ok || got.docs == nil || got.docs.URL != sso {
		t.Errorf("resolveWorded = %+v, %v", got, ok)
	}
}

// The panel hides the same last lines while a reply streams, so testdata/navigate_lines.json holds both to one list.
func TestTheLinesThePanelHidesWhileStreamingAreTheOnesSplitOff(t *testing.T) {
	raw, err := os.ReadFile("testdata/navigate_lines.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Cases []struct {
			Text     string `json:"text"`
			Navigate bool   `json:"navigate"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	for _, c := range spec.Cases {
		if _, _, _, ok := trailingNavigate(c.Text); ok != c.Navigate {
			t.Errorf("trailingNavigate(%q) split off: %v, the list says %v", c.Text, ok, c.Navigate)
		}
	}
}
