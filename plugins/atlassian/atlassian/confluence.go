package atlassian

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// spacePageSize is the most Confluence's v2 API returns per page.
	spacePageSize = 250
	// pagePageSize is smaller when bodies come along, so one response
	// stays a sensible size.
	pagePageSize     = 250
	pageBodyPageSize = 50
	// maxUsersPerLookup is the most accounts users-bulk takes at once.
	maxUsersPerLookup = 250
	// maxCursorPages bounds any one listing, so a cursor that never ends
	// cannot keep a run going.
	maxCursorPages = 10000
)

type confluenceSpace struct {
	ID          string `json:"id"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	AuthorID    string `json:"authorId"`
	OwnerID     string `json:"spaceOwnerId"`
	CreatedAt   string `json:"createdAt"`
	HomepageID  string `json:"homepageId"`
	Description *struct {
		Plain *struct {
			Value string `json:"value"`
		} `json:"plain"`
	} `json:"description"`
	Links struct {
		WebUI string `json:"webui"`
	} `json:"_links"`
}

type confluencePage struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	SpaceID    string `json:"spaceId"`
	ParentID   string `json:"parentId"`
	ParentType string `json:"parentType"`
	AuthorID   string `json:"authorId"`
	OwnerID    string `json:"ownerId"`
	CreatedAt  string `json:"createdAt"`
	Version    *struct {
		CreatedAt string `json:"createdAt"`
		Number    int    `json:"number"`
	} `json:"version"`
	Body *struct {
		AtlasDocFormat *struct {
			Value string `json:"value"`
		} `json:"atlas_doc_format"`
	} `json:"body"`
	Links struct {
		WebUI string `json:"webui"`
	} `json:"_links"`
}

// cursorPage is one page of a v2 listing. The next page's link is
// relative to the site, so only its cursor is taken from it: through the
// gateway the path differs.
type cursorPage[T any] struct {
	Results []T `json:"results"`
	Links   struct {
		Next string `json:"next"`
	} `json:"_links"`
}

func nextCursor(next string) string {
	if next == "" {
		return ""
	}
	u, err := url.Parse(next)
	if err != nil {
		return ""
	}
	return u.Query().Get("cursor")
}

// listCursor pages through a v2 listing, up to limit items.
func listCursor[T any](ctx context.Context, c *client, path string, query url.Values, limit int) ([]T, error) {
	var out []T
	cursor := ""
	for range maxCursorPages {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page cursorPage[T]
		if err := c.get(ctx, c.confluence, path, q, &page); err != nil {
			return out, err
		}
		out = append(out, page.Results...)
		if limit > 0 && len(out) >= limit {
			return out[:limit], nil
		}
		next := nextCursor(page.Links.Next)
		if next == "" {
			return out, nil
		}
		// An empty page can have more after it, as Confluence takes out what the login may not view once it has cut the page.
		if next == cursor {
			return out, fmt.Errorf("listing %s: Confluence points back at the same page", path)
		}
		cursor = next
	}
	return out, fmt.Errorf("listing %s: more than %d pages", path, maxCursorPages)
}

func (b *builder) confluence(ctx context.Context) error {
	q := url.Values{"limit": {strconv.Itoa(spacePageSize)}, "status": {"current"}, "description-format": {"plain"}}
	if len(b.config.Spaces) > 0 {
		q.Set("keys", strings.Join(b.config.Spaces, ","))
	}
	spaces, err := listCursor[confluenceSpace](ctx, b.client, "/wiki/api/v2/spaces", q, 0)
	if err != nil {
		return fmt.Errorf("listing Confluence spaces: %w", err)
	}
	for _, k := range b.config.Spaces {
		if !slices.ContainsFunc(spaces, func(s confluenceSpace) bool { return s.Key == k }) {
			log.Warn().Str("space", k).Msg("Configured Confluence space is not on the site, or the credential cannot view it")
			b.result.NotRead = append(b.result.NotRead, pluginsdk.NotRead{Under: b.config.AssetMRN(spaceType, confluenceProvider, b.host, k), Type: spaceType, Reason: "Some Confluence spaces the pipeline names are not on the site, or the login may not view them. Take those that are gone out of the pipeline."})
		}
	}

	var kept []confluenceSpace
	pages := map[string][]confluencePage{}
	unread := map[string]pluginsdk.NotRead{}
	accounts := map[string]bool{}
	limits := newRestrictions(b.client)
	limited := 0
	for _, s := range spaces {
		if len(b.config.Spaces) > 0 && !slices.Contains(b.config.Spaces, s.Key) {
			continue
		}
		if s.Type == "personal" && !b.config.IncludePersonal && !slices.Contains(b.config.Spaces, s.Key) {
			continue
		}
		kept = append(kept, s)
		accounts[firstNonEmpty(s.OwnerID, s.AuthorID)] = true
		pq := url.Values{"status": {"current"}, "limit": {strconv.Itoa(pagePageSize)}}
		if b.config.IncludeContent {
			pq.Set("body-format", "atlas_doc_format")
			pq.Set("limit", strconv.Itoa(pageBodyPageSize))
		}
		list, err := listCursor[confluencePage](ctx, b.client, "/wiki/api/v2/spaces/"+url.PathEscape(s.ID)+"/pages", pq, b.config.MaxPages)
		if err != nil {
			log.Warn().Err(err).Str("space", s.Key).Msg("Failed to list Confluence pages")
			unread[s.ID] = notListed("", pageType, "pages of some Confluence spaces")
		}
		cut, limitedBefore := len(list) >= b.config.MaxPages, limited
		who, err := limits.ofPages(ctx, list)
		if err != nil {
			return fmt.Errorf("reading who can view the pages of Confluence space %s: %w", s.Key, err)
		}
		list = slices.DeleteFunc(list, func(p confluencePage) bool {
			switch who[p.ID] {
			case accessLimited:
				limited++
				b.left = append(b.left, leftOut{b.config.AssetMRN(pageType, confluenceProvider, b.host, s.Key, p.ID), pageType, confluenceProvider})
			case accessUnread:
				if _, ok := unread[s.ID]; !ok {
					unread[s.ID] = pluginsdk.NotRead{Type: pageType, Reason: "Who can view some Confluence pages could not be read."}
				}
			}
			return who[p.ID] != accessOpen
		})
		// A page whose child pages fall past the limit looks as if they were deleted. Below a limited page they must go, and a page that was not listed can't be told to be below one.
		if _, ok := unread[s.ID]; !ok && cut && limited == limitedBefore {
			unread[s.ID] = pluginsdk.NotRead{Type: pageType, Reason: fmt.Sprintf("Some Confluence spaces have %d pages or more, the pipeline's max_pages_per_space. Raise it to read the rest.", b.config.MaxPages)}
		}
		pages[s.ID] = list
		for _, p := range list {
			accounts[firstNonEmpty(p.OwnerID, p.AuthorID)] = true
		}
	}
	if limited > 0 {
		log.Info().Int("pages", limited).Msg("Left out Confluence pages that only some people may view")
	}
	// A login that lost the team's spaces still sees its own personal one, which the pipeline may leave out.
	b.noSpaces = len(kept) == 0 && len(b.config.Spaces) == 0
	delete(accounts, "")
	names := b.userNames(ctx, accounts)

	for _, s := range kept {
		open := false
		if b.config.IncludeContent && len(pages[s.ID]) > 0 {
			if open, err = b.spaceOpen(ctx, s); err != nil {
				return fmt.Errorf("reading who can view Confluence space %s: %w", s.Key, err)
			}
		}
		spaceMRN := b.addSpace(s, names)
		if n, ok := unread[s.ID]; ok {
			n.Under = spaceMRN
			b.result.NotRead = append(b.result.NotRead, n)
		}
		pageMRN := map[string]string{}
		for _, p := range pages[s.ID] {
			pageMRN[p.ID] = b.config.AssetMRN(pageType, confluenceProvider, b.host, s.Key, p.ID)
		}
		for i := range pages[s.ID] {
			p := &pages[s.ID][i]
			parent := spaceMRN
			// A page under another page hangs under it; one under a
			// folder or whiteboard, or a parent not catalogued, under the
			// space.
			if p.ParentType == "page" {
				if m, ok := pageMRN[p.ParentID]; ok {
					parent = m
				}
			}
			b.addPage(s, p, pageMRN[p.ID], parent, names, open)
		}
	}
	return nil
}

// userNames looks up display names for account ids. A credential that
// cannot read users leaves owners out rather than failing the run.
func (b *builder) userNames(ctx context.Context, accounts map[string]bool) map[string]string {
	ids := make([]string, 0, len(accounts))
	for id := range accounts {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	names := map[string]string{}
	for start := 0; start < len(ids); start += maxUsersPerLookup {
		batch := ids[start:min(start+maxUsersPerLookup, len(ids))]
		var resp struct {
			Results []struct {
				AccountID   string `json:"accountId"`
				DisplayName string `json:"displayName"`
				PublicName  string `json:"publicName"`
			} `json:"results"`
		}
		if err := b.client.post(ctx, b.client.confluence, "/wiki/api/v2/users-bulk", map[string]any{"accountIds": batch}, &resp); err != nil {
			log.Warn().Err(err).Msg("Cannot look up Confluence users, so page owners are left out")
			return names
		}
		for _, u := range resp.Results {
			if n := oneLine(firstNonEmpty(u.DisplayName, u.PublicName)); n != "" {
				names[u.AccountID] = n
			}
		}
	}
	return names
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// webLink makes a v2 webui link absolute: it is relative to the site's
// /wiki root.
func (b *builder) webLink(webui string) string {
	if webui == "" || !strings.HasPrefix(webui, "/") {
		return ""
	}
	return b.client.site + "/wiki" + webui
}

func (b *builder) addSpace(s confluenceSpace, names map[string]string) string {
	mrn := b.config.AssetMRN(spaceType, confluenceProvider, b.host, s.Key)
	link := b.webLink(s.Links.WebUI)
	if link == "" {
		link = b.client.site + "/wiki/spaces/" + url.PathEscape(s.Key)
	}
	metadata := map[string]any{
		"site":       b.client.site,
		"space_id":   s.ID,
		"key":        s.Key,
		"space_type": s.Type,
		"url":        link,
		"created_at": s.CreatedAt,
	}
	setOwner(metadata, names[firstNonEmpty(s.OwnerID, s.AuthorID)])
	description := ""
	if s.Description != nil && s.Description.Plain != nil {
		description = oneLine(s.Description.Plain.Value)
	}
	b.add(confluenceProvider, spaceType, oneLine(s.Name), mrn, description, link, metadata, nil)
	return mrn
}

func (b *builder) addPage(s confluenceSpace, p *confluencePage, mrn, parent string, names map[string]string, open bool) {
	link := b.webLink(p.Links.WebUI)
	metadata := map[string]any{
		"site":       b.client.site,
		"page_id":    p.ID,
		"space":      s.Key,
		"created_at": p.CreatedAt,
	}
	if link != "" {
		metadata["url"] = link
	}
	if p.ParentID != "" {
		metadata["parent_id"] = p.ParentID
		metadata["parent_type"] = p.ParentType
	}
	if p.Version != nil {
		metadata["version"] = p.Version.Number
		metadata["updated_at"] = p.Version.CreatedAt
	}
	setOwner(metadata, names[firstNonEmpty(p.OwnerID, p.AuthorID)])
	if p.ID == s.HomepageID {
		metadata["homepage"] = true
	}
	title := oneLine(p.Title)
	if title == "" {
		title = "Untitled"
	}
	if !b.add(confluenceProvider, pageType, title, mrn, "", link, metadata, nil) {
		return
	}
	b.contains(parent, mrn)
	if p.Body != nil && p.Body.AtlasDocFormat != nil {
		b.document(confluenceProvider, mrn, adfStringToMarkdown(p.Body.AtlasDocFormat.Value), metadata, open)
	}
}
