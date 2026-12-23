package marmotdocs

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func bundled(t *testing.T) *Docs {
	t.Helper()
	d, err := Bundled()
	if err != nil {
		t.Fatalf("the bundled docs do not load: %v", err)
	}
	return d
}

func TestTheBundledDocsArePresentAndPinned(t *testing.T) {
	d := bundled(t)
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(d.Source()) {
		t.Errorf("SOURCE names the commit the docs were built from: %q", d.Source())
	}
	if !strings.HasPrefix(d.Index(), "# Marmot") || len(d.Index()) < 10_000 {
		t.Errorf("the index is llms.txt: %d bytes", len(d.Index()))
	}
	if len(d.Pages()) < 100 {
		t.Fatalf("every page in the index is split out of the full text: %d", len(d.Pages()))
	}
	for _, p := range d.Pages() {
		if p.Text == "" || p.Title == "" || !strings.HasPrefix(p.URL, Site+"/") {
			t.Errorf("page %s is empty or not on the site: %+v", p.Path, p.Title)
		}
	}
}

func TestTheOutlineIsShortAndGroupsEveryDocsPage(t *testing.T) {
	d := bundled(t)
	o := d.Outline()
	if len(o)/4 > 1000 || len(o)*5 > len(d.Index()) {
		t.Errorf("the outline is at most 1k tokens and a fifth of the index: %d of %d bytes", len(o), len(d.Index()))
	}
	for _, line := range []string{
		"- Cloud/Tasks: Access, roles and limits; ",
		"- General: What an agent may do; ",
		"- Configure/Authentication: Auth0 OIDC; ",
		"- Blog: ",
	} {
		if !strings.Contains(o+"\n", line) {
			t.Errorf("the outline has %q:\n%s", line, o)
		}
	}
	// The MCP group lists the overview, the page for connecting a client and Skills
	mcpGroup := ""
	for _, l := range strings.Split(o, "\n") {
		if strings.HasPrefix(l, "- MCP: ") {
			mcpGroup = l
		}
	}
	for _, title := range []string{"MCP server", "Connect an AI client", "Skills"} {
		if !strings.Contains(mcpGroup, title) {
			t.Errorf("the outline's MCP group has %q: %q", title, mcpGroup)
		}
	}
	for _, p := range d.Pages() {
		if p.Section == "Documentation" && !strings.Contains(o, p.Title) {
			t.Errorf("the outline names %q", p.Title)
		}
	}
	if strings.Contains(o, "https://") {
		t.Error("the outline has titles, not addresses")
	}
}

func TestEachPageHoldsItsOwnText(t *testing.T) {
	d := bundled(t)
	mcp, ok := d.Page("/docs/MCP/")
	if !ok || mcp.Title != "MCP server" || !strings.Contains(mcp.Text, "Model Context Protocol") {
		t.Fatalf("the MCP page is split out whole: %v %+v", ok, mcp)
	}
	// A page with a "## " heading of its own stays one page
	gh, ok := d.Page("https://marmotdata.io/docs/next/Configure/github-app")
	if !ok || !strings.Contains(gh.Text, "Connect pipelines to GitHub with a GitHub App") {
		t.Fatal("a page's own second-level heading does not start a new page")
	}
	if strings.Contains(gh.Text, "## Configuration reference") {
		t.Error("the next page is not run into this one")
	}
	// Search-engine markup is left out
	for _, p := range d.Pages() {
		if strings.Contains(p.Text, `<script type="application/ld+json">`) || strings.Contains(p.Text, `<link rel="canonical"`) {
			t.Errorf("%s keeps its head markup", p.Path)
		}
	}
}

func TestParseRefusesTextThatDoesNotMatchTheIndex(t *testing.T) {
	index := []byte("# Site\n\n## Documentation\n\n- [One](https://marmotdata.io/docs/one): first\n- [Two](https://marmotdata.io/docs/two): second\n")
	full := []byte("# Site\n\n## One\n\nText of one, with a block:\n\n```md\n## Two\n```\n\n---\n\n## Two\n\nText of two.\n")
	d, err := Parse(index, full)
	if err != nil {
		t.Fatal(err)
	}
	one, _ := d.Page("/docs/one")
	if !strings.Contains(one.Text, "```md\n## Two\n```") {
		t.Errorf("a heading in a code block is the page's own text: %q", one.Text)
	}
	if two, _ := d.Page("/docs/two"); two.Text != "Text of two." {
		t.Errorf("two = %q", two.Text)
	}
	if _, err := Parse(index, []byte("# Site\n\n## One\n\nonly one\n")); err == nil {
		t.Error("a page missing from the full text is an error")
	}
	if _, err := Parse([]byte("- [Elsewhere](https://evil.example/docs/x): no\n"), full); err == nil {
		t.Error("an index entry off the docs site is an error")
	}
}

func TestSearchRanksTheRightPages(t *testing.T) {
	d := bundled(t)
	top := func(q string, n int) []string {
		var urls []string
		for _, h := range d.Search(q, n) {
			urls = append(urls, h.URL)
		}
		return urls
	}
	if got := top("MCP", 3); len(got) == 0 || got[0] != Site+"/docs/MCP/" {
		t.Errorf("MCP leads with the MCP server page: %v", got)
	}
	// Plugins have their pages in the plugin registry, so naming a system,
	// or a kind of one, finds how to connect it ahead of pages that only
	// name it in passing: the pipeline pages, or a Cloud provider's guide
	connect := map[string]bool{
		Site + "/docs/Populating/UI": true, Site + "/docs/Cloud/pipelines": true,
		Site + "/docs/Populating/Pipelines": true, Site + "/docs/Plugins/": true,
		// Installing a community plugin is how to connect a system no core plugin covers
		Site + "/docs/Configure/install-community-plugins": true,
	}
	for _, q := range []string{"connect snowflake", "data warehouse", "connect my data warehouse", "connect postgres"} {
		howTo := func(u string) bool { return connect[u] || strings.HasPrefix(u, Site+"/docs/Cloud/Guides/") }
		if got := top(q, 2); len(got) != 2 || !howTo(got[0]) || !howTo(got[1]) {
			t.Errorf("%s leads with how to connect a source: %v", q, got)
		}
	}
	// The question in the person's words leads to the page that answers it
	for q, want := range map[string][]string{
		"MCP":              {"/docs/MCP/"},
		"SSO":              {"/docs/Cloud/single-sign-on", "/docs/Configure/Authentication/"},
		"set up SSO":       {"/docs/Cloud/single-sign-on", "/docs/Configure/Authentication/"},
		"single sign-on":   {"/docs/Cloud/single-sign-on", "/docs/Configure/Authentication/"},
		"lineage":          {"/docs/lineage"},
		"glossary":         {"/docs/glossary"},
		"API keys":         {"/docs/Populating/API", "/docs/api-reference", "/docs/Cloud/service-accounts"},
		"service account":  {"/docs/Cloud/service-accounts"},
		"connect bigquery": {"/docs/Cloud/Guides/google", "/docs/Cloud/pipelines"},
		"invite my team":   {"/docs/Cloud/members"},
	} {
		got := top(q, len(want))
		for _, w := range want {
			if !slices.Contains(got, Site+w) {
				t.Errorf("%s finds %s in its first %d: %v", q, w, len(want), got)
			}
		}
	}
	// Agents in general connect through the MCP pages (the overview or the page for connecting a client); a page about one framework's SDK leads only when the question names it
	mcpPages := []string{Site + "/docs/MCP/", Site + "/docs/MCP/connect-a-client", Site + "/docs/next/MCP/connect-a-client"}
	for _, q := range []string{"AI agents MCP", "agents MCP", "connect AI agents over MCP", "connect AI agents to Marmot via MCP"} {
		if got := top(q, 1); len(got) != 1 || !slices.Contains(mcpPages, got[0]) {
			t.Errorf("%s leads with an MCP page: %v", q, got)
		}
	}
	if got := top("Claude Agent SDK", 1); len(got) != 1 || got[0] != Site+"/docs/Agents/claude-agent" {
		t.Errorf("the Claude Agent SDK finds its own page first: %v", got)
	}
	if got := top("single sign-on okta", 1); len(got) != 1 || !strings.HasSuffix(got[0], "/okta-oidc") {
		t.Errorf("okta finds its own page first: %v", got)
	}
	for _, h := range d.Search("MCP", 5) {
		if h.Snippet == "" || h.Title == "" {
			t.Errorf("each hit has a title and a snippet: %+v", h)
		}
	}
	if got := d.Search("the and of", 5); len(got) != 0 {
		t.Errorf("only common words find nothing: %v", got)
	}
}

func TestOnlyBundledPagesCanBeRead(t *testing.T) {
	d := bundled(t)
	for _, addr := range []string{
		"/docs/MCP", "/docs/MCP/", "docs/MCP/", "https://marmotdata.io/docs/MCP/", "https://www.marmotdata.io/docs/mcp/",
		"/docs/next/MCP/", "https://marmotdata.io/docs/MCP/?x=1#tools",
	} {
		if p, ok := d.Page(addr); !ok || p.Path != "/docs/MCP/" {
			t.Errorf("%q names the MCP page", addr)
		}
	}
	for _, addr := range []string{
		"", "/docs/not-a-page", "https://evil.example/docs/MCP/", "http://169.254.169.254/latest/meta-data",
		"https://marmotdata.io.evil.example/docs/MCP/", "https://user@marmotdata.io/docs/MCP/", "https://marmotdata.io:8443/docs/MCP/",
		"file:///etc/passwd", "//evil.example/docs/MCP/", "javascript:alert(1)",
	} {
		if _, ok := d.Page(addr); ok {
			t.Errorf("%q is not a bundled page", addr)
		}
	}
}
