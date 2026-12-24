package assistant

import (
	"context"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// pagePatterns are the routes of Marmot's pages under web/marmot/src/routes, in SvelteKit's form: [x] is one segment and [[x]] an optional one. Confirm, invite, login, setup and the page of a link for people outside are left out, as no answer should send anyone there. TestPagePatternsMatchRoutes fails when this list and the routes folder differ.
var pagePatterns = []string{
	"/",
	"/account",
	"/account/api-keys",
	"/account/chat",
	"/account/connected-apps",
	"/account/notifications",
	"/account/subscriptions",
	"/actions",
	"/actions/[id]",
	"/admin",
	"/agents",
	"/agents/[id]",
	"/agents/[id]/edit",
	"/agents/[id]/runs/[runId]",
	"/agents/new",
	"/tasks/[...rest]",
	"/tasks/[id]/proposals/[proposalId]",
	"/settings/alert-sources",
	"/asset-rules",
	"/asset-rules/[id]",
	"/asset-rules/[id]/edit",
	"/asset-rules/new",
	"/assets/new",
	"/discover",
	"/discover/[type]/[service]/[name]",
	"/glossary/[[id]]",
	"/insights",
	"/knowledge",
	"/knowledge/[id]",
	"/knowledge/[id]/links",
	"/knowledge/about/[id]",
	"/knowledge/browse",
	"/knowledge/new",
	"/metrics",
	"/notifications",
	"/pages",
	"/pages/[id]",
	"/pipelines/[id]/edit",
	"/pipelines/new",
	"/products",
	"/products/[id]",
	"/products/new",
	"/profile",
	"/query",
	"/query-audit",
	"/roles/new",
	"/runs",
	"/runs/[id]",
	"/search",
	"/service-accounts",
	"/service-accounts/[id]",
	"/service-accounts/[id]/api-keys/new",
	"/service-accounts/new",
	"/settings",
	"/settings/assistant",
	"/settings/authentication",
	"/settings/chat",
	"/settings/integrations",
	"/settings/members",
	"/settings/models",
	"/settings/pages",
	"/settings/plugins",
	"/settings/roles",
	"/settings/roles/[id]",
	"/settings/roles/new",
	"/settings/service-accounts",
	"/settings/service-accounts/[id]",
	"/settings/service-accounts/[id]/api-keys/new",
	"/settings/system",
	"/settings/teams",
	"/settings/teams/[id]",
	"/teams/[id]",
	"/teams/new",
	"/users/new",
}

// pipelineHref is a pipeline's page. A build whose console has pipelines elsewhere sets consolepages.Pipelines and registers both pages here.
func pipelineHref(id string) string { return consolepages.Pipeline(id) }

// pageRoutes are pagePatterns split into segments, one for one, and routeWords the fixed parts of them, such as settings and api-keys. They are set with the package's variables, before any init function can call RegisterPages.
var pageRoutes, routeWords = indexPages(pagePatterns, nil, map[string]bool{})

func indexPages(patterns []string, routes [][]string, words map[string]bool) ([][]string, map[string]bool) {
	for _, p := range patterns {
		route := pathSegments(p)
		routes = append(routes, route)
		for _, seg := range route {
			if !strings.HasPrefix(seg, "[") {
				words[seg] = true
			}
		}
	}
	return routes, words
}

// RegisterPages adds pages a distribution's console has beside Marmot's own, in the same form as pagePatterns, so the assistant may link to them. Call it from an init function: the list is read without a lock once the server runs.
func RegisterPages(patterns ...string) {
	pagePatterns = append(pagePatterns, patterns...)
	pageRoutes, routeWords = indexPages(patterns, pageRoutes, routeWords)
}

func pathSegments(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// knownPage reports whether a path, without its query or fragment, is one of Marmot's pages: a made-up page would be a dead link.
func knownPage(p string) bool {
	segs := pathSegments(pathOnly(p))
	for _, route := range pageRoutes {
		if matchRoute(route, segs) {
			return true
		}
	}
	return false
}

func pathOnly(p string) string {
	return strings.SplitN(strings.SplitN(p, "?", 2)[0], "#", 2)[0]
}

// matchRoute matches a path's segments against a route's: a static segment exactly, [x] any one non-empty segment and [[x]] one or none.
func matchRoute(route, segs []string) bool {
	if len(route) == 0 {
		return len(segs) == 0
	}
	r := route[0]
	switch {
	case strings.HasPrefix(r, "[[") && strings.HasSuffix(r, "]]"):
		if matchRoute(route[1:], segs) {
			return true
		}
		return len(segs) > 0 && segs[0] != "" && matchRoute(route[1:], segs[1:])
	case strings.HasPrefix(r, "[") && strings.HasSuffix(r, "]"):
		return len(segs) > 0 && segs[0] != "" && matchRoute(route[1:], segs[1:])
	default:
		return len(segs) > 0 && segs[0] == r && matchRoute(route[1:], segs[1:])
	}
}

// pipelinePage is a pipeline's page as a model tends to guess it, /pipelines/{id} or /plugins/{id} after the page's own title, which is really /runs/{id}.
var pipelinePage = regexp.MustCompile(`^/(?:pipelines|plugins)/([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})/?$`)

// pageFor is the page a path means: the path itself when it is a page, or the page a model meant by a path it guessed, such as /runs/{id} for /pipelines/{id} or an asset's Discover path for /assets/{mrn}. False when there is none.
func pageFor(p string) (string, bool) {
	if knownPage(p) {
		return p, true
	}
	path, rest := pathOnly(p), p[len(pathOnly(p)):]
	if m := pipelinePage.FindStringSubmatch(path); m != nil {
		return pipelineHref(strings.ToLower(m[1])) + rest, true
	}
	// The page titled Plugins is where pipelines are listed
	if strings.TrimSuffix(path, "/") == "/plugins" {
		return consolepages.Pipelines + rest, true
	}
	if ref, ok := strings.CutPrefix(path, "/assets/"); ok {
		if dp := assetPage(ref); dp != "" {
			return dp + rest, true
		}
	}
	if page := samePageName(path); page != "" {
		return page + rest, true
	}
	return "", false
}

// samePageName is the one page of Marmot whose own name, the last part of its path, is the last part of a path that is no page, as gpt-oss linked /settings/api-keys for /account/api-keys. Only a path made of the words of Marmot's routes, with no id in it, and only pages without parameters count, and a name two pages share finds neither.
func samePageName(path string) string {
	segs := pathSegments(path)
	if len(segs) == 0 {
		return ""
	}
	for _, seg := range segs {
		if !routeWords[seg] {
			return ""
		}
	}
	name := segs[len(segs)-1]
	found := ""
	for i, route := range pageRoutes {
		if len(route) == 0 || route[len(route)-1] != name || strings.Contains(pagePatterns[i], "[") {
			continue
		}
		if found != "" {
			return ""
		}
		found = pagePatterns[i]
	}
	return found
}

// assetPage is the Discover page of an asset MRN, given with or without mrn://, escaped so the path is one route; empty for anything that is not an asset's MRN.
func assetPage(ref string) string {
	if u, err := url.PathUnescape(ref); err == nil {
		ref = u
	}
	if !strings.HasPrefix(ref, mrn.Prefix) {
		ref = mrn.Prefix + ref
	}
	m, err := mrn.ParseMRN(ref)
	if err != nil || m.Kind != mrn.KindAsset {
		return ""
	}
	parts := strings.SplitN(strings.TrimPrefix(asset.DiscoverPath(ref), "/discover/"), "/", 3)
	if len(parts) != 3 {
		return ""
	}
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	p := "/discover/" + strings.Join(parts, "/")
	if !knownPage(p) {
		return ""
	}
	return p
}

// pageNames are the titles of the pages that show no one thing, as the console has them.
var pageNames = map[string]string{
	"/":                          "Home",
	"/account":                   "Account",
	"/account/api-keys":          "Personal API keys",
	"/account/chat":              "Chat accounts",
	"/actions":                   "Changes",
	"/agents":                    "Agents",
	"/agents/new":                "New agent",
	"/asset-rules":               "Asset rules",
	"/discover":                  "Discover",
	"/glossary":                  "Glossary",
	"/insights":                  "Insights",
	"/knowledge":                 "Knowledge",
	"/notifications":             "Notifications",
	"/pages":                     "Pages",
	"/pipelines/new":             "New pipeline",
	"/products":                  "Data products",
	"/query":                     "Query",
	"/query-audit":               "Query audit",
	"/settings":                  "Settings",
	"/settings/alert-sources":    "Alert sources",
	"/settings/authentication":   "Authentication",
	"/settings/chat":             "Chat",
	"/settings/integrations":     "Integrations",
	"/settings/members":          "Members",
	"/settings/models":           "Models",
	"/settings/pages":            "Pages",
	"/settings/plugins":          "Plugins",
	"/settings/roles":            "Roles",
	"/settings/service-accounts": "Service accounts",
	"/settings/system":           "System",
	"/settings/teams":            "Teams",
}

// recordPages are the pages of one thing, by what comes before its id, and its kind as show_items names it.
var recordPages = map[string]string{
	"/actions": "change", "/agents": "agent", "/glossary": "glossary_term", "/knowledge": "knowledge", "/products": "data_product", "/settings/teams": "team",
}

// pageLabel is what a button to a page says when the model gave it no words: the page's title, or the name of the one thing it shows as far as the person may read it, and "Open page" when it has neither.
func pageLabel(ctx context.Context, tr *transport, page string) string {
	at := path.Clean(pathOnly(page))
	if at == consolepages.Pipelines {
		return "Plugins"
	}
	if name := pageNames[at]; name != "" {
		return name
	}
	dir, last := path.Split(at)
	dir = strings.TrimSuffix(dir, "/")
	name, err := url.PathUnescape(last)
	if err != nil {
		return "Open page"
	}
	kind := recordPages[dir]
	switch {
	case dir == consolepages.Pipelines:
		kind = "pipeline"
	case strings.HasPrefix(dir, "/discover/"):
		// An asset's page has its name in its path
		return firstOf(truncate(oneLine(name), 60), "Open page")
	}
	if kind != "" {
		if it, ok := resolveItem(ctx, tr, itemRef{Kind: kind, ID: name}); ok {
			return firstOf(truncate(oneLine(it.Name), 60), "Open page")
		}
	}
	return "Open page"
}
