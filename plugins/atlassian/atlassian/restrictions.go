package atlassian

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
)

// access is who may view a piece of Confluence content, ordered so that the narrower of two is the larger.
type access int

const (
	accessOpen access = iota
	// accessUnread is content whose restrictions could not be read this time, such as in an outage.
	accessUnread
	// accessLimited is content only some of the space's people may view, or for which Confluence gives no answer the plugin knows.
	accessLimited
)

const (
	restrictionReaders = 8
	// maxRestrictionFailures is how many failures in a row stop the asking in an outage, since every page is a request of its own.
	maxRestrictionFailures = 5
)

// contentPaths are the kinds of content in a space that can carry restrictions, by the name a parentType has. A blog post is never a parent, but the page search finds them.
var contentPaths = map[string]string{"page": "pages", "folder": "folders", "whiteboard": "whiteboards", "database": "databases", "blogpost": "blogposts"}

// restrictionScopes are the scopes that reading each kind of content, and who may view it, needs.
var restrictionScopes = map[string]string{"page": "read:page:confluence", "blogpost": "read:page:confluence", "folder": "read:folder:confluence", "whiteboard": "read:whiteboard:confluence", "database": "read:database:confluence"}

// treeNode is a piece of content and what it sits under.
type treeNode struct{ kind, id, parentKind, parentID string }

// noSuchFolder has an ID no folder has: with the scope for folders Confluence finds nothing there, and without it refuses.
var noSuchFolder = treeNode{kind: "folder", id: "0"}

func (n treeNode) path() string {
	return "/wiki/api/v2/" + contentPaths[n.kind] + "/" + url.PathEscape(n.id)
}

// restrictions works out who may view a space's pages. A restriction on viewing also holds for everything below it, while Confluence tells only of one set on the content itself, so each page is asked for and its parents are followed up to the space.
type restrictions struct {
	client *client
	// readers is how many requests run at once, and maxReads, unless it is zero, how many are made in all.
	readers, maxReads int
	nodes             map[string]treeNode
	// direct holds what is set on the content itself, whole what holds with its parents.
	direct, whole map[string]access

	mu       sync.Mutex
	failures int
	warned   bool
	reads    int
	// refusals counts what the login was not allowed to read, until something could be told.
	refusals int
	// told says whether who may view something could be read, and stopped whether the asking ended early.
	told, stopped bool
	// refused holds the scopes that reading what the login was not allowed to needs.
	refused map[string]bool
}

func newRestrictions(c *client) *restrictions {
	return &restrictions{client: c, readers: restrictionReaders, refused: map[string]bool{}, nodes: map[string]treeNode{}, direct: map[string]access{}, whole: map[string]access{}}
}

// ofPages gives each page's access by its ID.
func (r *restrictions) ofPages(ctx context.Context, pages []confluencePage) (map[string]access, error) {
	nodes := make([]treeNode, len(pages))
	for i, p := range pages {
		nodes[i] = pageNode(p)
		r.nodes[p.ID] = nodes[i]
	}
	r.readAllDirect(ctx, nodes)
	out := map[string]access{}
	for _, p := range pages {
		out[p.ID] = r.of(ctx, r.nodes[p.ID])
	}
	return out, ctx.Err()
}

func pageNode(p confluencePage) treeNode {
	return treeNode{kind: "page", id: p.ID, parentKind: p.ParentType, parentID: p.ParentID}
}

// each runs f for every number below n, a few at a time.
func (r *restrictions) each(n int, f func(int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, r.readers)
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			f(i)
		}()
	}
	wg.Wait()
}

func (r *restrictions) readAllDirect(ctx context.Context, nodes []treeNode) {
	found := make([]access, len(nodes))
	r.each(len(nodes), func(i int) { found[i] = r.readDirect(ctx, nodes[i]) })
	for i, n := range nodes {
		r.direct[n.id] = found[i]
	}
}

// ofHits gives the access of the content a search found by its ID. It goes up the tree a level at a time, so that the pages of a level are one request and what is set on them is asked for a few at a time.
func (r *restrictions) ofHits(ctx context.Context, hits []contentRef) map[string]access {
	level := hits
	for len(level) > 0 {
		var pages []string
		var others []contentRef
		wanted := map[string]bool{}
		for _, c := range level {
			_, known := r.nodes[c.ID]
			_, decided := r.whole[c.ID]
			switch {
			case known || decided || wanted[c.ID]:
				continue
			case c.Type == "page":
				pages = append(pages, c.ID)
			default:
				others = append(others, c)
			}
			wanted[c.ID] = true
		}
		var found []treeNode
		if len(pages) > 0 {
			listed, a := r.listPages(ctx, pages)
			for _, id := range pages {
				if n, ok := listed[id]; ok {
					found = append(found, n)
				} else {
					r.whole[id] = a
				}
			}
		}
		nodes, answers := make([]treeNode, len(others)), make([]access, len(others))
		r.each(len(others), func(i int) { nodes[i], answers[i] = r.readNode(ctx, others[i].Type, others[i].ID) })
		for i, n := range nodes {
			if answers[i] == accessOpen {
				found = append(found, n)
			} else {
				r.whole[n.id] = answers[i]
			}
		}
		for _, n := range found {
			r.nodes[n.id] = n
		}
		r.readAllDirect(ctx, found)
		level = level[:0:0]
		for _, n := range found {
			if r.direct[n.id] == accessOpen && n.parentID != "" {
				level = append(level, contentRef{ID: n.parentID, Type: n.parentKind})
			}
		}
	}
	out := map[string]access{}
	for _, h := range hits {
		if a, ok := r.whole[h.ID]; ok {
			out[h.ID] = a
		} else {
			out[h.ID] = r.of(ctx, r.nodes[h.ID])
		}
	}
	return out
}

// listPages reads pages by their IDs in one request. The access is that of a page the answer leaves out.
func (r *restrictions) listPages(ctx context.Context, ids []string) (map[string]treeNode, access) {
	var listed cursorPage[confluencePage]
	if a := r.ask(ctx, "page", "/wiki/api/v2/pages", url.Values{"id": {strings.Join(ids, ",")}, "limit": {strconv.Itoa(pagePageSize)}}, &listed); a != accessOpen {
		return nil, a
	}
	out := map[string]treeNode{}
	for _, p := range listed.Results {
		out[p.ID] = pageNode(p)
	}
	return out, accessLimited
}

// ofContent gives the access of one piece of content that has not been listed.
func (r *restrictions) ofContent(ctx context.Context, kind, id string) access {
	n, a := r.parentOf(ctx, treeNode{parentKind: kind, parentID: id})
	if a != accessOpen {
		return a
	}
	return r.of(ctx, n)
}

// of is the narrower of a node's own access and its parent's.
func (r *restrictions) of(ctx context.Context, n treeNode) access {
	if a, ok := r.whole[n.id]; ok {
		return a
	}
	// Content that sits under itself has no way up to the space.
	r.whole[n.id] = accessLimited
	a, ok := r.direct[n.id]
	if !ok {
		a = r.readDirect(ctx, n)
	}
	if a != accessLimited && n.parentID != "" {
		parent, up := r.parentOf(ctx, n)
		if up == accessOpen {
			up = r.of(ctx, parent)
		}
		a = max(a, up)
	}
	r.whole[n.id] = a
	return a
}

// parentOf finds what a node sits under. A folder, or a page past the limit, is not in the listing of pages and is read by itself.
func (r *restrictions) parentOf(ctx context.Context, n treeNode) (treeNode, access) {
	if p, ok := r.nodes[n.parentID]; ok {
		return p, accessOpen
	}
	if a, ok := r.whole[n.parentID]; ok {
		return treeNode{}, a
	}
	p, a := r.readNode(ctx, n.parentKind, n.parentID)
	if a == accessOpen {
		r.nodes[p.id] = p
	}
	return p, a
}

// readNode reads what a piece of content sits under.
func (r *restrictions) readNode(ctx context.Context, kind, id string) (treeNode, access) {
	n := treeNode{kind: kind, id: id}
	var content struct {
		ParentID   string `json:"parentId"`
		ParentType string `json:"parentType"`
	}
	a := r.ask(ctx, kind, n.path(), nil, &content)
	n.parentKind, n.parentID = content.ParentType, content.ParentID
	return n, a
}

func (r *restrictions) readDirect(ctx context.Context, n treeNode) access {
	var restriction struct {
		State string `json:"state"`
	}
	if a := r.ask(ctx, n.kind, n.path()+"/restriction-state", nil, &restriction); a != accessOpen {
		return a
	}
	r.mu.Lock()
	r.told = true
	r.mu.Unlock()
	if restriction.State == "OPEN" || restriction.State == "EDIT_RESTRICTED" {
		return accessOpen
	}
	return accessLimited
}

// ask reads something about content of a kind, and gives accessOpen when it could.
func (r *restrictions) ask(ctx context.Context, kind, path string, q url.Values, out any) access {
	if contentPaths[kind] == "" {
		return accessLimited
	}
	r.mu.Lock()
	r.reads++
	if ctx.Err() != nil || r.maxReads > 0 && r.reads > r.maxReads {
		r.stopped = true
	}
	give := r.stopped || r.failures >= maxRestrictionFailures
	// Where a search is told nothing but refusals, the login lacks a scope and more asking would not help.
	lacking := r.maxReads > 0 && !r.told && r.refusals >= maxRestrictionFailures
	r.mu.Unlock()
	if give {
		return accessUnread
	}
	if lacking {
		return accessLimited
	}
	err := r.client.get(ctx, r.client.confluence, path, q, out)
	if err == nil {
		r.mu.Lock()
		r.failures = 0
		r.mu.Unlock()
		return accessOpen
	}
	answer, refused := accessUnread, false
	switch statusOf(err) {
	case http.StatusNotFound:
		return accessLimited
	case http.StatusUnauthorized, http.StatusForbidden:
		// A login whose token ran out is refused too, but then it can't list the spaces any more either.
		if r.client.get(ctx, r.client.confluence, "/wiki/api/v2/spaces", url.Values{"limit": {"1"}, "status": {"current"}}, nil) == nil {
			answer = accessLimited
		}
		refused = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if refused && ctx.Err() == nil {
		r.refusals++
		r.refused[restrictionScopes[kind]] = true
		if answer == accessUnread {
			r.refused["read:space:confluence"] = true
		}
	}
	switch {
	case ctx.Err() != nil:
		r.stopped = true
	case answer == accessUnread:
		r.failures++
	}
	if !r.warned {
		r.warned = true
		log.Warn().Err(err).Msg("Could not read who can view some Confluence content, so its pages are left out")
	}
	return answer
}
