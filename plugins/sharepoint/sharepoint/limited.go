package sharepoint

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// closedReason says what opens a text of which Graph does not say that everybody may see it.
const closedReason = "Microsoft Graph does not say that everyone in the organization may see it. Share the site with the app registration through Sites.Selected, or use an account that sees only what everyone may and turn on include_limited."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// sight is who may see something.
type sight int

const (
	// unknown is what Graph does not tell. It is catalogued with its text closed.
	unknown sight = iota
	// most is something that everyone who sees most of a site sees, and everyone what everybody in the organization does.
	most
	everyone
	// fewer is what a page is that is shut to a group its library lets in.
	fewer
	limited
)

// untold reports whether Graph does not tell who may see something.
func (s sight) untold() bool { return s == unknown || s == fewer }

// permission is a grant on a drive item or a list, those inherited included.
type permission struct {
	Roles                 []string             `json:"roles"`
	Link                  *struct{}            `json:"link"`
	GrantedToV2           *sharePointIdentity  `json:"grantedToV2"`
	GrantedToIdentitiesV2 []sharePointIdentity `json:"grantedToIdentitiesV2"`
}

type sharePointIdentity struct {
	User     *identity `json:"user"`
	Group    *identity `json:"group"`
	SiteUser *struct {
		identity
		LoginName string `json:"loginName"`
	} `json:"siteUser"`
	SiteGroup       *identity `json:"siteGroup"`
	SharePointGroup *identity `json:"sharePointGroup"`
}

// everyone reports whether a grant is for one of SharePoint's own groups of everybody: Everyone, and Everyone except external users.
func (i *sharePointIdentity) everyone() bool {
	if i.SiteUser == nil {
		return false
	}
	login := strings.ToLower(i.SiteUser.LoginName)
	return login == "c:0(.s|true" || strings.HasPrefix(login, "c:0-.f|rolemanager|spo-grid-all-users/")
}

// key names who a grant is for, or is empty for an application, which is nobody who reads the catalog.
func (i *sharePointIdentity) key() string {
	siteUser := (*identity)(nil)
	if i.SiteUser != nil {
		siteUser = &i.SiteUser.identity
	}
	for _, k := range []struct {
		kind string
		id   *identity
	}{{"sharePointGroup", i.SharePointGroup}, {"siteGroup", i.SiteGroup}, {"group", i.Group}, {"user", i.User}, {"siteUser", siteUser}} {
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
	// everyone is set when everybody in the organization is among them.
	everyone bool
}

// limits works out what only some of a site's people may see. Graph says who may see a library, folder or file but not whether a library keeps the site's permissions, so the libraries of a site are compared: what the site's people may see is seen by everyone who sees most of them.
type limits struct {
	c *client
	// whole has each library's items listed at once, for a run, which looks at all of them. Otherwise each item asked for is one request.
	whole bool
	sites map[string]*siteLimits
	// drives holds the libraries by drive.
	drives map[string]*libraryLimits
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
	drive  string
	site   *siteLimits
	grants grants
	sight  sight
	// personal is a OneDrive, which is its owner's alone.
	personal bool

	listed bool
	// own holds the items with permissions of their own. It is nil when Graph does not tell them apart.
	own     map[string]bool
	parents map[string]string
	paths   map[string]string
	answers map[string]sight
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
			reads := slices.ContainsFunc(p.Roles, func(r string) bool { return r == "read" || r == "write" || r == "owner" })
			g.everyone = g.everyone || reads && to[i].everyone()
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

// sight tells from its grants who may see something of the site. Unless it is for everybody, those who see most of the site's libraries are looked for among them.
func (s *siteLimits) sight(g grants) sight {
	if g.everyone {
		return everyone
	}
	if len(s.voters) == 0 {
		return unknown
	}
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
	switch {
	case 2*n > len(s.voters):
		return most
	case g.told:
		return limited
	}
	return unknown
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
		libraries = append(libraries, &libraryLimits{drive: drive, site: s, grants: g, answers: map[string]sight{}})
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
	for _, lib := range libraries {
		lib.sight = s.sight(lib.grants)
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
			lib := &libraryLimits{drive: driveID, personal: true, sight: limited}
			l.drives[driveID] = lib
			return lib, nil
		}
		if u, err := url.Parse(drv.SharepointIDs.SiteURL); err == nil {
			siteID = strings.ToLower(u.Hostname()) + "," + drv.SharepointIDs.SiteID + "," + drv.SharepointIDs.WebID
		}
		if !siteIDPattern.MatchString(siteID) {
			lib := &libraryLimits{drive: driveID, site: &siteLimits{}, answers: map[string]sight{}}
			l.drives[driveID] = lib
			return lib, nil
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
	lib := &libraryLimits{drive: driveID, site: s, grants: g, sight: s.sight(g), answers: map[string]sight{}}
	l.drives[driveID] = lib
	return lib, nil
}

// item tells who may see a folder or file: what holds for the nearest thing above it with permissions of its own, itself included.
func (l *limits) item(ctx context.Context, lib *libraryLimits, id string) (sight, error) {
	if lib.personal {
		return limited, nil
	}
	if l.whole && len(lib.site.voters) > 0 {
		if err := l.listItems(ctx, lib); err != nil {
			return unknown, err
		}
		// Without the marks each item would take a request of its own, in every run.
		if lib.own == nil && lib.sight == limited {
			return limited, nil
		} else if lib.own == nil {
			return unknown, nil
		}
		for at, steps := id, 0; steps <= len(lib.parents); steps++ {
			if lib.own[at] {
				return l.ask(ctx, lib, at)
			}
			parent, known := lib.parents[at]
			if !known {
				break
			}
			if parent == "" {
				return lib.sight, nil
			}
			at = parent
		}
	}
	return l.ask(ctx, lib, id)
}

func (l *limits) ask(ctx context.Context, lib *libraryLimits, id string) (sight, error) {
	if known, ok := lib.answers[id]; ok {
		return known, nil
	}
	if len(lib.site.voters) == 0 {
		return unknown, nil
	}
	g, err := l.grants(ctx, "/drives/"+lib.drive+"/items/"+id+"/permissions")
	if err != nil {
		return unknown, err
	}
	seen := lib.site.sight(g)
	if seen == most && g.without(lib.grants) {
		// It is shut to a group that its library lets in. Where most libraries are for the same few, those few see it like most of the site.
		seen = fewer
	}
	lib.answers[id] = seen
	return seen, nil
}

// without reports whether a group in other is missing here. One person more or less says nothing.
func (g grants) without(other grants) bool {
	for who := range other.who {
		if !g.who[who] && !strings.HasPrefix(who, "user:") && !strings.HasPrefix(who, "siteUser:") {
			return true
		}
	}
	return false
}

// listItems reads which of a library's items have permissions of their own. Asked for the hierarchy, Graph marks those and always the root, so without a mark on the root it does not tell.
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

// page tells who may see a site page, which is a file in the site's library of pages.
func (l *limits) page(ctx context.Context, siteID string, p *sitePage) (sight, error) {
	s, err := l.site(ctx, siteID)
	if err != nil || len(s.voters) == 0 {
		return unknown, err
	}
	u, err := url.Parse(p.WebURL)
	if err != nil || s.pages == nil || len(u.Path) <= len(s.pagesPath) || !strings.EqualFold(u.Path[:len(s.pagesPath)], s.pagesPath) {
		return unknown, nil
	}
	path := u.Path[len(s.pagesPath):]
	if l.whole {
		if err := l.listItems(ctx, s.pages); err != nil {
			return unknown, err
		}
		if id := s.pages.paths[strings.ToLower(path)]; id != "" {
			return l.item(ctx, s.pages, id)
		}
	}
	escaped, err := markdownPath(path)
	if err != nil {
		return unknown, nil
	}
	var file driveItem
	_, err = l.c.do(ctx, http.MethodGet, "/drives/"+s.pages.drive+"/root:/"+escaped, nil, &file)
	if refused(err) || err == nil && !itemIDPattern.MatchString(file.ID) {
		return unknown, nil
	}
	if err != nil {
		return unknown, fmt.Errorf("looking up who may see a page: %w", err)
	}
	return l.ask(ctx, s.pages, file.ID)
}

// list tells who may see a list.
func (l *limits) list(ctx context.Context, siteID, listID string) (sight, error) {
	s, err := l.site(ctx, siteID)
	if err != nil || len(s.voters) == 0 {
		return unknown, err
	}
	if s.pages != nil && strings.EqualFold(s.pagesList, listID) {
		return s.pages.sight, nil
	}
	g, err := l.grants(ctx, "/sites/"+siteID+"/lists/"+listID+"/permissions")
	if err != nil {
		return unknown, err
	}
	return s.sight(g), nil
}

// file tells who may see a file, for a tool or trigger, which knows its drive alone.
func (l *limits) file(ctx context.Context, driveID, id string) (sight, error) {
	lib, err := l.library(ctx, driveID, "")
	if err != nil {
		return unknown, err
	}
	return l.item(ctx, lib, id)
}
