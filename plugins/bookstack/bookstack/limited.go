package bookstack

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The kinds of content BookStack keeps permissions for, as its API and its roles name them.
const (
	kindBookshelf   = "bookshelf"
	kindBook        = "book"
	kindChapter     = "chapter"
	kindContentPage = "page"
)

// closedReason says what opens a text of which BookStack does not say that everybody may see it.
const closedReason = `BookStack does not say that every role may see it. Let every role view it, give the role of the token's user the permissions "Manage all book, chapter & page permissions" and "Manage roles & role permissions", or use an account that sees only what everyone may and turn on include_limited.`

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// sight is who may see something.
type sight int

const (
	// unknown is what BookStack does not tell. It is catalogued with its text closed.
	unknown sight = iota
	// some is what most of the wiki's people may see, as far as BookStack tells, and open what every one of its roles may.
	some
	open
	limited
)

type item struct {
	kind string
	id   int64
}

// contentPermissions is the answer of /api/content-permissions: what is set on the item itself, never what it inherits.
type contentPermissions struct {
	Roles []struct {
		RoleID int64 `json:"role_id"`
		View   bool  `json:"view"`
	} `json:"role_permissions"`
	Fallback struct {
		Inheriting bool `json:"inheriting"`
		View       bool `json:"view"`
	} `json:"fallback_permissions"`
	// refused says that BookStack did not tell.
	refused bool
}

// limits works out what only some of the wiki's people may see, the way BookStack does: for each role the nearest permission set on an item or what holds it counts, up to the first item that does not inherit, and below that the role's own right to view.
type limits struct {
	c     *client
	items map[item]*contentPermissions

	ownRead bool
	// own holds the items with permissions of their own. It is nil when BookStack does not tell which those are.
	own map[item]bool

	rolesRead bool
	// readers holds the roles that may view all of each kind by default. It is nil when the token's user may not read roles.
	readers map[string][]int64
	// users holds how many people are in each role that readers was made from.
	users map[int64]int64
}

func newLimits(c *client) *limits { return &limits{c: c, items: map[item]*contentPermissions{}} }

func bookItems(book int64) []item { return []item{{kindBook, book}} }

func chapterItems(chapter, book int64) []item {
	return []item{{kindChapter, chapter}, {kindBook, book}}
}

func pageItems(page, chapter, book int64) []item {
	out := []item{{kindContentPage, page}}
	if chapter != 0 {
		out = append(out, item{kindChapter, chapter})
	}
	return append(out, item{kindBook, book})
}

// of tells who may see the first of the items, each of which sits in the next.
func (l *limits) of(ctx context.Context, items []item) (sight, error) {
	if err := l.readOwn(ctx); err != nil || l.own == nil {
		return unknown, err
	}
	if err := l.readRoles(ctx); err != nil {
		return unknown, err
	}
	roles := map[int64]bool{}
	var fallback *bool
	for _, i := range items {
		if !l.own[i] {
			continue
		}
		p, err := l.read(ctx, i)
		if err != nil || p.refused {
			return unknown, err
		}
		for _, r := range p.Roles {
			if _, nearer := roles[r.RoleID]; !nearer {
				roles[r.RoleID] = r.View
			}
		}
		if !p.Fallback.Inheriting {
			fallback = &p.Fallback.View
			break
		}
	}
	if l.readers == nil {
		for _, view := range roles {
			if !view {
				return limited, nil
			}
		}
		switch {
		case fallback != nil && !*fallback:
			return limited, nil
		case fallback == nil && len(roles) > 0:
			// The role let in may be one that sees nothing by default, and then others don't see the item either.
			return unknown, nil
		case fallback != nil:
			return open, nil
		}
		return some, nil
	}
	readers := l.readers[items[0].kind]
	if len(readers) == 0 && (fallback == nil || !*fallback) {
		return limited, nil
	}
	sees := func(role int64) bool {
		if view, set := roles[role]; set {
			return view
		}
		if fallback != nil {
			return *fallback
		}
		return slices.Contains(readers, role)
	}
	for _, id := range readers {
		if !sees(id) {
			return limited, nil
		}
	}
	// The role of the token's user may be the only one that sees a wiki by default, so a role left out must not hold more people than all that see the item together.
	all, any := true, false
	var see, left int64
	for id, users := range l.users {
		if sees(id) {
			see, any = see+users, true
		} else {
			left, all = max(left, users), all && users == 0
		}
	}
	switch {
	case left > see:
		return limited, nil
	case all && any:
		return open, nil
	}
	return some, nil
}

// hidden is what a tool or trigger asks before it touches something. What BookStack does not tell stays open to them.
func (w *wiki) hidden(ctx context.Context, items []item) (bool, error) {
	if w.config.IncludeLimited {
		return false, nil
	}
	s, err := w.limits.of(ctx, items)
	return s == limited, err
}

// readOwn learns which items have permissions of their own, which BookStack's search tells anyone who sees them.
func (l *limits) readOwn(ctx context.Context) error {
	if l.ownRead {
		return nil
	}
	own := map[item]bool{}
	for page, seen := 1, 0; ; page++ {
		var found struct {
			Data []struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"data"`
			Total int `json:"total"`
		}
		err := l.c.get(ctx, "/api/search", url.Values{"query": {"{is_restricted}"}, "count": {strconv.Itoa(searchPageSize)}, "page": {strconv.Itoa(page)}}, &found)
		if s := statusOf(err); s == http.StatusForbidden || s == http.StatusNotFound {
			l.ownRead = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("searching for content with permissions of its own: %w", err)
		}
		for _, i := range found.Data {
			own[item{i.Type, i.ID}] = true
		}
		if seen += len(found.Data); len(found.Data) > 0 && seen < found.Total {
			continue
		}
		// Content that changed between two pages of the search can move past it.
		if len(own) >= found.Total {
			l.own = own
		}
		l.ownRead = true
		return nil
	}
}

func (l *limits) read(ctx context.Context, i item) (*contentPermissions, error) {
	if p, ok := l.items[i]; ok {
		return p, nil
	}
	p := &contentPermissions{}
	err := l.c.get(ctx, "/api/content-permissions/"+i.kind+"/"+strconv.FormatInt(i.id, 10), nil, p)
	switch s := statusOf(err); {
	case err == nil:
	case s == http.StatusForbidden || s == http.StatusNotFound:
		p = &contentPermissions{refused: true}
	default:
		return nil, fmt.Errorf("reading who may see %s %d: %w", i.kind, i.id, err)
	}
	l.items[i] = p
	return p, nil
}

// readRoles learns which roles see content by default. Visitors who are not signed in don't count, nor do admins, who see everything.
func (l *limits) readRoles(ctx context.Context) error {
	if l.rolesRead {
		return nil
	}
	type role struct {
		ID          int64    `json:"id"`
		SystemName  string   `json:"system_name"`
		Users       int64    `json:"users_count"`
		Permissions []string `json:"permissions"`
	}
	var listed []role
	readers, users := map[string][]int64{}, map[int64]int64{}
	err := list(ctx, l.c, "/api/roles", nil, func(items []role) error {
		listed = append(listed, items...)
		return nil
	})
	for _, r := range listed {
		if err != nil {
			break
		}
		if r.SystemName == "admin" || r.SystemName == "public" {
			continue
		}
		var full role
		if err = l.c.get(ctx, "/api/roles/"+strconv.FormatInt(r.ID, 10), nil, &full); err != nil {
			break
		}
		users[r.ID] = r.Users
		for _, p := range full.Permissions {
			for _, kind := range []string{kindBookshelf, kindBook, kindChapter, kindContentPage} {
				if p == kind+"-view-all" {
					readers[kind] = append(readers[kind], r.ID)
				}
			}
		}
	}
	switch s := statusOf(err); {
	case err == nil:
		l.readers, l.users = readers, users
	case s != http.StatusForbidden && s != http.StatusNotFound:
		return fmt.Errorf("reading the roles: %w", err)
	}
	l.rolesRead = true
	return nil
}

// leftOut is an asset the run leaves out because only some may see it.
type leftOut struct{ mrn, assetType string }

// letGo names the assets left out when part of the wiki was not read or nothing else, or nothing else of their type, is sent. Marmot then keeps what it does not find, since it may be in that part, unless the run names it: an attach-only asset that no other source describes is withdrawn. It carries the MRN alone.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, left []leftOut) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	all := len(result.NotRead) > 0 || len(result.Assets) == 0
	types := map[string]bool{}
	for _, a := range result.Assets {
		types[a.Type] = true
	}
	for _, l := range left {
		if all || !types[l.assetType] {
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &l.mrn, Type: l.assetType, Providers: []string{provider}, AttachOnly: true})
		}
	}
}
