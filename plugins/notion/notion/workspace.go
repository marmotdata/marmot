package notion

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

type richText struct {
	PlainText string `json:"plain_text"`
}

func plainText(parts []richText) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.PlainText)
	}
	return b.String()
}

// parent is where a Notion object lives. Exactly one id is set, named by
// Type; workspace is a top-level object.
type parent struct {
	Type         string `json:"type"`
	PageID       string `json:"page_id"`
	DataSourceID string `json:"data_source_id"`
	DatabaseID   string `json:"database_id"`
	BlockID      string `json:"block_id"`
}

type partialUser struct {
	ID string `json:"id"`
}

type property struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Type  string        `json:"type"`
	Title propertyTitle `json:"title"`
}

// propertyTitle is a page's title value, an array of rich text, or in a data source's property schema the empty object Notion documents there, which carries no text.
type propertyTitle []richText

func (t *propertyTitle) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		*t = nil
		return nil
	}
	var parts []richText
	if err := json.Unmarshal(data, &parts); err != nil {
		return err
	}
	*t = parts
	return nil
}

// object is a page or a data source as search returns it.
type object struct {
	Object         string              `json:"object"`
	ID             string              `json:"id"`
	CreatedTime    string              `json:"created_time"`
	LastEditedTime string              `json:"last_edited_time"`
	CreatedBy      partialUser         `json:"created_by"`
	LastEditedBy   partialUser         `json:"last_edited_by"`
	Parent         parent              `json:"parent"`
	DatabaseParent *parent             `json:"database_parent"`
	InTrash        bool                `json:"in_trash"`
	URL            string              `json:"url"`
	PublicURL      string              `json:"public_url"`
	Properties     map[string]property `json:"properties"`
	// Title and Description are a data source's own.
	Title       []richText `json:"title"`
	Description []richText `json:"description"`
}

// title is a page's title property, or a data source's title.
func (o *object) title() string {
	if o.Object == "data_source" {
		return oneLine(plainText(o.Title))
	}
	for _, p := range o.Properties {
		if p.Type == "title" {
			return oneLine(plainText(p.Title))
		}
	}
	return ""
}

type searchResponse struct {
	Results       []object `json:"results"`
	NextCursor    string   `json:"next_cursor"`
	HasMore       bool     `json:"has_more"`
	RequestStatus *struct {
		Type             string `json:"type"`
		IncompleteReason string `json:"incomplete_reason"`
	} `json:"request_status"`
}

type user struct {
	ID     string  `json:"id"`
	Type   string  `json:"type"`
	Name   *string `json:"name"`
	Person *struct {
		Email string `json:"email"`
	} `json:"person"`
}

// workspace is what one run read from Notion, and builds the catalogue
// from it.
type workspace struct {
	config *Config
	client *client
	// chosen is whether the token was given its pages one by one.
	chosen bool

	pages       []object
	dataSources []object
	// users maps a user id to a name, or nil when the integration cannot
	// read users.
	users map[string]string
	// blockPage resolves a block id to the page or data source holding it.
	blockPage map[string]parent
}

func (w *workspace) read(ctx context.Context) error {
	if w.config.IncludeDatabases || w.config.IncludeDatabaseRows {
		sources, err := w.search(ctx, "data_source", w.config.MaxPages)
		if err != nil {
			return fmt.Errorf("listing Notion databases: %w", err)
		}
		w.dataSources = sources
	}
	if w.config.IncludePages || w.config.IncludeDatabaseRows {
		pages, err := w.search(ctx, "page", w.config.MaxPages)
		if err != nil {
			return fmt.Errorf("listing Notion pages: %w", err)
		}
		w.pages = pages
	}
	if w.config.IncludeOwners {
		w.users = w.readUsers(ctx)
	}
	return nil
}

// search lists every object of one kind the token can read, up to limit.
func (w *workspace) search(ctx context.Context, kind string, limit int) ([]object, error) {
	var out []object
	cursor := ""
	for {
		body := map[string]any{
			"filter":    map[string]any{"property": "object", "value": kind},
			"page_size": pageSize,
		}
		if cursor != "" {
			body["start_cursor"] = cursor
		}
		var resp searchResponse
		if err := w.client.do(ctx, http.MethodPost, "/v1/search", body, &resp); err != nil {
			return nil, err
		}
		for _, o := range resp.Results {
			if o.InTrash {
				continue
			}
			out = append(out, o)
			if len(out) >= limit {
				log.Warn().Str("kind", kind).Int("limit", limit).Msg("Stopped listing Notion objects at the configured limit")
				return out, nil
			}
		}
		if rs := resp.RequestStatus; rs != nil && rs.Type == "incomplete" {
			log.Warn().Str("kind", kind).Str("reason", rs.IncompleteReason).Msg("Notion search stopped early, so some objects may be missing")
		}
		if !resp.HasMore || resp.NextCursor == "" || resp.NextCursor == cursor {
			return out, nil
		}
		cursor = resp.NextCursor
	}
}

// readUsers maps the workspace's users to names. An integration without
// the user information capability is refused, and owners are left out.
func (w *workspace) readUsers(ctx context.Context) map[string]string {
	users := map[string]string{}
	cursor := ""
	for {
		q := url.Values{"page_size": {fmt.Sprint(pageSize)}}
		if cursor != "" {
			q.Set("start_cursor", cursor)
		}
		var resp struct {
			Results    []user `json:"results"`
			NextCursor string `json:"next_cursor"`
			HasMore    bool   `json:"has_more"`
		}
		if err := w.client.do(ctx, http.MethodGet, "/v1/users?"+q.Encode(), nil, &resp); err != nil {
			log.Warn().Err(err).Msg("Cannot read Notion users, so owners are left out; give the integration the user information capability")
			return nil
		}
		for _, u := range resp.Results {
			if name := userName(u); name != "" {
				users[u.ID] = name
			}
		}
		if !resp.HasMore || resp.NextCursor == "" || resp.NextCursor == cursor {
			return users
		}
		cursor = resp.NextCursor
	}
}

// userName is a person's name, or their email when they have none, as
// Notion leaves a nameless person's name null. Bots are not owners.
func userName(u user) string {
	if u.Type == "bot" {
		return ""
	}
	if u.Name != nil && strings.TrimSpace(*u.Name) != "" {
		return oneLine(*u.Name)
	}
	if u.Person != nil {
		return oneLine(u.Person.Email)
	}
	return ""
}

// resolveBlock follows a block's parents up to the page or data source
// holding it. A page inside a column or toggle has a block as its parent.
func (w *workspace) resolveBlock(ctx context.Context, id string) parent {
	if w.blockPage == nil {
		w.blockPage = map[string]parent{}
	}
	if p, ok := w.blockPage[id]; ok {
		return p
	}
	current := id
	var found parent
	for range 10 {
		var block struct {
			Parent parent `json:"parent"`
		}
		if err := w.client.do(ctx, http.MethodGet, "/v1/blocks/"+url.PathEscape(current), nil, &block); err != nil {
			log.Debug().Err(err).Msg("Cannot resolve a Notion block to its page")
			break
		}
		if block.Parent.Type != "block_id" {
			found = block.Parent
			break
		}
		current = block.Parent.BlockID
	}
	w.blockPage[id] = found
	return found
}

// build turns what was read into assets, CONTAINS edges and
// documentation.
func (w *workspace) build(ctx context.Context) *pluginsdk.DiscoveryResult {
	result := &pluginsdk.DiscoveryResult{}
	cfg := w.config

	sourceMRN := map[string]string{}   // data source id -> MRN
	databaseMRN := map[string]string{} // database id -> MRN of its first data source
	pageMRN := map[string]string{}
	for i := range w.dataSources {
		ds := &w.dataSources[i]
		mrn := cfg.AssetMRN(databaseType, provider, ds.ID)
		sourceMRN[ds.ID] = mrn
		if id := ds.Parent.DatabaseID; id != "" {
			if _, ok := databaseMRN[id]; !ok {
				databaseMRN[id] = mrn
			}
		}
	}

	var keptPages []*object
	for i := range w.pages {
		p := &w.pages[i]
		row := p.Parent.Type == "data_source_id" || p.Parent.Type == "database_id"
		if row && !cfg.IncludeDatabaseRows || !row && !cfg.IncludePages {
			continue
		}
		pageMRN[p.ID] = cfg.AssetMRN(pageType, provider, p.ID)
		keptPages = append(keptPages, p)
	}

	parentMRN := func(p parent) string {
		if p.Type == "block_id" {
			p = w.resolveBlock(ctx, p.BlockID)
		}
		switch p.Type {
		case "page_id":
			return pageMRN[p.PageID]
		case "data_source_id":
			return sourceMRN[p.DataSourceID]
		case "database_id":
			return databaseMRN[p.DatabaseID]
		}
		return ""
	}
	contains := func(parent, child string) {
		if parent != "" && parent != child {
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: parent, Target: child, Type: "CONTAINS"})
		}
	}

	if cfg.IncludeDatabases {
		for i := range w.dataSources {
			ds := &w.dataSources[i]
			asset := w.databaseAsset(ds, sourceMRN[ds.ID])
			result.Assets = append(result.Assets, asset)
			if ds.DatabaseParent != nil {
				contains(parentMRN(*ds.DatabaseParent), *asset.MRN)
			}
		}
	}
	for _, p := range keptPages {
		asset := w.pageAsset(p, pageMRN[p.ID])
		result.Assets = append(result.Assets, asset)
		if up := parentMRN(p.Parent); up != "" {
			// A row's database is only an asset when databases are
			// catalogued.
			if p.Parent.Type == "page_id" || cfg.IncludeDatabases {
				contains(up, *asset.MRN)
			}
		}
	}

	if cfg.IncludeContent {
		result.Documentation = w.contents(ctx, keptPages, pageMRN)
		closed := map[string]bool{}
		for _, d := range result.Documentation {
			if w.chosen {
				result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: d.MRN, MetricName: openMark, Value: 1})
			} else {
				closed[d.MRN] = true
			}
		}
		for _, a := range result.Assets {
			if closed[*a.MRN] {
				a.Metadata["text_closed_reason"] = closedReason
			}
		}
		if len(closed) > 0 {
			log.Warn().Int("pages", len(closed)).Msg("Search and assistants leave the texts of these pages closed. " + closedReason)
		}
	}
	return result
}

func (w *workspace) owners(metadata map[string]any, createdBy, editedBy partialUser) {
	if w.users == nil {
		return
	}
	if name := w.users[createdBy.ID]; name != "" {
		metadata["created_by"] = name
		metadata["owner"] = name
		metadata["owners"] = []string{name}
	}
	if name := w.users[editedBy.ID]; name != "" {
		metadata["last_edited_by"] = name
	}
}

func (w *workspace) pageAsset(p *object, mrn string) pluginsdk.Asset {
	name := p.title()
	if name == "" {
		name = "Untitled"
	}
	metadata := map[string]any{
		"page_id":          p.ID,
		"url":              p.URL,
		"parent_type":      p.Parent.Type,
		"created_time":     p.CreatedTime,
		"last_edited_time": p.LastEditedTime,
	}
	if p.PublicURL != "" {
		metadata["public_url"] = p.PublicURL
	}
	if p.Parent.Type == "data_source_id" || p.Parent.Type == "database_id" {
		metadata["database_row"] = true
	}
	w.owners(metadata, p.CreatedBy, p.LastEditedBy)
	return w.asset(pageType, name, mrn, "", p.URL, metadata)
}

func (w *workspace) databaseAsset(ds *object, mrn string) pluginsdk.Asset {
	name := ds.title()
	if name == "" {
		name = "Untitled"
	}
	metadata := map[string]any{
		"data_source_id":   ds.ID,
		"created_time":     ds.CreatedTime,
		"last_edited_time": ds.LastEditedTime,
	}
	link := ""
	if id := ds.Parent.DatabaseID; id != "" {
		metadata["database_id"] = id
		// A data source has no URL of its own; its database's page does.
		link = "https://www.notion.so/" + strings.ReplaceAll(id, "-", "")
		metadata["url"] = link
	}
	var props []string
	for name, p := range ds.Properties {
		props = append(props, oneLine(name)+" ("+p.Type+")")
	}
	sort.Strings(props)
	if len(props) > 0 {
		metadata["properties"] = props
	}
	w.owners(metadata, ds.CreatedBy, ds.LastEditedBy)
	return w.asset(databaseType, name, mrn, oneLine(plainText(ds.Description)), link, metadata)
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Notion", Icon: "notion", URL: link}}
	}
	return asset
}

// contents reads each page's content as markdown, a few at a time.
func (w *workspace) contents(ctx context.Context, pages []*object, mrns map[string]string) []pluginsdk.Documentation {
	docs := make([]*pluginsdk.Documentation, len(pages))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range contentWorkers {
		wg.Go(func() {
			for i := range jobs {
				p := pages[i]
				var md struct {
					Markdown  string `json:"markdown"`
					Truncated bool   `json:"truncated"`
				}
				if err := w.client.do(ctx, http.MethodGet, "/v1/pages/"+url.PathEscape(p.ID)+"/markdown", nil, &md); err != nil {
					log.Warn().Err(err).Str("page", p.ID).Msg("Failed to read a Notion page's content")
					continue
				}
				if strings.TrimSpace(md.Markdown) == "" {
					continue
				}
				content := capText(md.Markdown, maxContentBytes)
				if md.Truncated || len(content) < len(md.Markdown) {
					log.Debug().Str("page", p.ID).Msg("Notion page content is truncated")
				}
				docs[i] = &pluginsdk.Documentation{MRN: mrns[p.ID], Content: content, Source: provider}
			}
		})
	}
	for i := range pages {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	var out []pluginsdk.Documentation
	for _, d := range docs {
		if d != nil {
			out = append(out, *d)
		}
	}
	return out
}

// oneLine keeps a title on one line, without control characters.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(stripControl(s)), " ")
	return strings.TrimSpace(s)
}
