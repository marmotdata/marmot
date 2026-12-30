package outline

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. What only some may see, or nothing is known of, is left out before, so every text that is sent gets it.
const openStatistic = "marmot.text.open"

// user is a person as Outline embeds them. Only the display name is kept: the email and avatar are left out.
type user struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type collection struct {
	ID          string  `json:"id"`
	URLID       string  `json:"urlId"`
	URL         string  `json:"url"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Icon        string  `json:"icon"`
	Permission  *string `json:"permission"`
	Sharing     bool    `json:"sharing"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
	ArchivedAt  *string `json:"archivedAt"`
	DeletedAt   *string `json:"deletedAt"`
}

// open reports whether everyone in the workspace may read the collection.
func (c *collection) open() bool {
	return c.Permission != nil && (*c.Permission == "read" || *c.Permission == "read_write")
}

// named reports whether a list of collection IDs holds one.
func named(ids []string, id string) bool {
	return slices.ContainsFunc(ids, func(n string) bool { return strings.EqualFold(n, id) })
}

// mayRead reports whether the pipeline may read a collection. A private one has members of its own, so it is read only when the pipeline names it.
func (c *Config) mayRead(col *collection) bool {
	return col.open() || named(c.Collections, col.ID)
}

type document struct {
	ID               string  `json:"id"`
	URLID            string  `json:"urlId"`
	URL              string  `json:"url"`
	Path             string  `json:"path"`
	Title            string  `json:"title"`
	Text             string  `json:"text"`
	CollectionID     string  `json:"collectionId"`
	ParentDocumentID string  `json:"parentDocumentId"`
	Template         bool    `json:"template"`
	Revision         int64   `json:"revision"`
	CreatedAt        string  `json:"createdAt"`
	UpdatedAt        string  `json:"updatedAt"`
	PublishedAt      *string `json:"publishedAt"`
	ArchivedAt       *string `json:"archivedAt"`
	DeletedAt        *string `json:"deletedAt"`
	CreatedBy        *user   `json:"createdBy"`
	UpdatedBy        *user   `json:"updatedBy"`
}

// published says whether a document is live: published, and neither archived nor in the trash.
func (d *document) published() bool {
	return d.PublishedAt != nil && *d.PublishedAt != "" && (d.ArchivedAt == nil || *d.ArchivedAt == "") && (d.DeletedAt == nil || *d.DeletedAt == "")
}

func (d *document) path() string {
	if d.Path != "" {
		return d.Path
	}
	return d.URL
}

type group struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   string `json:"createdAt"`
}

// workspace is what one run read.
type workspace struct {
	config *Config
	client *client
	// siteURL is where the workspace is served, as Outline reports it, such as https://acme.getoutline.com; links in the catalog point there.
	siteURL     string
	collections []collection
	documents   []document
	groups      []group
	// private holds the MRNs of the private collections left out.
	private []string
	// cut holds the MRNs of the collections whose every document is past max_documents.
	cut []string
	// unpublished holds the MRNs of the documents left out because they are not published.
	unpublished []string
}

// read lists the collections, their published documents and the groups. A configured collection the key cannot see fails the run.
func (w *workspace) read(ctx context.Context) error {
	var auth struct {
		Team struct {
			URL string `json:"url"`
		} `json:"team"`
	}
	if err := w.client.call(ctx, "auth.info", nil, &auth); err != nil {
		return fmt.Errorf("checking the API key: %w", err)
	}
	w.siteURL = w.config.URL
	if u, err := url.Parse(auth.Team.URL); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil {
		w.siteURL = u.Scheme + "://" + u.Host
	}
	all, err := list[collection](ctx, w.client, "collections.list", nil)
	if err != nil {
		return fmt.Errorf("listing collections: %w", err)
	}
	for _, c := range all {
		if c.ArchivedAt != nil && *c.ArchivedAt != "" || c.DeletedAt != nil && *c.DeletedAt != "" {
			continue
		}
		if len(w.config.Collections) > 0 && !named(w.config.Collections, c.ID) {
			continue
		}
		if !w.config.mayRead(&c) {
			w.private = append(w.private, w.config.AssetMRN(collectionType, provider, c.ID))
			continue
		}
		w.collections = append(w.collections, c)
	}
	if len(w.private) > 0 {
		log.Info().Int("collections", len(w.private)).Msg("Left out private collections the pipeline does not name")
	}
	for _, id := range w.config.Collections {
		if !slices.ContainsFunc(w.collections, func(c collection) bool { return strings.EqualFold(c.ID, id) }) {
			return fmt.Errorf("collection %s is not one the API key can read", id)
		}
	}

	for _, c := range w.collections {
		docs, err := list[document](ctx, w.client, "documents.list", map[string]any{"collectionId": c.ID, "sort": "createdAt", "direction": "ASC"})
		if err != nil {
			return fmt.Errorf("listing the documents of collection %s: %w", oneLine(c.Name), err)
		}
		docs = slices.DeleteFunc(docs, func(d document) bool { return d.CollectionID != c.ID })
		unpublished := map[string]bool{}
		for _, d := range docs {
			if !d.published() {
				unpublished[d.ID] = true
				w.unpublished = append(w.unpublished, w.config.AssetMRN(documentType, provider, d.ID))
			}
		}
		full, kept := false, 0
		for _, d := range docs {
			if unpublished[d.ID] {
				continue
			}
			if len(w.documents) < w.config.MaxDocuments {
				kept++
				w.documents = append(w.documents, d)
				continue
			}
			if !full {
				full = true
				log.Warn().Int("max_documents", w.config.MaxDocuments).Msg("Reached max_documents; the remaining documents are not catalogued")
				if kept == 0 {
					w.cut = append(w.cut, w.config.AssetMRN(collectionType, provider, c.ID))
				}
			}
			// Marmot lets go of an unpublished document with what was in it, so what is published in one is catalogued past the limit.
			if unpublished[d.ParentDocumentID] {
				w.documents = append(w.documents, d)
			}
		}
	}

	if w.config.IncludeGroups {
		for page := 0; ; page++ {
			if page >= maxPages {
				return fmt.Errorf("groups.list: more than %d pages", maxPages)
			}
			var out struct {
				Groups []group `json:"groups"`
			}
			if err := w.client.call(ctx, "groups.list", map[string]any{"offset": page * pageSize, "limit": pageSize}, &out); err != nil {
				return fmt.Errorf("listing groups: %w", err)
			}
			w.groups = append(w.groups, out.Groups...)
			if len(out.Groups) < pageSize {
				break
			}
		}
	}
	return nil
}

func (w *workspace) build() *pluginsdk.DiscoveryResult {
	cfg := w.config
	result := &pluginsdk.DiscoveryResult{}
	collectionMRN := map[string]string{}
	collectionName := map[string]string{}
	for _, c := range w.collections {
		mrn := cfg.AssetMRN(collectionType, provider, c.ID)
		collectionMRN[c.ID] = mrn
		collectionName[c.ID] = oneLine(c.Name)
		result.Assets = append(result.Assets, w.collectionAsset(&c, mrn))
	}
	documentMRN := map[string]string{}
	byURLID := map[string]string{}
	for _, d := range w.documents {
		mrn := cfg.AssetMRN(documentType, provider, d.ID)
		documentMRN[d.ID] = mrn
		if d.URLID != "" {
			byURLID[d.URLID] = mrn
		}
	}
	contains := func(parent, child string) {
		if parent != "" && parent != child {
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: parent, Target: child, Type: "CONTAINS"})
		}
	}
	hosts := []string{hostOf(cfg.URL), hostOf(w.siteURL)}
	for _, d := range w.documents {
		mrn := documentMRN[d.ID]
		result.Assets = append(result.Assets, w.documentAsset(&d, mrn, collectionName[d.CollectionID]))
		// A document nested under one that is not catalogued, such as a draft's child, hangs off its collection.
		if parent := documentMRN[d.ParentDocumentID]; parent != "" {
			contains(parent, mrn)
		} else {
			contains(collectionMRN[d.CollectionID], mrn)
		}
		if cfg.IncludeLinks {
			for _, target := range linkedURLIDs(d.Text, hosts...) {
				if to := byURLID[target]; to != "" && to != mrn {
					result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: mrn, Target: to, Type: "REFERENCES"})
				}
			}
		}
		if cfg.IncludeContent && strings.TrimSpace(d.Text) != "" {
			result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(d.Text, maxContentBytes), Source: provider})
			result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
		}
	}
	for _, g := range w.groups {
		result.Assets = append(result.Assets, w.teamAsset(&g, cfg.AssetMRN(teamType, provider, g.ID)))
	}
	return result
}

// linkPattern finds the target of each Markdown link.
var linkPattern = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// docPathPattern is a document's path, /doc/<slug>-<url id> or /doc/<url id>.
var docPathPattern = regexp.MustCompile(`^/doc/(?:[^/]*-)?([A-Za-z0-9]{10})/?$`)

// linkedURLIDs returns the URL IDs of the documents a text links to, in order and once each: relative links, and absolute links on one of the Outline's own hosts.
func linkedURLIDs(text string, hosts ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range linkPattern.FindAllStringSubmatch(text, -1) {
		u, err := url.Parse(m[1])
		if err != nil || (u.Host != "" && !slices.ContainsFunc(hosts, func(h string) bool { return h != "" && strings.EqualFold(u.Host, h) })) {
			continue
		}
		id := docPathPattern.FindStringSubmatch(u.Path)
		if id == nil || seen[id[1]] {
			continue
		}
		seen[id[1]] = true
		out = append(out, id[1])
	}
	return out
}

func hostOf(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return u.Host
}

// webURL is the address of a path in Outline's web app.
func (w *workspace) webURL(path string) string {
	if !strings.HasPrefix(path, "/") {
		return ""
	}
	return w.siteURL + path
}

func (w *workspace) collectionAsset(c *collection, mrn string) pluginsdk.Asset {
	metadata := map[string]any{
		"collection_id": c.ID,
		"url_id":        c.URLID,
		"sharing":       c.Sharing,
		"created_at":    c.CreatedAt,
	}
	permission := "none"
	if c.Permission != nil && *c.Permission != "" {
		permission = *c.Permission
	}
	metadata["permission"] = permission
	if c.Icon != "" {
		metadata["icon"] = c.Icon
	}
	link := w.webURL(c.URL)
	if link != "" {
		metadata["url"] = link
	}
	return w.asset(collectionType, oneLine(c.Name), mrn, strings.TrimSpace(c.Description), link, metadata)
}

func (w *workspace) documentAsset(d *document, mrn, collection string) pluginsdk.Asset {
	metadata := map[string]any{
		"document_id":   d.ID,
		"url_id":        d.URLID,
		"collection_id": d.CollectionID,
		"template":      d.Template,
		"created_at":    d.CreatedAt,
		"updated_at":    d.UpdatedAt,
	}
	if d.PublishedAt != nil {
		metadata["published_at"] = *d.PublishedAt
	}
	if collection != "" {
		metadata["collection"] = collection
	}
	if d.ParentDocumentID != "" {
		metadata["parent_document_id"] = d.ParentDocumentID
	}
	if w.config.IncludeOwners {
		if d.CreatedBy != nil {
			if name := oneLine(d.CreatedBy.Name); name != "" {
				metadata["created_by"] = name
				metadata["owner"] = name
				metadata["owners"] = []string{name}
			}
		}
		if d.UpdatedBy != nil {
			if name := oneLine(d.UpdatedBy.Name); name != "" {
				metadata["last_edited_by"] = name
			}
		}
	}
	link := w.webURL(d.path())
	if link != "" {
		metadata["url"] = link
	}
	name := oneLine(d.Title)
	if name == "" {
		name = "Untitled"
	}
	return w.asset(documentType, name, mrn, "", link, metadata)
}

func (w *workspace) teamAsset(g *group, mrn string) pluginsdk.Asset {
	metadata := map[string]any{"group_id": g.ID, "created_at": g.CreatedAt}
	return w.asset(teamType, oneLine(g.Name), mrn, oneLine(g.Description), "", metadata)
}

func (w *workspace) asset(assetType, name, mrn, description, link string, metadata map[string]any) pluginsdk.Asset {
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Outline", Icon: "outline", URL: link}}
	}
	return asset
}
