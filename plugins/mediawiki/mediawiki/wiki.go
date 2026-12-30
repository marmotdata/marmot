package mediawiki

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// batchSize is how many pages one request reads with their text: the most MediaWiki returns content for without the apihighlimits right.
const batchSize = 50

// maxCategories bounds how many categories one run follows up the category tree.
const maxCategories = 20000

type titleRef struct {
	PageID int64  `json:"pageid"`
	NS     int    `json:"ns"`
	Title  string `json:"title"`
	Hidden bool   `json:"hidden"`
}

type revision struct {
	RevID      int64  `json:"revid"`
	ParentID   int64  `json:"parentid"`
	User       string `json:"user"`
	UserHidden bool   `json:"userhidden"`
	Anon       bool   `json:"anon"`
	Temp       bool   `json:"temp"`
	Timestamp  string `json:"timestamp"`
	Slots      struct {
		Main struct {
			ContentModel string `json:"contentmodel"`
			Content      string `json:"content"`
			TextHidden   bool   `json:"texthidden"`
			TextMissing  bool   `json:"textmissing"`
		} `json:"main"`
	} `json:"slots"`
}

// editor is the revision's username, or "" when it is hidden, anonymous (an IP address) or a temporary account.
func (r *revision) editor() string {
	if r.UserHidden || r.Anon || r.Temp {
		return ""
	}
	return oneLine(r.User)
}

type protection struct {
	Type  string `json:"type"`
	Level string `json:"level"`
}

// page is one page as action=query returns it, with whichever props were asked for.
type page struct {
	PageID       int64        `json:"pageid"`
	NS           int          `json:"ns"`
	Title        string       `json:"title"`
	Missing      bool         `json:"missing"`
	Invalid      bool         `json:"invalid"`
	Redirect     bool         `json:"redirect"`
	ContentModel string       `json:"contentmodel"`
	PageLanguage string       `json:"pagelanguage"`
	LastRevID    int64        `json:"lastrevid"`
	Protection   []protection `json:"protection"`
	FullURL      string       `json:"fullurl"`
	Categories   []titleRef   `json:"categories"`
	Links        []titleRef   `json:"links"`
	ExtLinks     []struct {
		URL string `json:"url"`
	} `json:"extlinks"`
	Revisions []revision `json:"revisions"`
	Redirects []titleRef `json:"redirects"`
	Extract   *string    `json:"extract"`
	// Actions says what the one asking may do with the page, of the actions asked about.
	Actions      map[string]bool `json:"actions"`
	CategoryInfo *struct {
		Hidden bool `json:"hidden"`
	} `json:"categoryinfo"`
}

func (p *page) latest() *revision {
	if len(p.Revisions) == 0 {
		return nil
	}
	return &p.Revisions[0]
}

// merge adds what a later batch of a continued query says about the same page.
func (p *page) merge(o *page) {
	if p.ContentModel == "" {
		p.ContentModel = o.ContentModel
	}
	if p.PageLanguage == "" {
		p.PageLanguage = o.PageLanguage
	}
	if p.LastRevID == 0 {
		p.LastRevID = o.LastRevID
	}
	if p.Protection == nil {
		p.Protection = o.Protection
	}
	if p.FullURL == "" {
		p.FullURL = o.FullURL
	}
	if p.Extract == nil {
		p.Extract = o.Extract
	}
	if p.Actions == nil {
		p.Actions = o.Actions
	}
	if p.CategoryInfo == nil {
		p.CategoryInfo = o.CategoryInfo
	}
	if len(p.Revisions) == 0 {
		p.Revisions = o.Revisions
	}
	p.Categories = appendRefs(p.Categories, o.Categories)
	p.Links = appendRefs(p.Links, o.Links)
	p.Redirects = appendRefs(p.Redirects, o.Redirects)
	for _, e := range o.ExtLinks {
		if !slices.Contains(p.ExtLinks, e) {
			p.ExtLinks = append(p.ExtLinks, e)
		}
	}
}

// appendRefs adds the titles more holds that refs does not, so a title repeated across batches counts once.
func appendRefs(refs, more []titleRef) []titleRef {
	for _, r := range more {
		if !slices.ContainsFunc(refs, func(x titleRef) bool { return x.Title == r.Title }) {
			refs = append(refs, r)
		}
	}
	return refs
}

// pageSet gathers pages over the batches of a continued query, in the order they first appear.
type pageSet struct {
	order []string
	pages map[string]*page
}

func newPageSet() *pageSet { return &pageSet{pages: map[string]*page{}} }

func (s *pageSet) add(raw json.RawMessage) error {
	var q struct {
		Pages []page `json:"pages"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return fmt.Errorf("decoding pages: %w", err)
	}
	for i := range q.Pages {
		p := q.Pages[i]
		key := p.Title
		if p.PageID != 0 {
			key = strconv.FormatInt(p.PageID, 10)
		}
		if have, ok := s.pages[key]; ok {
			have.merge(&p)
			continue
		}
		s.order = append(s.order, key)
		s.pages[key] = &p
	}
	return nil
}

func (s *pageSet) list() []*page {
	out := make([]*page, 0, len(s.order))
	for _, k := range s.order {
		out = append(out, s.pages[k])
	}
	return out
}

// wiki is what one run read.
type wiki struct {
	config     *Config
	client     *client
	site       *site
	pages      []*page
	categories map[string]*page
	// categoryOrder keeps categories in the order they were found.
	categoryOrder []string
	// notRead names what a limit left unread.
	notRead []pluginsdk.NotRead
	limits  *limits
	// left are the pages left out because only some may read them, and leftCategories those that only they are in, where the run has to name them.
	left           []*page
	leftCategories []string
}

// pageProps are the props a run reads for every page.
func (w *wiki) pageProps() url.Values {
	props := []string{"info", "categories", "redirects"}
	v := url.Values{
		"inprop":  {"protection|url"},
		"clprop":  {"hidden"},
		"cllimit": {"max"},
		"rdprop":  {"pageid|title"},
		"rdlimit": {"max"},
	}
	if w.config.IncludeLinks {
		props = append(props, "links", "extlinks")
		v.Set("pllimit", "max")
		v.Set("ellimit", "max")
	}
	props = append(props, "revisions")
	v.Set("rvprop", "ids|user|content")
	v.Set("rvslots", "main")
	if w.site.extensions["TextExtracts"] {
		props = append(props, "extracts")
		v.Set("exintro", "1")
		v.Set("explaintext", "1")
		v.Set("exlimit", "max")
	}
	v.Set("prop", strings.Join(props, "|"))
	return v
}

// read lists the site, each configured namespace's pages other than redirects, and the categories they are in with every category above them.
func (w *wiki) read(ctx context.Context) error {
	s, err := readSite(ctx, w.client, w.config.URL)
	if err != nil {
		return err
	}
	w.site = s
	for _, id := range w.config.Namespaces {
		if _, ok := s.Namespaces[id]; !ok {
			return fmt.Errorf("namespace %d does not exist on this wiki", id)
		}
	}
	for _, id := range w.config.Namespaces {
		if len(w.pages) >= w.config.MaxPages {
			w.stoppedAtMaxPages()
			break
		}
		if err := w.readNamespace(ctx, id); err != nil {
			return fmt.Errorf("listing the pages of namespace %d: %w", id, err)
		}
	}
	if len(w.pages) == 0 && len(w.left) == 0 {
		w.unread("The wiki listed no page in any of the pipeline's namespaces. The login may have lost the right to read them.")
	}
	return w.readCategories(ctx)
}

func (w *wiki) stoppedAtMaxPages() {
	w.unread(fmt.Sprintf("The run stopped at %d pages, the pipeline's max_pages. Raise it to read the rest.", w.config.MaxPages))
}

// unread names the pages the run did not send as not read, with the categories that only those may be in.
func (w *wiki) unread(reason string) {
	w.notRead = []pluginsdk.NotRead{{Type: pageType, Reason: reason}, {Type: categoryType, Reason: reason}}
}

func (w *wiki) readNamespace(ctx context.Context, id int) error {
	params := w.pageProps()
	params.Set("generator", "allpages")
	params.Set("gapnamespace", strconv.Itoa(id))
	params.Set("gapfilterredir", "nonredirects")
	params.Set("gaplimit", strconv.Itoa(batchSize))
	set := newPageSet()
	stop := fmt.Errorf("max_pages reached")
	err := w.client.query(ctx, params, func(raw json.RawMessage) error {
		if err := set.add(raw); err != nil {
			return err
		}
		// A full generator batch is complete once its props are; stop past the cap rather than read the next one.
		if len(w.pages)+len(set.order) >= w.config.MaxPages+batchSize {
			return stop
		}
		return nil
	})
	if err != nil && err != stop {
		return err
	}
	limited, err := w.limits.limited(ctx, titlesOf(set.list()))
	if err != nil {
		return err
	}
	for _, p := range set.list() {
		if p.Missing || p.Invalid || p.Redirect || p.NS != id {
			continue
		}
		if limited[p.Title] {
			w.left = append(w.left, p)
			continue
		}
		if len(w.pages) >= w.config.MaxPages {
			w.stoppedAtMaxPages()
			break
		}
		w.pages = append(w.pages, p)
	}
	return nil
}

// readCategories reads every visible category the pages are in, then the categories those are in, until none is new.
func (w *wiki) readCategories(ctx context.Context) error {
	w.categories = map[string]*page{}
	var queue []string
	stopped := false
	enqueue := func(refs []titleRef) {
		for _, c := range refs {
			if c.Hidden {
				continue
			}
			name := w.site.categoryName(c.Title)
			if _, seen := w.categories[name]; seen || name == "" {
				continue
			}
			if len(w.categoryOrder) >= maxCategories {
				stopped = true
				continue
			}
			w.categories[name] = nil
			w.categoryOrder = append(w.categoryOrder, name)
			queue = append(queue, name)
		}
	}
	for _, p := range w.pages {
		enqueue(p.Categories)
	}
	if err := w.walkCategories(ctx, &queue, enqueue); err != nil {
		return err
	}
	if n := len(w.categoryOrder); n == 0 || len(w.notRead) > 0 {
		for _, p := range w.left {
			enqueue(p.Categories)
		}
		if err := w.walkCategories(ctx, &queue, enqueue); err != nil {
			return err
		}
		w.leftCategories = slices.Clone(w.categoryOrder[n:])
		w.categoryOrder = w.categoryOrder[:n]
	}
	if stopped {
		w.notRead = append(w.notRead, pluginsdk.NotRead{Type: categoryType, Reason: fmt.Sprintf("The wiki has more than %d categories, the most a run reads.", maxCategories)})
	}
	return nil
}

func (w *wiki) walkCategories(ctx context.Context, pending *[]string, enqueue func([]titleRef)) error {
	for len(*pending) > 0 {
		queue := *pending
		n := min(batchSize, len(queue))
		batch := queue[:n]
		*pending = queue[n:]
		titles := make([]string, len(batch))
		for i, name := range batch {
			titles[i] = w.site.categoryTitle(name)
		}
		params := url.Values{
			"titles":  {strings.Join(titles, "|")},
			"prop":    {"info|categories|categoryinfo|revisions"},
			"inprop":  {"url"},
			"clprop":  {"hidden"},
			"cllimit": {"max"},
			"rvprop":  {"content"},
			"rvslots": {"main"},
		}
		set := newPageSet()
		if err := w.client.query(ctx, params, set.add); err != nil {
			return fmt.Errorf("reading categories: %w", err)
		}
		limited, err := w.limits.limited(ctx, titlesOf(set.list()))
		if err != nil {
			return err
		}
		for _, c := range set.list() {
			name := w.site.categoryName(c.Title)
			// An open page names its categories, but what a category's own page says may be for some alone.
			if _, ok := w.categories[name]; !ok || limited[c.Title] {
				continue
			}
			w.categories[name] = c
			enqueue(c.Categories)
		}
	}
	return nil
}

func (w *wiki) mrn(assetType string, parts ...string) string {
	return w.config.AssetMRN(assetType, provider, append([]string{w.site.Host}, parts...)...)
}

func (w *wiki) build() *pluginsdk.DiscoveryResult {
	cfg, s := w.config, w.site
	result := &pluginsdk.DiscoveryResult{NotRead: w.notRead}
	edge := func(source, target, kind string) {
		if source != "" && target != "" && source != target {
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
		}
	}

	wikiMRN := w.mrn(wikiType)
	result.Assets = append(result.Assets, w.wikiAsset(wikiMRN))

	nsMRN := map[int]string{}
	for _, id := range cfg.Namespaces {
		nsMRN[id] = w.mrn(namespaceType, strconv.Itoa(id))
		result.Assets = append(result.Assets, w.namespaceAsset(id, nsMRN[id]))
		edge(wikiMRN, nsMRN[id], "CONTAINS")
	}

	catMRN := map[string]string{}
	for _, name := range w.categoryOrder {
		catMRN[name] = w.mrn(categoryType, name)
	}
	for _, name := range w.categoryOrder {
		c := w.categories[name]
		result.Assets = append(result.Assets, w.categoryAsset(name, c, catMRN[name]))
		if c == nil {
			continue
		}
		for _, parent := range c.Categories {
			if !parent.Hidden {
				edge(catMRN[s.categoryName(parent.Title)], catMRN[name], "CONTAINS")
			}
		}
	}

	// Titles, redirects included, lead to the page they name, so a link through a redirect reaches its target.
	byTitle := map[string]string{}
	pageMRN := make([]string, len(w.pages))
	for i, p := range w.pages {
		pageMRN[i] = w.mrn(pageType, strconv.FormatInt(p.PageID, 10))
		byTitle[normalizeTitle(p.Title)] = pageMRN[i]
		for _, r := range p.Redirects {
			if forbiddenNamespace(r.NS) == "" {
				if _, taken := byTitle[normalizeTitle(r.Title)]; !taken {
					byTitle[normalizeTitle(r.Title)] = pageMRN[i]
				}
			}
		}
	}
	repos := repoMapper{githubHosts: cfg.GitHubHosts, gitlabHosts: cfg.GitLabHosts, zones: cfg.RepoZones}
	for i, p := range w.pages {
		mrn := pageMRN[i]
		asset := w.pageAsset(p, mrn)
		result.Assets = append(result.Assets, asset)
		edge(nsMRN[p.NS], mrn, "CONTAINS")
		for _, c := range p.Categories {
			if !c.Hidden {
				edge(catMRN[s.categoryName(c.Title)], mrn, "CONTAINS")
			}
		}
		if cfg.IncludeLinks {
			seen := map[string]bool{}
			for _, l := range p.Links {
				if to := byTitle[normalizeTitle(l.Title)]; to != "" && !seen[to] {
					seen[to] = true
					edge(mrn, to, "REFERENCES")
				}
			}
			for _, l := range p.ExtLinks {
				if to, ok := repos.repoMRN(l.URL); ok && !seen[to] {
					seen[to] = true
					edge(mrn, to, "REFERENCES")
				}
			}
		}
		if cfg.IncludeContent {
			if rev := p.latest(); rev != nil && p.ContentModel == "wikitext" {
				if md := strings.TrimSpace(wikitextToMarkdown(rev.Slots.Main.Content, s)); md != "" {
					result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(md, maxContentBytes), Source: provider})
					if w.limits != nil && w.limits.untold != "" {
						asset.Metadata["text_closed_reason"] = w.limits.untold
					} else {
						result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openMark, Value: 1})
					}
				}
			}
		}
	}
	return result
}

func (w *wiki) wikiAsset(mrn string) pluginsdk.Asset {
	s := w.site
	metadata := map[string]any{
		"wiki_id":   s.WikiID,
		"generator": s.Generator,
		"main_page": s.MainPage,
		"language":  s.Language,
		"server":    s.Server,
	}
	if s.Base != "" {
		metadata["url"] = s.Base
	}
	name := s.SiteName
	if name == "" {
		name = s.Host
	}
	return w.asset(wikiType, name, mrn, "", s.Base, metadata)
}

func (w *wiki) namespaceAsset(id int, mrn string) pluginsdk.Asset {
	ns := w.site.Namespaces[id]
	metadata := map[string]any{"namespace_id": id, "content": ns.Content}
	if ns.Canonical != "" {
		metadata["canonical_name"] = ns.Canonical
	}
	return w.asset(namespaceType, w.site.namespaceName(id), mrn, "", "", metadata)
}

func (w *wiki) categoryAsset(name string, c *page, mrn string) pluginsdk.Asset {
	link := w.site.pageURL(w.site.categoryTitle(name))
	hasPage := c != nil && !c.Missing && c.PageID != 0
	if c != nil && c.FullURL != "" {
		link = c.FullURL
	}
	metadata := map[string]any{"category": name, "has_page": hasPage, "url": link}
	description := ""
	if hasPage {
		if rev := c.latest(); rev != nil {
			description = firstParagraph(wikitextToPlain(rev.Slots.Main.Content, w.site))
		}
	}
	return w.asset(categoryType, name, mrn, w.opening(description, metadata), link, metadata)
}

func (w *wiki) pageAsset(p *page, mrn string) pluginsdk.Asset {
	s := w.site
	metadata := map[string]any{
		"page_id":       p.PageID,
		"title":         oneLine(p.Title),
		"namespace":     s.namespaceName(p.NS),
		"namespace_id":  p.NS,
		"language":      p.PageLanguage,
		"content_model": p.ContentModel,
	}
	var categories []string
	for _, c := range p.Categories {
		if !c.Hidden {
			categories = append(categories, s.categoryName(c.Title))
		}
	}
	if len(categories) > 0 {
		metadata["categories"] = categories
	}
	var protections []string
	for _, pr := range p.Protection {
		if pr.Type != "" && pr.Level != "" {
			protections = append(protections, pr.Type+"="+pr.Level)
		}
	}
	if len(protections) > 0 {
		slices.Sort(protections)
		metadata["protection"] = protections
	}
	var aliases []string
	for _, r := range p.Redirects {
		if forbiddenNamespace(r.NS) == "" {
			aliases = append(aliases, oneLine(r.Title))
		}
	}
	if len(aliases) > 0 {
		slices.Sort(aliases)
		metadata["aliases"] = aliases
	}
	rev := p.latest()
	if w.config.IncludeEditors && rev != nil {
		if name := rev.editor(); name != "" {
			metadata["last_edited_by"] = name
		}
	}
	link := p.FullURL
	if link == "" {
		link = s.pageURL(p.Title)
	}
	metadata["url"] = link

	description := ""
	if p.Extract != nil {
		description = firstParagraph(*p.Extract)
	} else if rev != nil && p.ContentModel == "wikitext" {
		description = firstParagraph(wikitextToPlain(rev.Slots.Main.Content, w.site))
	}
	return w.asset(pageType, oneLine(p.Title), mrn, w.opening(description, metadata), link, metadata)
}

// opening is the start of a page's text, unless the wiki does not tell who may read the page.
func (w *wiki) opening(text string, metadata map[string]any) string {
	if text == "" || w.limits == nil || w.limits.untold == "" {
		return text
	}
	metadata["text_closed_reason"] = w.limits.untold
	return ""
}

func (w *wiki) asset(assetType, name, mrn, description, link string, metadata map[string]any) pluginsdk.Asset {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(w.config.Tags, metadata),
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "MediaWiki", Icon: "mediawiki", URL: link}}
	}
	return asset
}

// firstParagraph is the first block of text, on one line and capped.
func firstParagraph(text string) string {
	for _, block := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		if line := oneLine(block); line != "" {
			return capText(line, maxDescription)
		}
	}
	return ""
}
