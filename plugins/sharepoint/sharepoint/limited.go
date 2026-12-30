package sharepoint

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// errBlind is returned when Graph tells the account nothing about who may see a site's libraries.
var errBlind = errors.New("Microsoft Graph does not tell this account who may see the libraries of a site. Give the app registration Sites.FullControl.All or Sites.Selected with full control of the site, or connect as an owner of the site; or use an account that sees only what everyone may and turn on include_limited")

// permission is a grant on a drive item or a list, those inherited included.
type permission struct {
	Roles                 []string             `json:"roles"`
	Link                  *struct{}            `json:"link"`
	GrantedToV2           *sharePointIdentity  `json:"grantedToV2"`
	GrantedToIdentitiesV2 []sharePointIdentity `json:"grantedToIdentitiesV2"`
}

type sharePointIdentity struct {
	User            *identity `json:"user"`
	Group           *identity `json:"group"`
	SiteUser        *identity `json:"siteUser"`
	SiteGroup       *identity `json:"siteGroup"`
	SharePointGroup *identity `json:"sharePointGroup"`
}

// key names who a grant is for, or is empty for an application, which is nobody who reads the catalog.
func (i *sharePointIdentity) key() string {
	for _, k := range []struct {
		kind string
		id   *identity
	}{{"sharePointGroup", i.SharePointGroup}, {"siteGroup", i.SiteGroup}, {"group", i.Group}, {"user", i.User}, {"siteUser", i.SiteUser}} {
		if k.id != nil && k.id.ID != "" {
			return k.kind + ":" + strings.ToLower(k.id.ID)
		}
	}
	return ""
}

// grants is who may see something. It is told when an owner is among them: Graph gives an owner's app or account every grant, and others only those that apply to them.
type grants struct {
	who  map[string]bool
	told bool
}

// limits works out what only some of a site's people may see. Graph says who may see a library, folder or file but not whether a library keeps the site's permissions, so the libraries of a site are compared: what is open is seen by everyone who sees most of them.
type limits struct {
	c *client
	// whole has each library's items listed at once, for a run, which looks at all of them. Otherwise each item asked for is one request.
	whole bool
	sites map[string]*siteLimits
	// drives holds the libraries by drive.
	drives map[string]*libraryLimits
	// unsure counts what is taken for limited because Graph did not tell.
	unsure int
}

type siteLimits struct {
	id string
	// voters are the site's libraries that Graph tells of.
	voters []grants
	// pages is the Site Pages library, at pagesPath, or nil when Graph shows none.
	pages     *libraryLimits
	pagesList string
	pagesPath string
}

type libraryLimits struct {
	drive   string
	site    *siteLimits
	grants  grants
	limited bool
	// personal is a OneDrive, which is its owner's alone.
	personal bool

	listed bool
	// own holds the items with permissions of their own. It is nil when Graph does not tell them apart.
	own     map[string]bool
	parents map[string]string
	paths   map[string]string
	answers map[string]bool
}

func newLimits(c *client, whole bool) *limits {
	return &limits{c: c, whole: whole, sites: map[string]*siteLimits{}, drives: map[string]*libraryLimits{}}
}

// refused reports whether Graph kept from the account what it was asked for.
func refused(err error) bool {
	s := statusOf(err)
	return s == http.StatusForbidden || s == http.StatusNotFound
}

func (l *limits) grants(ctx context.Context, path string) (grants, error) {
	g := grants{who: map[string]bool{}}
	perms, err := list[permission](ctx, l.c, path)
	if refused(err) {
		return g, nil
	}
	if err != nil {
		return g, fmt.Errorf("reading who may see a site's content: %w", err)
	}
	for _, p := range perms {
		// A link lets in only those who were given it.
		if p.Link != nil || len(p.Roles) == 0 {
			continue
		}
		to := p.GrantedToIdentitiesV2
		if p.GrantedToV2 != nil {
			to = append(to, *p.GrantedToV2)
		}
		for i := range to {
			k := to[i].key()
			if k == "" {
				continue
			}
			g.who[k] = true
			for _, r := range p.Roles {
				g.told = g.told || r == "owner"
			}
		}
	}
	return g, nil
}

// open reports whether everyone who sees most of the site's libraries is among the grants.
func (s *siteLimits) open(g grants) bool {
	n := 0
	for _, v := range s.voters {
		all := true
		for who := range v.who {
			all = all && g.who[who]
		}
		if all {
			n++
		}
	}
	return 2*n > len(s.voters)
}

func (l *limits) site(ctx context.Context, id string) (*siteLimits, error) {
	if s, ok := l.sites[id]; ok {
		return s, nil
	}
	s := &siteLimits{id: id}
	drives, err := list[drive](ctx, l.c, "/sites/"+id+"/drives")
	if err != nil && !refused(err) {
		return nil, fmt.Errorf("listing the libraries of site %s: %w", id, err)
	}
	if err := l.findPages(ctx, s); err != nil {
		return nil, err
	}
	var libraries []*libraryLimits
	add := func(drive string) error {
		g, err := l.grants(ctx, "/drives/"+drive+"/items/root/permissions")
		if err != nil {
			return err
		}
		libraries = append(libraries, &libraryLimits{drive: drive, site: s, grants: g, answers: map[string]bool{}})
		if g.told {
			s.voters = append(s.voters, g)
		}
		return nil
	}
	pages := s.pages
	for i := range drives {
		if !driveIDPattern.MatchString(drives[i].ID) {
			return nil, fmt.Errorf("Graph returned the drive id %q, which is not one", drives[i].ID)
		}
		if pages != nil && pages.drive == drives[i].ID {
			continue
		}
		if err := add(drives[i].ID); err != nil {
			return nil, err
		}
	}
	if pages != nil {
		if err := add(pages.drive); err != nil {
			return nil, err
		}
		s.pages = libraries[len(libraries)-1]
	}
	if len(s.voters) == 0 && (len(libraries) > 0 || err != nil) {
		return nil, errBlind
	}
	for _, lib := range libraries {
		lib.limited = !lib.grants.told || !s.open(lib.grants)
		l.drives[lib.drive] = lib
	}
	l.sites[id] = s
	return s, nil
}

// findPages looks for the library that holds the site's pages.
func (l *limits) findPages(ctx context.Context, s *siteLimits) error {
	lists, err := list[spList](ctx, l.c, "/sites/"+s.id+"/lists?$select=id,webUrl,system")
	if err != nil && !refused(err) {
		return fmt.Errorf("listing the lists of site %s: %w", s.id, err)
	}
	for _, li := range lists {
		u, err := url.Parse(li.WebURL)
		if err != nil || !strings.HasSuffix(strings.ToLower(u.Path), "/sitepages") || !uuidPattern.MatchString(li.ID) {
			continue
		}
		var drv drive
		if _, err := l.c.do(ctx, http.MethodGet, "/sites/"+s.id+"/lists/"+li.ID+"/drive", nil, &drv); err != nil {
			if refused(err) {
				return nil
			}
			return fmt.Errorf("reading the library of the pages of site %s: %w", s.id, err)
		}
		if driveIDPattern.MatchString(drv.ID) {
			s.pages, s.pagesList, s.pagesPath = &libraryLimits{drive: drv.ID}, li.ID, u.Path+"/"
		}
		return nil
	}
	return nil
}

// library finds what is known of a drive, whose site is looked up when it is not given.
func (l *limits) library(ctx context.Context, driveID, siteID string) (*libraryLimits, error) {
	if lib, ok := l.drives[driveID]; ok {
		return lib, nil
	}
	if siteID == "" {
		var drv struct {
			DriveType     string `json:"driveType"`
			SharepointIDs struct {
				SiteID  string `json:"siteId"`
				WebID   string `json:"webId"`
				SiteURL string `json:"siteUrl"`
			} `json:"sharepointIds"`
		}
		if _, err := l.c.do(ctx, http.MethodGet, "/drives/"+driveID+"?$select=id,driveType,sharepointIds", nil, &drv); err != nil && !refused(err) {
			return nil, fmt.Errorf("reading drive %s: %w", driveID, err)
		}
		if drv.DriveType != "documentLibrary" {
			lib := &libraryLimits{drive: driveID, personal: true, limited: true}
			l.drives[driveID] = lib
			return lib, nil
		}
		if u, err := url.Parse(drv.SharepointIDs.SiteURL); err == nil {
			siteID = strings.ToLower(u.Hostname()) + "," + drv.SharepointIDs.SiteID + "," + drv.SharepointIDs.WebID
		}
		if !siteIDPattern.MatchString(siteID) {
			return nil, fmt.Errorf("drive %s: %w", driveID, errBlind)
		}
	}
	s, err := l.site(ctx, siteID)
	if err != nil {
		return nil, err
	}
	if lib, ok := l.drives[driveID]; ok {
		return lib, nil
	}
	// The site does not list the library, so it has no say in what is open.
	g, err := l.grants(ctx, "/drives/"+driveID+"/items/root/permissions")
	if err != nil {
		return nil, err
	}
	lib := &libraryLimits{drive: driveID, site: s, grants: g, limited: !g.told || !s.open(g), answers: map[string]bool{}}
	l.drives[driveID] = lib
	return lib, nil
}

// item reports whether only some may see a folder or file: what holds for the nearest thing above it with permissions of its own, itself included.
func (l *limits) item(ctx context.Context, lib *libraryLimits, id string) (bool, error) {
	if lib.personal {
		return true, nil
	}
	if l.whole {
		if err := l.listItems(ctx, lib); err != nil {
			return true, err
		}
		for at, steps := id, 0; lib.own != nil && steps <= len(lib.parents); steps++ {
			if lib.own[at] {
				return l.ask(ctx, lib, at)
			}
			parent, known := lib.parents[at]
			if !known {
				break
			}
			if parent == "" {
				return lib.limited, nil
			}
			at = parent
		}
	}
	return l.ask(ctx, lib, id)
}

func (l *limits) ask(ctx context.Context, lib *libraryLimits, id string) (bool, error) {
	if limited, ok := lib.answers[id]; ok {
		return limited, nil
	}
	g, err := l.grants(ctx, "/drives/"+lib.drive+"/items/"+id+"/permissions")
	if err != nil {
		return true, err
	}
	if len(g.who) == 0 {
		l.unsure++
	}
	lib.answers[id] = !lib.site.open(g)
	return lib.answers[id], nil
}

// listItems reads which of a library's items have permissions of their own. Asked for the hierarchy, Graph marks those and always the root, so without a mark on the root it does not tell, and every item is asked for.
func (l *limits) listItems(ctx context.Context, lib *libraryLimits) error {
	if lib.listed {
		return nil
	}
	type listedItem struct {
		driveItem
		Root   *struct{} `json:"root"`
		Shared *struct{} `json:"shared"`
	}
	items, _, err := delta[listedItem](ctx, l.c, "/drives/"+lib.drive+"/root/delta?$select=id,name,parentReference,root,shared,deleted", map[string]string{"Prefer": "hierarchicalsharing"})
	if err != nil && !refused(err) {
		return fmt.Errorf("listing who may see the content of drive %s: %w", lib.drive, err)
	}
	lib.listed = true
	own, names, told := map[string]bool{}, map[string]string{}, false
	lib.parents, lib.paths = map[string]string{}, map[string]string{}
	// Graph may list an item more than once, and the last one holds.
	for i := range items {
		it := &items[i]
		own[it.ID], names[it.ID], lib.parents[it.ID] = it.Shared != nil, it.Name, it.ParentReference.ID
		if it.Root != nil {
			told = told || it.Shared != nil
			own[it.ID], names[it.ID], lib.parents[it.ID] = false, "", ""
		}
		if it.Deleted != nil {
			delete(own, it.ID)
			delete(lib.parents, it.ID)
		}
	}
	for id := range lib.parents {
		path, at := "", id
		for steps := 0; at != "" && steps <= len(lib.parents); steps++ {
			if names[at] != "" {
				path = "/" + names[at] + path
			}
			at = lib.parents[at]
		}
		lib.paths[strings.ToLower(strings.TrimPrefix(path, "/"))] = id
	}
	if told {
		lib.own = own
	}
	return nil
}

// page reports whether only some may see a site page, which is a file in the site's library of pages.
func (l *limits) page(ctx context.Context, siteID string, p *sitePage) (bool, error) {
	s, err := l.site(ctx, siteID)
	if err != nil {
		return true, err
	}
	u, err := url.Parse(p.WebURL)
	if err != nil || s.pages == nil || len(u.Path) <= len(s.pagesPath) || !strings.EqualFold(u.Path[:len(s.pagesPath)], s.pagesPath) {
		l.unsure++
		return true, nil
	}
	path := u.Path[len(s.pagesPath):]
	if l.whole {
		if err := l.listItems(ctx, s.pages); err != nil {
			return true, err
		}
		if id := s.pages.paths[strings.ToLower(path)]; id != "" {
			return l.item(ctx, s.pages, id)
		}
	}
	escaped, err := markdownPath(path)
	if err != nil {
		l.unsure++
		return true, nil
	}
	var file driveItem
	_, err = l.c.do(ctx, http.MethodGet, "/drives/"+s.pages.drive+"/root:/"+escaped, nil, &file)
	if refused(err) || err == nil && !itemIDPattern.MatchString(file.ID) {
		l.unsure++
		return true, nil
	}
	if err != nil {
		return true, fmt.Errorf("looking up who may see a page: %w", err)
	}
	return l.ask(ctx, s.pages, file.ID)
}

// listLimited reports whether only some may see a list.
func (l *limits) listLimited(ctx context.Context, siteID, listID string) (bool, error) {
	s, err := l.site(ctx, siteID)
	if err != nil {
		return true, err
	}
	if s.pages != nil && strings.EqualFold(s.pagesList, listID) {
		return s.pages.limited, nil
	}
	g, err := l.grants(ctx, "/sites/"+siteID+"/lists/"+listID+"/permissions")
	if err != nil {
		return true, err
	}
	if !g.told {
		l.unsure++
		return true, nil
	}
	return !s.open(g), nil
}

// file reports whether only some may see a file, for a tool or trigger, which knows its drive alone.
func (l *limits) file(ctx context.Context, driveID, id string) (bool, error) {
	lib, err := l.library(ctx, driveID, "")
	if err != nil {
		return true, err
	}
	return l.item(ctx, lib, id)
}
