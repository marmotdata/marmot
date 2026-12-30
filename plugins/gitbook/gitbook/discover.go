package gitbook

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The shapes below follow GitBook's published OpenAPI description: Organization, Collection, Space with GitSyncState, Revision with RevisionPage, Site and SiteSpace, and OrganizationMember. Only the fields the plugin uses are decoded, so an email, a photo or a change request never leaves the response.

type appURLs struct {
	App       string `json:"app"`
	Published string `json:"published"`
}

type organization struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Type      string  `json:"type"`
	CreatedAt string  `json:"createdAt"`
	URLs      appURLs `json:"urls"`
	// DefaultRole is what a member may do where nothing else says so. GitBook leaves it out for someone who is not a member.
	DefaultRole defaultLevel `json:"defaultRole"`
}

type collection struct {
	ID           string       `json:"id"`
	Title        string       `json:"title"`
	Description  string       `json:"description"`
	Organization string       `json:"organization"`
	Parent       string       `json:"parent"`
	URLs         appURLs      `json:"urls"`
	DefaultLevel defaultLevel `json:"defaultLevel"`
}

type gitSync struct {
	RepoName string `json:"repoName"`
	Provider string `json:"installationProvider"`
	URL      string `json:"url"`
}

type space struct {
	ID           string       `json:"id"`
	Title        string       `json:"title"`
	Visibility   string       `json:"visibility"`
	CreatedAt    string       `json:"createdAt"`
	DeletedAt    string       `json:"deletedAt"`
	Organization string       `json:"organization"`
	Parent       string       `json:"parent"`
	Language     string       `json:"language"`
	Revision     string       `json:"revision"`
	GitSync      *gitSync     `json:"gitSync"`
	DefaultLevel defaultLevel `json:"defaultLevel"`
	URLs         appURLs      `json:"urls"`
}

// revisionPage is a page in a space's page tree.
type revisionPage struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Type        string         `json:"type"`
	Path        string         `json:"path"`
	Description string         `json:"description"`
	Hidden      bool           `json:"hidden"`
	CreatedAt   string         `json:"createdAt"`
	UpdatedAt   string         `json:"updatedAt"`
	URLs        appURLs        `json:"urls"`
	Pages       []revisionPage `json:"pages"`
	// Document is set when the page is read with format=document.
	Document *node `json:"document"`
}

type site struct {
	ID           string       `json:"id"`
	Title        string       `json:"title"`
	Type         string       `json:"type"`
	Visibility   string       `json:"visibility"`
	Published    bool         `json:"published"`
	DefaultLevel defaultLevel `json:"defaultLevel"`
	CreatedAt    string       `json:"createdAt"`
	URLs         appURLs      `json:"urls"`
}

type siteSpace struct {
	Space struct {
		ID string `json:"id"`
	} `json:"space"`
}

type member struct {
	ServiceAccount bool `json:"serviceAccount"`
	User           struct {
		DisplayName string `json:"displayName"`
	} `json:"user"`
}

// catalogPage is one page the run catalogues, flattened out of its space's tree.
type catalogPage struct {
	page   revisionPage
	space  *space
	parent string
	doc    *node
}

type catalogSite struct {
	site   site
	org    string
	spaces []string
}

// reader holds what one run read.
type reader struct {
	config      *Config
	client      *client
	orgs        []organization
	members     map[string][]string
	collections []collection
	spaces      []space
	pages       []catalogPage
	sites       []catalogSite
	// unread are the IDs of the spaces max_pages left pages of unread.
	unread []string
	// closed are the IDs of the spaces left out because not every member may open them.
	closed []string
	// open are the IDs of the spaces that the config names or GitBook says every member may open, and openPages the MRNs of their pages.
	open, openPages map[string]bool
	// sitesUnsaid holds the organizations some of whose sites, or the spaces in them, were not read.
	sitesUnsaid map[string]bool
	// unplaced are the IDs of those left out because GitBook listed no collection, though the space is in one and takes its access from it.
	unplaced []string
}

func (r *reader) read(ctx context.Context) error {
	r.sitesUnsaid = map[string]bool{}
	orgs, err := list[organization](ctx, r.client, "/orgs", nil)
	if err != nil {
		return fmt.Errorf("listing organizations: %w", err)
	}
	for _, o := range orgs {
		if len(r.config.Organizations) == 0 || slices.Contains(r.config.Organizations, o.ID) {
			r.orgs = append(r.orgs, o)
		}
	}
	for _, id := range r.config.Organizations {
		if !slices.ContainsFunc(r.orgs, func(o organization) bool { return o.ID == id }) {
			return fmt.Errorf("organization %s is not one the token belongs to", id)
		}
	}
	r.members = map[string][]string{}
	for _, o := range r.orgs {
		if err := r.readOrganization(ctx, &o); err != nil {
			return err
		}
	}
	for _, id := range r.config.Spaces {
		if !slices.ContainsFunc(r.spaces, func(s space) bool { return s.ID == id }) {
			return fmt.Errorf("space %s is not one the token can read", id)
		}
	}
	r.leaveOutRestricted()
	if !r.config.IncludeSites {
		r.sites = nil
	}
	r.keepCollections()
	for i := range r.spaces {
		if len(r.pages) >= r.config.MaxPages {
			log.Warn().Int("max_pages", r.config.MaxPages).Msg("Reached max_pages; the remaining spaces' pages are not catalogued")
			for _, s := range r.spaces[i:] {
				if !slices.Contains(r.unread, s.ID) {
					r.unread = append(r.unread, s.ID)
				}
			}
			break
		}
		if err := r.readPages(ctx, &r.spaces[i]); err != nil {
			return err
		}
	}
	return nil
}

func (r *reader) readOrganization(ctx context.Context, o *organization) error {
	base := "/orgs/" + pathID(o.ID)
	cols, err := list[collection](ctx, r.client, base+"/collections", nil)
	if err != nil {
		return fmt.Errorf("listing the collections of %s: %w", oneLine(o.Title), err)
	}
	for _, c := range cols {
		if c.Organization == "" {
			c.Organization = o.ID
		}
		r.collections = append(r.collections, c)
	}
	spaces, err := list[space](ctx, r.client, base+"/spaces", nil)
	if err != nil {
		return fmt.Errorf("listing the spaces of %s: %w", oneLine(o.Title), err)
	}
	for _, s := range spaces {
		if s.DeletedAt != "" || !idPattern.MatchString(s.ID) {
			continue
		}
		if len(r.config.Spaces) > 0 && !slices.Contains(r.config.Spaces, s.ID) {
			continue
		}
		if s.Organization == "" {
			s.Organization = o.ID
		}
		r.spaces = append(r.spaces, s)
	}
	if r.config.IncludeMembers {
		members, err := list[member](ctx, r.client, base+"/members", nil)
		if err != nil {
			return fmt.Errorf("listing the members of %s: %w", oneLine(o.Title), err)
		}
		var names []string
		for _, m := range members {
			if name := oneLine(m.User.DisplayName); name != "" && !m.ServiceAccount {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		names = slices.Compact(names)
		if len(names) > maxMembers {
			log.Warn().Int("members", len(names)).Msg("Keeping the first member names only")
			names = names[:maxMembers]
		}
		r.members[o.ID] = names
	}
	// Who may open a space can hang on its site, so sites are read even when they are not catalogued, unless every space is one the config names.
	if !r.config.IncludeSites && len(r.config.Spaces) > 0 {
		return nil
	}
	sites, err := r.readSites(ctx, o, base)
	if refused(err) && !r.config.IncludeSites {
		log.Warn().Str("organization", o.ID).Msg("The token may not read this organization's sites, so a space that only a site closes is not left out; it needs site:read")
		r.sitesUnsaid[o.ID] = true
		return nil
	}
	if err != nil {
		return err
	}
	r.sites = append(r.sites, sites...)
	return nil
}

// refused reports whether GitBook has nothing there that the token may read, or the plan has no such thing.
func refused(err error) bool {
	if err == nil {
		return false
	}
	s := statusOf(err)
	return s == http.StatusForbidden || s == http.StatusNotFound || s == http.StatusPaymentRequired
}

// readSites reads an organization's sites and the spaces each publishes.
func (r *reader) readSites(ctx context.Context, o *organization, base string) ([]catalogSite, error) {
	sites, err := list[site](ctx, r.client, base+"/sites", nil)
	if err != nil {
		return nil, fmt.Errorf("listing the sites of %s: %w", oneLine(o.Title), err)
	}
	var out []catalogSite
	for _, s := range sites {
		if !idPattern.MatchString(s.ID) {
			continue
		}
		linked, err := list[siteSpace](ctx, r.client, base+"/sites/"+pathID(s.ID)+"/site-spaces", nil)
		if refused(err) {
			log.Warn().Str("site", s.ID).Msg("The token may not read this site's spaces, so a space that only this site closes is not left out")
			r.sitesUnsaid[o.ID] = true
			out = append(out, catalogSite{site: s, org: o.ID})
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("listing the spaces of site %s: %w", oneLine(s.Title), err)
		}
		cs := catalogSite{site: s, org: o.ID}
		for _, l := range linked {
			if l.Space.ID != "" && !slices.Contains(cs.spaces, l.Space.ID) {
				cs.spaces = append(cs.spaces, l.Space.ID)
			}
		}
		out = append(out, cs)
	}
	return out, nil
}

// keepCollections drops, when only some spaces are catalogued, the collections that hold none of them.
func (r *reader) keepCollections() {
	if len(r.config.Spaces) == 0 {
		return
	}
	byID := map[string]collection{}
	for _, c := range r.collections {
		byID[c.ID] = c
	}
	keep := map[string]bool{}
	for _, s := range r.spaces {
		for id, depth := s.Parent, 0; id != "" && !keep[id] && depth < 100; depth++ {
			keep[id] = true
			id = byID[id].Parent
		}
	}
	var kept []collection
	for _, c := range r.collections {
		if keep[c.ID] {
			kept = append(kept, c)
		}
	}
	r.collections = kept
}

// readPages reads a space's page tree from its current revision and, when text or links are wanted, each document page.
func (r *reader) readPages(ctx context.Context, s *space) error {
	var rev struct {
		ID    string         `json:"id"`
		Pages []revisionPage `json:"pages"`
	}
	if err := r.client.get(ctx, "/spaces/"+pathID(s.ID)+"/content", nil, &rev); err != nil {
		return fmt.Errorf("reading the pages of %s: %w", oneLine(s.Title), err)
	}
	var walk func(pages []revisionPage, parent string) error
	walk = func(pages []revisionPage, parent string) error {
		for _, p := range pages {
			if p.Type == "link" || !idPattern.MatchString(p.ID) {
				continue
			}
			if len(r.pages) >= r.config.MaxPages {
				log.Warn().Int("max_pages", r.config.MaxPages).Msg("Reached max_pages; the remaining pages are not catalogued")
				if !slices.Contains(r.unread, s.ID) {
					r.unread = append(r.unread, s.ID)
				}
				return nil
			}
			cp := catalogPage{page: p, space: s, parent: parent}
			if p.Type == "document" && (r.config.IncludeContent || r.config.IncludeLinks) {
				var full revisionPage
				q := url.Values{"format": {"document"}}
				if err := r.client.get(ctx, "/spaces/"+pathID(s.ID)+"/content/page/"+pathID(p.ID), q, &full); err != nil {
					return fmt.Errorf("reading page %s of %s: %w", oneLine(p.Title), oneLine(s.Title), err)
				}
				cp.doc = full.Document
				// The tree may leave a page's link, times or description out; the page itself carries them.
				for _, f := range []struct {
					dst *string
					src string
				}{
					{&cp.page.URLs.App, full.URLs.App}, {&cp.page.CreatedAt, full.CreatedAt}, {&cp.page.UpdatedAt, full.UpdatedAt}, {&cp.page.Description, full.Description},
				} {
					if *f.dst == "" {
						*f.dst = f.src
					}
				}
			}
			r.pages = append(r.pages, cp)
			if err := walk(p.Pages, p.ID); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(rev.Pages, "")
}

func (r *reader) build() *pluginsdk.DiscoveryResult {
	cfg := r.config
	result := &pluginsdk.DiscoveryResult{}
	for _, id := range r.unread {
		result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: cfg.AssetMRN(spaceType, provider, id), Type: pageType, Reason: fmt.Sprintf("The run stopped at %d pages, the pipeline's max_pages. Raise it to read the rest.", cfg.MaxPages)})
	}
	const noCollections = "GitBook listed no collection, though some spaces are in one, so who may open those is not known. The token's user may have lost its access to the collections."
	if len(r.unplaced) > 0 {
		result.NotRead = append(result.NotRead, pluginsdk.NotRead{Type: collectionType, Reason: noCollections})
	}
	for _, id := range r.unplaced {
		result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: cfg.AssetMRN(spaceType, provider, id), Reason: noCollections})
	}
	// While something is unread or no space is sent, Marmot keeps what may belong to it, unless the run names what held it.
	for _, id := range r.closed {
		if mrn := cfg.AssetMRN(spaceType, provider, id); len(result.NotRead) > 0 || len(r.spaces) == 0 {
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &mrn, Type: spaceType, Providers: []string{provider}, AttachOnly: true})
		}
	}
	edge := func(source, target, kind string) {
		if source != "" && target != "" && source != target {
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
		}
	}

	orgMRN := map[string]string{}
	for _, o := range r.orgs {
		mrn := cfg.AssetMRN(organizationType, provider, o.ID)
		orgMRN[o.ID] = mrn
		metadata := map[string]any{"organization_id": o.ID}
		setIf(metadata, "type", o.Type)
		setIf(metadata, "created_at", o.CreatedAt)
		link := cleanURL(o.URLs.App)
		setIf(metadata, "url", link)
		if names, ok := r.members[o.ID]; ok && cfg.IncludeMembers {
			metadata["members"] = names
		}
		result.Assets = append(result.Assets, r.asset(organizationType, oneLine(o.Title), mrn, "", link, metadata))
	}

	collectionMRN := map[string]string{}
	for _, c := range r.collections {
		collectionMRN[c.ID] = cfg.AssetMRN(collectionType, provider, c.ID)
	}
	for _, c := range r.collections {
		mrn := collectionMRN[c.ID]
		metadata := map[string]any{"collection_id": c.ID, "organization_id": c.Organization}
		if collectionMRN[c.Parent] != "" {
			setIf(metadata, "parent_collection_id", c.Parent)
		}
		link := cleanURL(c.URLs.App)
		setIf(metadata, "url", link)
		result.Assets = append(result.Assets, r.asset(collectionType, oneLine(c.Title), mrn, strings.TrimSpace(c.Description), link, metadata))
		if parent := collectionMRN[c.Parent]; parent != "" {
			edge(parent, mrn, containsEdge)
		} else {
			edge(orgMRN[c.Organization], mrn, containsEdge)
		}
	}

	spaceMRN := map[string]string{}
	for i := range r.spaces {
		s := &r.spaces[i]
		mrn := cfg.AssetMRN(spaceType, provider, s.ID)
		spaceMRN[s.ID] = mrn
		metadata := map[string]any{"space_id": s.ID, "organization_id": s.Organization}
		if collectionMRN[s.Parent] != "" {
			setIf(metadata, "collection_id", s.Parent)
		}
		setIf(metadata, "visibility", s.Visibility)
		setIf(metadata, "language", s.Language)
		setIf(metadata, "created_at", s.CreatedAt)
		link := cleanURL(s.URLs.App)
		setIf(metadata, "url", link)
		if openlyPublished(s.Visibility) {
			setIf(metadata, "published_url", cleanURL(s.URLs.Published))
		}
		var repo string
		if g := s.GitSync; g != nil {
			kind := strings.TrimSuffix(g.Provider, "-legacy")
			repoURL := gitRepositoryURL(g, kind)
			setIf(metadata, "git_provider", kind)
			setIf(metadata, "git_repository", oneLine(g.RepoName))
			setIf(metadata, "git_url", cleanURL(g.URL))
			setIf(metadata, "git_branch", gitBranch(g.URL, kind))
			if m, ok := repositoryMRN(repoURL, cfg.RepositoryHosts, cfg.RepositoryZones); ok {
				repo = m
			}
		}
		result.Assets = append(result.Assets, r.asset(spaceType, oneLine(s.Title), mrn, "", link, metadata))
		if parent := collectionMRN[s.Parent]; parent != "" {
			edge(parent, mrn, containsEdge)
		} else {
			edge(orgMRN[s.Organization], mrn, containsEdge)
		}
		edge(mrn, repo, referencesEdge)
	}

	type pageInfo struct {
		mrn, title, href string
	}
	pages := map[pageLink]pageInfo{}
	for _, p := range r.pages {
		pages[pageLink{Space: p.space.ID, Page: p.page.ID}] = pageInfo{
			mrn:   cfg.AssetMRN(pageType, provider, p.space.ID, p.page.ID),
			title: pageTitle(p.page.Title),
			href:  cleanURL(p.page.URLs.App),
		}
	}
	for _, p := range r.pages {
		key := pageLink{Space: p.space.ID, Page: p.page.ID}
		info := pages[key]
		metadata := map[string]any{"page_id": p.page.ID, "space_id": p.space.ID, "space": oneLine(p.space.Title), "page_type": p.page.Type, "hidden": p.page.Hidden}
		setIf(metadata, "path", p.page.Path)
		setIf(metadata, "parent_page_id", p.parent)
		setIf(metadata, "created_at", p.page.CreatedAt)
		setIf(metadata, "updated_at", p.page.UpdatedAt)
		setIf(metadata, "url", info.href)
		result.Assets = append(result.Assets, r.asset(pageType, info.title, info.mrn, oneLine(p.page.Description), info.href, metadata))
		if parent, ok := pages[pageLink{Space: p.space.ID, Page: p.parent}]; ok && p.parent != "" {
			edge(parent.mrn, info.mrn, containsEdge)
		} else {
			edge(spaceMRN[p.space.ID], info.mrn, containsEdge)
		}
		if p.doc == nil {
			continue
		}
		resolve := func(l pageLink) (string, string, bool) {
			if l.Space == "" {
				l.Space = p.space.ID
			}
			target, ok := pages[l]
			return target.title, target.href, ok
		}
		text, links := markdown(p.doc, resolve)
		if cfg.IncludeLinks {
			for _, l := range links {
				if l.Space == "" {
					l.Space = p.space.ID
				}
				if target, ok := pages[l]; ok {
					edge(info.mrn, target.mrn, referencesEdge)
				}
			}
		}
		if cfg.IncludeContent && strings.TrimSpace(text) != "" {
			r.openPages[info.mrn] = r.open[p.space.ID]
			result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: info.mrn, Content: capText(text, maxContentBytes), Source: provider})
		}
	}

	for _, cs := range r.sites {
		s := cs.site
		mrn := cfg.AssetMRN(siteType, provider, s.ID)
		metadata := map[string]any{"site_id": s.ID, "organization_id": cs.org, "published": s.Published}
		setIf(metadata, "type", s.Type)
		setIf(metadata, "visibility", s.Visibility)
		setIf(metadata, "created_at", s.CreatedAt)
		link := cleanURL(s.URLs.App)
		setIf(metadata, "url", link)
		if s.Published && openlyPublished(s.Visibility) {
			setIf(metadata, "published_url", cleanURL(s.URLs.Published))
		}
		result.Assets = append(result.Assets, r.asset(siteType, oneLine(s.Title), mrn, "", link, metadata))
		edge(orgMRN[cs.org], mrn, containsEdge)
		for _, id := range cs.spaces {
			edge(mrn, spaceMRN[id], referencesEdge)
		}
	}
	return result
}

func pageTitle(title string) string {
	if t := oneLine(title); t != "" {
		return t
	}
	return "Untitled"
}

// openlyPublished says whether a published address may be catalogued: only for content anyone can open. A share-link or visitor-auth address is left out, since it is meant for a chosen audience.
func openlyPublished(visibility string) bool {
	return visibility == "public" || visibility == "unlisted"
}

func setIf(metadata map[string]any, key, value string) {
	if value = strings.TrimSpace(value); value != "" {
		metadata[key] = value
	}
}

// cleanURL keeps an http or https address without its query, fragment or user info, so no token or tracking value carried in one reaches the catalog.
func cleanURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	u.RawQuery, u.Fragment, u.User, u.RawFragment = "", "", nil, ""
	return u.String()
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "GitBook", Icon: "gitbook", URL: link}}
	}
	return asset
}
