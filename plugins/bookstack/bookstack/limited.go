package bookstack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// errBlind is returned when BookStack tells the token's user nothing about who may see its content.
var errBlind = errors.New(`BookStack does not tell the token's user who may see its content. Give the user's role the permission "Manage all book, chapter & page permissions", or use an account that sees only what everyone may and turn on include_limited`)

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
	told  bool

	rolesRead bool
	// readers holds the roles that may view all of each kind by default. It is nil when the token's user may not read roles.
	readers map[string][]int64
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

// limited reports whether only some may see the first of the items, each of which sits in the next. What BookStack does not tell counts as limited.
func (l *limits) limited(ctx context.Context, items []item) (bool, error) {
	if err := l.readRoles(ctx); err != nil {
		return true, err
	}
	roles := map[int64]bool{}
	var fallback *bool
	for _, i := range items {
		p, err := l.read(ctx, i)
		if err != nil {
			return true, err
		}
		if p.refused {
			return true, nil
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
		// A role that is let in on an inheriting item may be one that sees nothing by default, and then others don't see the item either.
		if fallback == nil {
			return len(roles) > 0, nil
		}
		for _, view := range roles {
			if !view {
				return true, nil
			}
		}
		return !*fallback, nil
	}
	readers := l.readers[items[0].kind]
	if len(readers) == 0 {
		return fallback == nil || !*fallback, nil
	}
	for _, id := range readers {
		view, set := roles[id]
		if !set {
			view = fallback == nil || *fallback
		}
		if !view {
			return true, nil
		}
	}
	return false, nil
}

// hidden is limited for a tool or trigger. It fails where BookStack tells nothing at all, as answering that nothing is there would be wrong.
func (w *wiki) hidden(ctx context.Context, items []item) (bool, error) {
	if w.config.IncludeLimited {
		return false, nil
	}
	limited, err := w.limits.limited(ctx, items)
	if err == nil && limited && w.limits.blind() {
		return true, errBlind
	}
	return limited, err
}

func (l *limits) read(ctx context.Context, i item) (*contentPermissions, error) {
	if p, ok := l.items[i]; ok {
		return p, nil
	}
	p := &contentPermissions{}
	err := l.c.get(ctx, "/api/content-permissions/"+i.kind+"/"+strconv.FormatInt(i.id, 10), nil, p)
	switch s := statusOf(err); {
	case err == nil:
		l.told = true
	case s == http.StatusForbidden || s == http.StatusNotFound:
		p = &contentPermissions{refused: true}
	default:
		return nil, fmt.Errorf("reading who may see %s %d: %w", i.kind, i.id, err)
	}
	l.items[i] = p
	return p, nil
}

// blind says that everything asked so far was refused.
func (l *limits) blind() bool { return len(l.items) > 0 && !l.told }

// readRoles learns which roles see content by default. Visitors who are not signed in don't count, nor do admins, who see everything.
func (l *limits) readRoles(ctx context.Context) error {
	if l.rolesRead {
		return nil
	}
	type role struct {
		ID          int64    `json:"id"`
		SystemName  string   `json:"system_name"`
		Permissions []string `json:"permissions"`
	}
	var listed []role
	readers := map[string][]int64{}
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
		l.readers = readers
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
