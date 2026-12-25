package atlassian

import (
	"context"
	"net/http"
	"net/url"
	"sync"

	pluginsdk "github.com/marmotdata/plugin-sdk"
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
	// maxRestrictionFailures stops asking in an outage, since every page is a request of its own.
	maxRestrictionFailures = 5
)

// contentPaths are the kinds of content in a space's tree that can carry restrictions, by the name a parentType has.
var contentPaths = map[string]string{"page": "pages", "folder": "folders", "whiteboard": "whiteboards", "database": "databases"}

// treeNode is a piece of content and what it sits under.
type treeNode struct{ kind, id, parentKind, parentID string }

func (n treeNode) path() string {
	return "/wiki/api/v2/" + contentPaths[n.kind] + "/" + url.PathEscape(n.id)
}

// restrictions works out who may view a space's pages. A restriction on viewing also holds for everything below it, while Confluence tells only of one set on the content itself, so each page is asked for and its parents are followed up to the space.
type restrictions struct {
	client *client
	nodes  map[string]treeNode
	// direct holds what is set on the content itself, whole what holds with its parents.
	direct, whole map[string]access

	mu sync.Mutex
	// refused holds the kinds the login may not ask about.
	refused  map[string]bool
	failures int
}

func newRestrictions(c *client) *restrictions {
	return &restrictions{client: c, nodes: map[string]treeNode{}, direct: map[string]access{}, whole: map[string]access{}, refused: map[string]bool{}}
}

// ofPages gives each page's access by its ID.
func (r *restrictions) ofPages(ctx context.Context, pages []confluencePage) (map[string]access, error) {
	found := make([]access, len(pages))
	var wg sync.WaitGroup
	slots := make(chan struct{}, restrictionReaders)
	for i, p := range pages {
		n := treeNode{kind: "page", id: p.ID, parentKind: p.ParentType, parentID: p.ParentID}
		r.nodes[p.ID] = n
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			found[i] = r.readDirect(ctx, n)
		}()
	}
	wg.Wait()
	out := map[string]access{}
	for i, p := range pages {
		r.direct[p.ID] = found[i]
	}
	for _, p := range pages {
		out[p.ID] = r.of(ctx, r.nodes[p.ID])
	}
	return out, ctx.Err()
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
	p := treeNode{kind: n.parentKind, id: n.parentID}
	var content struct {
		ParentID   string `json:"parentId"`
		ParentType string `json:"parentType"`
	}
	if a := r.read(ctx, p, "", &content); a != accessOpen {
		return p, a
	}
	p.parentKind, p.parentID = content.ParentType, content.ParentID
	r.nodes[p.id] = p
	return p, accessOpen
}

func (r *restrictions) readDirect(ctx context.Context, n treeNode) access {
	var restriction struct {
		State string `json:"state"`
	}
	if a := r.read(ctx, n, "/restriction-state", &restriction); a != accessOpen {
		return a
	}
	if restriction.State == "OPEN" || restriction.State == "EDIT_RESTRICTED" {
		return accessOpen
	}
	return accessLimited
}

// read reads something about a node, and gives accessOpen when it could.
func (r *restrictions) read(ctx context.Context, n treeNode, suffix string, out any) access {
	r.mu.Lock()
	refused, failures := r.refused[n.kind], r.failures
	r.mu.Unlock()
	switch {
	case refused || contentPaths[n.kind] == "":
		return accessLimited
	case failures >= maxRestrictionFailures:
		return accessUnread
	}
	err := r.client.get(ctx, r.client.confluence, n.path()+suffix, nil, out)
	if err == nil {
		return accessOpen
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch statusOf(err) {
	case http.StatusNotFound:
		return accessLimited
	case http.StatusUnauthorized, http.StatusForbidden:
		if !r.refused[n.kind] {
			r.refused[n.kind] = true
			log.Warn().Err(err).Str("kind", n.kind).Msg("The login may not read who can view this kind of Confluence content, so it is left out with the pages in it")
		}
		return accessLimited
	}
	r.failures++
	if r.failures == 1 {
		log.Warn().Err(err).Msg("Failed to read who can view some Confluence content")
	}
	return accessUnread
}

// leaveOut makes Marmot let go of an asset that sits in a part named as not read. Marmot keeps what the run does not send of such a part, and withdraws an attach-only asset that no other source describes. It carries the MRN alone.
func (b *builder) leaveOut(ctx context.Context, provider, assetType, mrn string) {
	if pluginsdk.AcceptsNotRead(ctx) && !b.seen[mrn] {
		b.seen[mrn] = true
		b.result.Assets = append(b.result.Assets, pluginsdk.Asset{MRN: &mrn, Type: assetType, Providers: []string{provider}, AttachOnly: true})
	}
}
