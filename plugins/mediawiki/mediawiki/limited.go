package mediawiki

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// readHooks are the hooks MediaWiki asks whether somebody may read a page.
var readHooks = []string{"getUserPermissionsErrors", "getUserPermissionsErrorsExpensive", "userCan", "TitleQuickPermissions"}

// limitsNoReader are extensions on those hooks that keep no account from reading a page: they look at edits, sandboxed accounts, networks or the second factor.
var limitsNoReader = []string{"AbuseFilter", "Gadgets", "OATHAuth", "TitleBlacklist", "TorBlock", "Translate"}

// limits tells which pages only some may read, by asking the wiki the same without signing in. It is nil where there is nothing to ask: with include_limited, for a pipeline that does not sign in, and on a private wiki that every account reads as a whole.
type limits struct {
	anonymous *client
	// untold is why a wiki does not tell who may read its pages, and what opens their texts. No page is known to be limited then, and none to be open.
	untold string
}

func (s *Source) limits(ctx context.Context, config *Config, c *client) (*limits, error) {
	if config.IncludeLimited || !c.authenticated() {
		return nil, nil
	}
	everyone, untold, err := opens(ctx, c)
	if err != nil {
		return nil, err
	}
	if untold != "" {
		return &limits{untold: untold + " Use an account that sees only what everyone may and turn on include_limited."}, nil
	}
	if !everyone {
		return nil, nil
	}
	open := *config
	open.Username, open.BotPassword, open.AccessToken = "", "", ""
	return &limits{anonymous: s.client(&open, c.userAgent)}, nil
}

// opens reports whether the wiki lets in people who are not signed in. If it does not, every account must read all pages, or untold says why that is not known.
func opens(ctx context.Context, c *client) (everyone bool, untold string, err error) {
	var out struct {
		Query struct {
			General struct {
				Generator string `json:"generator"`
			} `json:"general"`
			Groups []struct {
				Name   string   `json:"name"`
				Rights []string `json:"rights"`
			} `json:"usergroups"`
			Hooks []struct {
				Name        string   `json:"name"`
				Subscribers []string `json:"subscribers"`
			} `json:"showhooks"`
		} `json:"query"`
	}
	ask := func(what string) error {
		if err := c.get(ctx, url.Values{"action": {"query"}, "meta": {"siteinfo"}, "siprop": {what}}, &out); err != nil {
			return fmt.Errorf("reading who may see the wiki's pages: %w", err)
		}
		return nil
	}
	if err := ask("general|usergroups"); err != nil {
		return false, "", err
	}
	readers := map[string]bool{}
	for _, g := range out.Query.Groups {
		readers[g.Name] = slices.Contains(g.Rights, "read")
	}
	if readers["*"] {
		return true, "", nil
	}
	if !readers["user"] {
		return false, "Only some of the wiki's groups may read, and it does not say which of its people are in them.", nil
	}
	// Before 1.40 the wiki lists only some of the extensions on a hook.
	if !atLeast(out.Query.General.Generator, 1, 40) {
		return false, "A private wiki says who may read its pages from MediaWiki 1.40 on.", nil
	}
	if err := ask("showhooks"); err != nil {
		return false, "", err
	}
	for _, h := range out.Query.Hooks {
		if !slices.ContainsFunc(readHooks, func(n string) bool { return strings.EqualFold(n, h.Name) }) {
			continue
		}
		for _, by := range h.Subscribers {
			if !slices.ContainsFunc(limitsNoReader, func(n string) bool {
				return strings.HasPrefix(strings.TrimPrefix(by, `\`), `MediaWiki\Extension\`+n+`\`)
			}) {
				return false, oneLine(by) + " may keep some accounts from some of the wiki's pages, and the wiki does not say from which.", nil
			}
		}
	}
	return false, "", nil
}

// atLeast reads a generator such as "MediaWiki 1.43.0-wmf.5".
func atLeast(generator string, major, minor int) bool {
	parts := strings.SplitN(strings.TrimPrefix(generator, "MediaWiki "), ".", 3)
	if len(parts) < 2 {
		return false
	}
	a, errA := strconv.Atoi(parts[0])
	b, errB := strconv.Atoi(strings.SplitN(parts[1], "-", 2)[0])
	return errA == nil && errB == nil && (a > major || a == major && b >= minor)
}

// limited returns which of the titles only some may read. One the wiki does not answer for counts as limited.
func (l *limits) limited(ctx context.Context, titles []string) (map[string]bool, error) {
	out := map[string]bool{}
	if l == nil || l.untold != "" {
		return out, nil
	}
	for batch := range slices.Chunk(titles, batchSize) {
		set := newPageSet()
		if err := l.anonymous.query(ctx, url.Values{"titles": {strings.Join(batch, "|")}, "prop": {"info"}, "intestactions": {"read"}}, set.add); err != nil {
			return nil, fmt.Errorf("reading who may see the wiki's pages: %w", err)
		}
		open := map[string]bool{}
		for _, p := range set.list() {
			open[p.Title] = p.Actions["read"]
		}
		for _, t := range batch {
			if !open[t] {
				out[t] = true
			}
		}
	}
	return out, nil
}

func titlesOf(pages []*page) []string {
	out := make([]string, len(pages))
	for i, p := range pages {
		out[i] = p.Title
	}
	return out
}

// letGo names what was left out when the run sends nothing of its type or did not read everything. Marmot keeps every asset of a type a run finds none of, unless the run names it: an attach-only asset that no other source describes is withdrawn. It carries the MRN alone.
func (w *wiki) letGo(ctx context.Context, result *pluginsdk.DiscoveryResult) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	name := func(assetType, part string) {
		mrn := w.mrn(assetType, part)
		result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &mrn, Type: assetType, Providers: []string{provider}, AttachOnly: true})
	}
	if len(w.pages) == 0 || len(result.NotRead) > 0 {
		for _, p := range w.left {
			name(pageType, strconv.FormatInt(p.PageID, 10))
		}
	}
	for _, c := range w.leftCategories {
		name(categoryType, c)
	}
}
