package bookstack

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// wiki holds what one run read.
type wiki struct {
	config *Config
	c      *client
	base   *url.URL
	// public is the address BookStack writes into its own links (its APP_URL), when /api/system gives it.
	public *url.URL

	books    []*book
	bookByID map[int64]*book
	shelves  []*shelf
	chapters map[int64]*chapter
	pages    []*page
	// notRead names what the run stopped short of, or was shown nothing of.
	notRead []pluginsdk.NotRead
	limits  *limits
	// left holds what only some may see. A book in closedBooks is still read, as a page in it can be open to everyone.
	left []leftOut
	// unknown holds the MRNs of what BookStack does not say that every role may see.
	unknown     map[string]bool
	closedBooks map[int64]bool
}

func newWiki(config *Config, c *client) *wiki {
	return &wiki{config: config, c: c, base: c.base, bookByID: map[int64]*book{}, chapters: map[int64]*chapter{}, limits: newLimits(c), unknown: map[string]bool{}, closedBooks: map[int64]bool{}}
}

// host is the wiki's host as the config names it, the first part of every MRN.
func (w *wiki) host() string { return w.base.Host }

func (w *wiki) link(path string) string { return w.base.String() + path }

func (w *wiki) read(ctx context.Context) error {
	if err := w.readSystem(ctx); err != nil {
		return err
	}
	if err := w.readBooks(ctx); err != nil {
		return err
	}
	if w.config.IncludeShelves {
		if err := w.readShelves(ctx); err != nil {
			return err
		}
	}
	return w.readContents(ctx)
}

// readSystem learns the address BookStack writes into links, so absolute links to it resolve. Versions before /api/system existed answer 404, and then only links to the configured address resolve.
func (w *wiki) readSystem(ctx context.Context) error {
	var s system
	if err := w.c.get(ctx, "/api/system", nil, &s); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("reading the wiki's details: %w", err)
	}
	if u, err := wikiURL(s.BaseURL); err == nil {
		w.public = u
	}
	return nil
}

// listBooks lists every book the token's user can see.
func (w *wiki) listBooks(ctx context.Context) ([]listedEntity, error) {
	var all []listedEntity
	err := list(ctx, w.c, "/api/books", url.Values{"sort": {"+id"}}, func(items []listedEntity) error {
		all = append(all, items...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing the books: %w", err)
	}
	return all, nil
}

// resolveBooks finds the books a list of slugs names. A slug that names no book fails, so a mistyped slug is not mistaken for an empty book.
func resolveBooks(field string, slugs []string, all []listedEntity) ([]listedEntity, error) {
	var out []listedEntity
	for _, s := range slugs {
		i := slices.IndexFunc(all, func(b listedEntity) bool { return strings.EqualFold(b.Slug, s) })
		if i < 0 {
			return nil, fmt.Errorf("%s: the wiki has no book %q that the token's user can see", field, s)
		}
		if !slices.ContainsFunc(out, func(b listedEntity) bool { return b.ID == all[i].ID }) {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// leaveOut reports whether the run leaves out an item because only some may see it, and notes it.
func (w *wiki) leaveOut(ctx context.Context, assetType string, items []item) (bool, error) {
	if w.config.IncludeLimited {
		return false, nil
	}
	mrn := w.mrn(assetType, items[0].id)
	s, err := w.limits.of(ctx, items)
	switch {
	case err != nil:
		return false, err
	case s == limited:
		w.left = append(w.left, leftOut{mrn, assetType})
	case s != open:
		w.unknown[mrn] = true
	}
	return s == limited, nil
}

func (w *wiki) readBooks(ctx context.Context) error {
	all, err := w.listBooks(ctx)
	if err != nil {
		return err
	}
	if len(w.config.Books) > 0 {
		if all, err = resolveBooks("books", w.config.Books, all); err != nil {
			return err
		}
	}
	for _, l := range all {
		var b book
		if err := w.c.get(ctx, "/api/books/"+strconv.FormatInt(l.ID, 10), nil, &b); err != nil {
			return fmt.Errorf("reading book %s: %w", l.Slug, err)
		}
		if w.closedBooks[b.ID], err = w.leaveOut(ctx, bookType, bookItems(b.ID)); err != nil {
			return err
		}
		w.books = append(w.books, &b)
		w.bookByID[b.ID] = &b
	}
	return nil
}

func (w *wiki) readShelves(ctx context.Context) error {
	var listed []listedEntity
	err := list(ctx, w.c, "/api/shelves", url.Values{"sort": {"+id"}}, func(items []listedEntity) error {
		listed = append(listed, items...)
		return nil
	})
	if err != nil {
		return fmt.Errorf("listing the shelves: %w", err)
	}
	for _, l := range listed {
		var s shelf
		if err := w.c.get(ctx, "/api/shelves/"+strconv.FormatInt(l.ID, 10), nil, &s); err != nil {
			return fmt.Errorf("reading shelf %s: %w", l.Slug, err)
		}
		// With a list of books, only the shelves holding one of them are catalogued.
		if len(w.config.Books) > 0 && !slices.ContainsFunc(s.Books, func(b entityRef) bool { return w.bookByID[b.ID] != nil }) {
			continue
		}
		if left, err := w.leaveOut(ctx, shelfType, []item{{kindBookshelf, s.ID}}); err != nil {
			return err
		} else if left {
			continue
		}
		w.shelves = append(w.shelves, &s)
	}
	return nil
}

// wanted reports whether a page in a book's contents is catalogued: drafts and templates only when turned on.
func (w *wiki) wanted(p contentItem) bool {
	return (!p.Draft || w.config.IncludeDrafts) && (!p.Template || w.config.IncludeTemplates)
}

// readContents reads each book's chapters and the pages worth cataloguing, in the book's order.
func (w *wiki) readContents(ctx context.Context) error {
	for _, b := range w.books {
		var pages []contentItem
		for _, item := range b.Contents {
			switch item.Type {
			case "chapter":
				left, err := w.leaveOut(ctx, chapterType, chapterItems(item.ID, b.ID))
				if err != nil {
					return err
				}
				if !left {
					var ch chapter
					if err := w.c.get(ctx, "/api/chapters/"+strconv.FormatInt(item.ID, 10), nil, &ch); err != nil {
						return fmt.Errorf("reading chapter %d of book %s: %w", item.ID, b.Slug, err)
					}
					w.chapters[ch.ID] = &ch
				}
				for _, p := range item.Pages {
					if w.wanted(p) {
						p.ChapterID = item.ID
						pages = append(pages, p)
					}
				}
			case "page":
				if w.wanted(item) {
					pages = append(pages, item)
				}
			}
		}
		for _, listed := range pages {
			id := listed.ID
			if len(w.pages) >= w.config.MaxPages {
				w.unread(fmt.Sprintf("The run stopped at %d pages, the pipeline's max_pages. Raise it to read the rest.", w.config.MaxPages), chapterType, pageType)
				return nil
			}
			if left, err := w.leaveOut(ctx, pageType, pageItems(id, listed.ChapterID, b.ID)); err != nil {
				return err
			} else if left {
				continue
			}
			var p page
			if err := w.c.get(ctx, "/api/pages/"+strconv.FormatInt(id, 10), nil, &p); err != nil {
				return fmt.Errorf("reading page %d of book %s: %w", id, b.Slug, err)
			}
			if !w.wanted(contentItem{Draft: p.Draft, Template: p.Template}) {
				continue
			}
			w.pages = append(w.pages, &p)
		}
	}
	w.nameHidden()
	return nil
}

// pastMax gives the chapters and pages the run did not get to because of max_pages, whose limits are not known. Where something was left out they go too, as one of them may have become limited.
func (w *wiki) pastMax() []leftOut {
	if len(w.pages) < w.config.MaxPages {
		return nil
	}
	known := map[string]bool{}
	for _, l := range w.left {
		known[l.mrn] = true
	}
	for id := range w.chapters {
		known[w.mrn(chapterType, id)] = true
	}
	for _, p := range w.pages {
		known[w.mrn(pageType, p.ID)] = true
	}
	var out []leftOut
	add := func(assetType string, id int64) {
		if mrn := w.mrn(assetType, id); !known[mrn] {
			out = append(out, leftOut{mrn, assetType})
		}
	}
	for _, b := range w.books {
		for _, i := range b.Contents {
			if i.Type == "page" {
				add(pageType, i.ID)
				continue
			}
			add(chapterType, i.ID)
			for _, p := range i.Pages {
				add(pageType, p.ID)
			}
		}
	}
	return out
}

// nameHidden names the kinds of thing of which nothing came though what holds them did. BookStack leaves out what the token's user may not see without saying so, and its roles set shelves, books, chapters and pages apart.
func (w *wiki) nameHidden() {
	const right = " The token's user may have lost the right to view them."
	if len(w.books) == 0 {
		if len(w.shelves) > 0 {
			w.unread("BookStack listed shelves but no book."+right, bookType, chapterType, pageType)
		}
		return
	}
	hasContents, hasPages := false, false
	for _, b := range w.books {
		for _, item := range b.Contents {
			hasContents = true
			hasPages = hasPages || item.Type == "page" || len(item.Pages) > 0
		}
	}
	switch {
	case !hasContents:
		w.unread("BookStack listed books but no chapter or page."+right, chapterType, pageType)
	case !hasPages:
		w.unread("BookStack listed chapters but no page."+right, pageType)
	}
}

// unread names the assets of these types that the run did not send as not read.
func (w *wiki) unread(reason string, types ...string) {
	for _, t := range types {
		w.notRead = append(w.notRead, pluginsdk.NotRead{Type: t, Reason: reason})
	}
}

func (w *wiki) mrn(assetType string, id int64) string {
	return w.config.AssetMRN(assetType, provider, w.host(), strconv.FormatInt(id, 10))
}

func (w *wiki) shelfURL(s *shelf) string { return w.link("/shelves/" + url.PathEscape(s.Slug)) }

func (w *wiki) bookURL(slug string) string { return w.link("/books/" + url.PathEscape(slug)) }

func (w *wiki) chapterURL(bookSlug, slug string) string {
	return w.bookURL(bookSlug) + "/chapter/" + url.PathEscape(slug)
}

func (w *wiki) pageURL(bookSlug string, p *page) string {
	if p.Draft {
		return w.bookURL(bookSlug) + "/draft/" + strconv.FormatInt(p.ID, 10)
	}
	return w.bookURL(bookSlug) + "/page/" + url.PathEscape(p.Slug)
}

var (
	permalinkPath = regexp.MustCompile(`^/link/([0-9]+)/?$`)
	pagePath      = regexp.MustCompile(`^/books/([^/]+)/page/([^/]+)/?$`)
)

// pageLink is what a link in a page points at, when it points at a page of this wiki: a page ID from a /link/<id> permalink, or a book and page slug from a page address. Anything else gives zero values.
func (w *wiki) pageLink(href string) (id int64, bookSlug, pageSlug string) {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil || (u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https") {
		return 0, "", ""
	}
	p := u.Path
	if u.Host != "" {
		var own *url.URL
		for _, o := range []*url.URL{w.base, w.public} {
			if o != nil && strings.EqualFold(u.Host, o.Host) {
				own = o
				break
			}
		}
		if own == nil {
			return 0, "", ""
		}
		if own.Path != "" {
			var ok bool
			if p, ok = strings.CutPrefix(p, own.Path); !ok {
				return 0, "", ""
			}
		}
	} else if w.base.Path != "" {
		p = strings.TrimPrefix(p, w.base.Path)
	}
	if m := permalinkPath.FindStringSubmatch(p); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		return id, "", ""
	}
	if m := pagePath.FindStringSubmatch(p); m != nil {
		b, err1 := url.PathUnescape(m[1])
		s, err2 := url.PathUnescape(m[2])
		if err1 == nil && err2 == nil {
			return 0, strings.ToLower(b), strings.ToLower(s)
		}
	}
	return 0, "", ""
}

// bookSlugOf is the slug of a page's book.
func (w *wiki) bookSlugOf(p *page) string {
	if b := w.bookByID[p.BookID]; b != nil {
		return b.Slug
	}
	return p.BookSlug
}

// pageText is a page's text as Markdown: its Markdown when it was written in the Markdown editor, else its HTML converted.
func pageText(p *page) string {
	if md := strings.TrimSpace(stripControl(p.Markdown)); md != "" {
		return md
	}
	return parseHTML(p.HTML).markdown()
}

func (w *wiki) build() *pluginsdk.DiscoveryResult {
	result := &pluginsdk.DiscoveryResult{NotRead: w.notRead}
	seenEdge := map[string]bool{}
	edge := func(from, to, kind string) {
		if from == "" || to == "" || from == to {
			return
		}
		key := from + "\x00" + to + "\x00" + kind
		if !seenEdge[key] {
			seenEdge[key] = true
			result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: from, Target: to, Type: kind})
		}
	}

	bookMRN := map[int64]string{}
	for _, b := range w.books {
		if !w.closedBooks[b.ID] {
			bookMRN[b.ID] = w.mrn(bookType, b.ID)
		}
	}
	for _, s := range w.shelves {
		mrn := w.mrn(shelfType, s.ID)
		link := w.shelfURL(s)
		metadata := w.common(s.owned, s.Tags, link)
		metadata["shelf_id"] = s.ID
		metadata["slug"] = s.Slug
		result.Assets = append(result.Assets, w.asset(shelfType, oneLine(s.Name), mrn, s.Description, link, metadata))
		for _, b := range s.Books {
			edge(mrn, bookMRN[b.ID], "CONTAINS")
		}
	}

	for _, b := range w.books {
		mrn := bookMRN[b.ID]
		if mrn == "" {
			continue
		}
		link := w.bookURL(b.Slug)
		metadata := w.common(b.owned, b.Tags, link)
		metadata["book_id"] = b.ID
		metadata["slug"] = b.Slug
		result.Assets = append(result.Assets, w.asset(bookType, oneLine(b.Name), mrn, b.Description, link, metadata))
	}

	chapterMRN := map[int64]string{}
	for _, b := range w.books {
		for _, item := range b.Contents {
			ch := w.chapters[item.ID]
			if item.Type != "chapter" || ch == nil {
				continue
			}
			mrn := w.mrn(chapterType, ch.ID)
			chapterMRN[ch.ID] = mrn
			link := w.chapterURL(b.Slug, ch.Slug)
			metadata := w.common(ch.owned, ch.Tags, link)
			metadata["chapter_id"] = ch.ID
			metadata["slug"] = ch.Slug
			if !w.closedBooks[b.ID] {
				metadata["book"] = oneLine(b.Name)
			}
			metadata["book_id"] = b.ID
			metadata["priority"] = ch.Priority
			result.Assets = append(result.Assets, w.asset(chapterType, oneLine(ch.Name), mrn, ch.Description, link, metadata))
			edge(bookMRN[b.ID], mrn, "CONTAINS")
		}
	}

	pageMRN := map[int64]string{}
	bySlug := map[string]int64{}
	for _, p := range w.pages {
		pageMRN[p.ID] = w.mrn(pageType, p.ID)
		if !p.Draft {
			bySlug[strings.ToLower(w.bookSlugOf(p))+"/"+strings.ToLower(p.Slug)] = p.ID
		}
	}
	for _, p := range w.pages {
		mrn := pageMRN[p.ID]
		bookSlug := w.bookSlugOf(p)
		link := w.pageURL(bookSlug, p)
		body := parseHTML(p.HTML)
		metadata := w.common(p.owned, p.Tags, link)
		metadata["page_id"] = p.ID
		metadata["slug"] = p.Slug
		metadata["book_id"] = p.BookID
		metadata["priority"] = p.Priority
		metadata["draft"] = p.Draft
		metadata["template"] = p.Template
		if b := w.bookByID[p.BookID]; b != nil && !w.closedBooks[b.ID] {
			metadata["book"] = oneLine(b.Name)
		}
		if ed := oneLine(p.Editor); ed != "" {
			metadata["editor"] = ed
		}
		parent := bookMRN[p.BookID]
		if ch := w.chapters[p.ChapterID]; p.ChapterID != 0 && ch != nil {
			metadata["chapter"] = oneLine(ch.Name)
			metadata["chapter_id"] = ch.ID
			parent = chapterMRN[ch.ID]
		}
		text, description, closed := pageText(p), body.firstParagraph(), ""
		switch {
		case w.config.IncludeLimited || text == "":
		case w.unknown[mrn]:
			closed = closedReason
		case p.Draft:
			closed = "It is a draft, which only its author sees. include_limited opens it."
		}
		if closed != "" {
			// The description is the start of the text.
			metadata["text_closed_reason"], description = closed, ""
		}
		result.Assets = append(result.Assets, w.asset(pageType, oneLine(p.Name), mrn, description, link, metadata))
		edge(parent, mrn, "CONTAINS")
		if w.config.IncludeLinks {
			for _, href := range body.links() {
				id, b, s := w.pageLink(href)
				if id == 0 && b != "" {
					id = bySlug[b+"/"+s]
				}
				edge(mrn, pageMRN[id], "REFERENCES")
			}
		}
		if w.config.IncludeContent {
			if text != "" {
				result.Documentation = append(result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(text, maxContentBytes), Source: provider})
				if closed == "" {
					result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openMark, Value: 1})
				}
			}
		}
	}
	return result
}

// common is the metadata every asset carries: tags, people by display name, times and link.
func (w *wiki) common(o owned, tags []tag, link string) map[string]any {
	metadata := map[string]any{"url": link}
	if t := tagStrings(tags); len(t) > 0 {
		metadata["tags"] = t
	}
	for key, name := range map[string]string{"owner": o.OwnedBy.Name, "created_by": o.CreatedBy.Name, "updated_by": o.UpdatedBy.Name} {
		if name != "" {
			metadata[key] = name
		}
	}
	for key, ts := range map[string]string{"created_at": o.CreatedAt, "updated_at": o.UpdatedAt} {
		if t := timestamp(ts); t != "" {
			metadata[key] = t
		}
	}
	return metadata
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
	if d := capText(oneLine(description), maxDescription); d != "" {
		asset.Description = &d
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "BookStack", Icon: "bookstack", URL: link}}
	}
	return asset
}
