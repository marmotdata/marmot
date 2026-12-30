package wikijs

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The shapes below follow the Wiki.js 2 GraphQL schema (server/graph/schemas/page.graphql): PageListItem, Page, PageTag and PageLinkItem. Only the fields the plugin asks for are decoded; the author and creator email addresses the schema offers are never asked for, and nothing reads page history, comments or users. Of groups it reads their size and page rules.

type listItem struct {
	ID          int64    `json:"id"`
	Path        string   `json:"path"`
	Locale      string   `json:"locale"`
	Title       string   `json:"title"`
	IsPublished bool     `json:"isPublished"`
	IsPrivate   bool     `json:"isPrivate"`
	Tags        []string `json:"tags"`
}

type pageTag struct {
	Tag string `json:"tag"`
}

// page is one page as `pages.single` gives it.
type page struct {
	ID          int64     `json:"id"`
	Path        string    `json:"path"`
	Locale      string    `json:"locale"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	ContentType string    `json:"contentType"`
	Editor      string    `json:"editor"`
	IsPublished bool      `json:"isPublished"`
	IsPrivate   bool      `json:"isPrivate"`
	CreatedAt   string    `json:"createdAt"`
	UpdatedAt   string    `json:"updatedAt"`
	AuthorName  string    `json:"authorName"`
	CreatorName string    `json:"creatorName"`
	Tags        []pageTag `json:"tags"`
	Content     *string   `json:"content"`
	ScriptCSS   string    `json:"scriptCss"`
	ScriptJS    string    `json:"scriptJs"`
}

func (p *page) tagNames() []string {
	out := []string{}
	for _, t := range p.Tags {
		if name := oneLine(t.Tag); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// rawTags are the page's tags as Wiki.js compares them with its page rules.
func (p *page) rawTags() []string {
	out := make([]string, 0, len(p.Tags))
	for _, t := range p.Tags {
		out = append(out, t.Tag)
	}
	return out
}

func (p *page) text() string {
	if p.Content == nil {
		return ""
	}
	return *p.Content
}

const listQuery = `{ pages { list(orderBy: ID) { id path locale title isPublished isPrivate tags } } }`

// pageFields are the fields a page is read with. Author names and text are asked for only when wanted.
func pageFields(authors, content bool) string {
	f := "id path locale title description contentType editor isPublished isPrivate createdAt updatedAt tags { tag }"
	if authors {
		f += " authorName creatorName"
	}
	if content {
		f += " content"
	}
	return f
}

// batchSize is how many pages one request reads, as aliased single queries.
const batchSize = 25

// readPages reads pages by ID in batches, in the order given. A page Wiki.js refuses fails the call.
func readPages(ctx context.Context, c *client, ids []int64, fields string) ([]page, error) {
	out := make([]page, 0, len(ids))
	for start := 0; start < len(ids); start += batchSize {
		batch := ids[start:min(start+batchSize, len(ids))]
		var b strings.Builder
		b.WriteString("{ pages {")
		for i, id := range batch {
			fmt.Fprintf(&b, " p%d: single(id: %d) { %s }", i, id, fields)
		}
		b.WriteString(" } }")
		var resp struct {
			Pages map[string]*page `json:"pages"`
		}
		if err := c.query(ctx, b.String(), nil, &resp); err != nil {
			return nil, fmt.Errorf("reading pages %d to %d: %w", batch[0], batch[len(batch)-1], err)
		}
		for i, id := range batch {
			p := resp.Pages["p"+strconv.Itoa(i)]
			if p == nil {
				return nil, fmt.Errorf("Wiki.js returned nothing for page %d", id)
			}
			out = append(out, *p)
		}
	}
	return out, nil
}

// reader holds what one run read.
type reader struct {
	config *Config
	client *client
	title  string
	pages  []page
	// links maps a page ID to the locale/path keys of the pages it links to.
	links map[int64][]string
	// limits is nil when the pipeline takes in what only some may see.
	limits *limits
	left   []leftOut
}

func (r *reader) read(ctx context.Context) error {
	cfg := r.config
	if err := r.client.checkSignIn(ctx); err != nil {
		return err
	}
	title, err := r.siteTitle(ctx)
	if err != nil {
		return err
	}
	r.title = title

	if !cfg.IncludeLimited {
		if r.limits, err = readLimits(ctx, r.client); err != nil {
			return err
		}
	}
	var list struct {
		Pages struct {
			List []listItem `json:"list"`
		} `json:"pages"`
	}
	if err := r.client.query(ctx, listQuery, nil, &list); err != nil {
		return fmt.Errorf("listing pages: %w", err)
	}
	var ids []int64
	locales := map[string]bool{}
	for _, it := range list.Pages.List {
		if !r.keep(it.Locale, it.Path, it.IsPublished, it.IsPrivate) {
			continue
		}
		if r.limits.limited(it.Locale, it.Path, it.Tags) {
			r.leaveOut(it.ID, it.Locale, it.Path)
			continue
		}
		if len(ids) >= cfg.MaxPages {
			log.Warn().Int("max_pages", cfg.MaxPages).Msg("Reached max_pages; the remaining pages are not catalogued")
			break
		}
		ids = append(ids, it.ID)
		locales[it.Locale] = true
	}
	pages, err := readPages(ctx, r.client, ids, pageFields(cfg.IncludeAuthors, cfg.IncludeContent))
	if err != nil {
		return err
	}
	// A page changed between the list and its read is kept only if it still qualifies.
	for _, p := range pages {
		if !r.keep(p.Locale, p.Path, p.IsPublished, p.IsPrivate) {
			continue
		}
		if r.limits.limited(p.Locale, p.Path, p.rawTags()) {
			r.leaveOut(p.ID, p.Locale, p.Path)
			continue
		}
		r.pages = append(r.pages, p)
	}
	if cfg.IncludeLinks {
		r.links = map[int64][]string{}
		sorted := make([]string, 0, len(locales))
		for l := range locales {
			sorted = append(sorted, l)
		}
		sort.Strings(sorted)
		for _, l := range sorted {
			var resp struct {
				Pages struct {
					Links []struct {
						ID    int64    `json:"id"`
						Links []string `json:"links"`
					} `json:"links"`
				} `json:"pages"`
			}
			if err := r.client.query(ctx, `query($locale: String!) { pages { links(locale: $locale) { id links } } }`, map[string]any{"locale": l}, &resp); err != nil {
				return fmt.Errorf("reading the links between %s pages: %w", l, err)
			}
			for _, item := range resp.Pages.Links {
				r.links[item.ID] = append(r.links[item.ID], item.Links...)
			}
		}
	}
	return nil
}

// leaveOut notes a page only some may see, with the folders it is in: they stay when another page in them is open.
func (r *reader) leaveOut(id int64, locale, path string) {
	r.left = append(r.left, leftOut{r.pageMRN(id), pageType})
	segs := strings.Split(path, "/")
	for i := 1; i < len(segs); i++ {
		if f := (leftOut{r.folderMRN(locale, segs[:i]), folderType}); !slices.Contains(r.left, f) {
			r.left = append(r.left, f)
		}
	}
}

// keep says whether a page is one the config catalogues.
func (r *reader) keep(locale, path string, published, private bool) bool {
	cfg := r.config
	if !localePattern.MatchString(locale) || path == "" {
		return false
	}
	if len(cfg.Locales) > 0 && !slices.Contains(cfg.Locales, locale) {
		return false
	}
	if len(cfg.Paths) > 0 && !underAny(path, cfg.Paths) {
		return false
	}
	if !published && !cfg.IncludeUnpublished {
		return false
	}
	if private && !cfg.IncludePrivate {
		return false
	}
	return true
}

// siteTitle reads the wiki's title. Wiki.js gives it only to keys whose group may manage the system, so for any other key the wiki is named by its host.
func (r *reader) siteTitle(ctx context.Context) (string, error) {
	var resp struct {
		Site struct {
			Config struct {
				Title string `json:"title"`
			} `json:"config"`
		} `json:"site"`
	}
	if err := r.client.query(ctx, `{ site { config { title } } }`, nil, &resp); err != nil {
		if forbidden(err) {
			return r.config.host(), nil
		}
		return "", fmt.Errorf("reading the wiki's title: %w", err)
	}
	if t := oneLine(resp.Site.Config.Title); t != "" {
		return capText(t, 255), nil
	}
	return r.config.host(), nil
}

// documentText is a page's text as Markdown: Markdown and other text formats as written, HTML converted, and nothing for a redirect.
func documentText(p *page) string {
	text := p.text()
	switch p.ContentType {
	case "html":
		text = htmlToMarkdown(text)
	case "redirect":
		return ""
	}
	return strings.TrimSpace(stripControl(text))
}

func (r *reader) wikiMRN() string { return r.config.AssetMRN(wikiType, mrnProvider, r.config.host()) }

func (r *reader) folderMRN(locale string, segments []string) string {
	return r.config.AssetMRN(folderType, mrnProvider, append([]string{r.config.host(), locale}, segments...)...)
}

func (r *reader) pageMRN(id int64) string {
	return r.config.AssetMRN(pageType, mrnProvider, r.config.host(), strconv.FormatInt(id, 10))
}

func (r *reader) build() *pluginsdk.DiscoveryResult {
	cfg := r.config
	result := &pluginsdk.DiscoveryResult{}
	edge := func(source, target, kind string) {
		if source != "" && target != "" && source != target {
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
		}
	}

	wiki := r.wikiMRN()
	result.Assets = append(result.Assets, r.asset(wikiType, r.title, wiki, "", cfg.URL, map[string]any{"url": cfg.URL}))

	// Folders are the path prefixes of the catalogued pages, per locale.
	folders := map[string]bool{}
	var folderKeys []string
	for _, p := range r.pages {
		segs := strings.Split(p.Path, "/")
		for i := 1; i < len(segs); i++ {
			key := p.Locale + "/" + strings.Join(segs[:i], "/")
			if !folders[key] {
				folders[key] = true
				folderKeys = append(folderKeys, key)
			}
		}
	}
	sort.Strings(folderKeys)
	parentOf := func(locale string, segs []string) string {
		if len(segs) == 0 {
			return wiki
		}
		return r.folderMRN(locale, segs)
	}
	for _, key := range folderKeys {
		locale, path, _ := strings.Cut(key, "/")
		segs := strings.Split(path, "/")
		mrn := r.folderMRN(locale, segs)
		result.Assets = append(result.Assets, r.asset(folderType, segs[len(segs)-1], mrn, "", "", map[string]any{"path": path, "locale": locale}))
		edge(parentOf(locale, segs[:len(segs)-1]), mrn, containsEdge)
	}

	byPath := map[string]string{}
	for _, p := range r.pages {
		byPath[p.Locale+"/"+p.Path] = r.pageMRN(p.ID)
	}
	for i := range r.pages {
		p := &r.pages[i]
		mrn := r.pageMRN(p.ID)
		link := cfg.pageURL(p.Locale, p.Path)
		metadata := map[string]any{
			"page_id":   p.ID,
			"path":      p.Path,
			"locale":    p.Locale,
			"tags":      p.tagNames(),
			"published": p.IsPublished,
			"private":   p.IsPrivate,
			"url":       link,
		}
		setIf(metadata, "editor", p.Editor)
		setIf(metadata, "content_type", p.ContentType)
		setIf(metadata, "created_at", p.CreatedAt)
		setIf(metadata, "updated_at", p.UpdatedAt)
		if cfg.IncludeAuthors {
			setIf(metadata, "author", oneLine(p.AuthorName))
			setIf(metadata, "creator", oneLine(p.CreatorName))
		}
		name := oneLine(p.Title)
		if name == "" {
			name = p.Path
		}
		result.Assets = append(result.Assets, r.asset(pageType, capText(name, 255), mrn, capText(oneLine(p.Description), maxDescription), link, metadata))
		segs := strings.Split(p.Path, "/")
		edge(parentOf(p.Locale, segs[:len(segs)-1]), mrn, containsEdge)

		if cfg.IncludeLinks {
			seen := map[string]bool{}
			for _, l := range r.links[p.ID] {
				if target, ok := byPath[l]; ok && !seen[target] {
					seen[target] = true
					edge(mrn, target, referencesEdge)
				}
			}
		}
		if cfg.IncludeContent {
			if text := documentText(p); text != "" {
				result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(text, maxContentBytes), Source: provider})
				if why := r.limits.closed(p); why != "" {
					metadata["text_closed_reason"] = why
				} else {
					result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openMark, Value: 1})
				}
			}
		}
	}
	return result
}

func setIf(metadata map[string]any, key, value string) {
	if value = strings.TrimSpace(value); value != "" {
		metadata[key] = value
	}
}

func (r *reader) asset(assetType, name, mrn, description, link string, metadata map[string]any) pluginsdk.Asset {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(r.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: provider, Icon: "wikijs", URL: link}}
	}
	return asset
}
