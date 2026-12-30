package gitbook

import (
	"encoding/json"
	"slices"

	"github.com/rs/zerolog/log"
)

// inheritLevel is the default level of content that takes its members' access from what holds it.
const inheritLevel = "inherit"

// memberLevels are the roles GitBook can give every member of the organization in a piece of content.
var memberLevels = []string{"admin", "create", "edit", "review", "comment", "read"}

// defaultLevel is what members of the organization may do in a piece of content by default. GitBook sends null for a member without a role, which is what its settings call "No access".
type defaultLevel struct {
	value string
	null  bool
	// sent is false when GitBook left the field out.
	sent bool
}

func (l *defaultLevel) UnmarshalJSON(raw []byte) error {
	*l = defaultLevel{null: string(raw) == "null", sent: true}
	if !l.null && json.Unmarshal(raw, &l.value) != nil {
		l.value = ""
	}
	return nil
}

// told reports whether GitBook named a level the plugin knows.
func (l defaultLevel) told() bool {
	return l.value == inheritLevel || slices.Contains(memberLevels, l.value)
}

// leaveOutRestricted drops the collections, spaces and sites that not every member of their organization may open, with what is below them. A space the config names stays.
func (r *reader) leaveOutRestricted() {
	r.open, r.openPages = map[string]bool{}, map[string]bool{}
	if r.config.IncludeLimited {
		return
	}
	left := 0
	var untold []string
	for _, o := range r.orgs {
		n, told := r.leaveOutOf(o.ID, o.DefaultRole)
		if told {
			left += n
		} else if n > 0 {
			untold = append(untold, o.ID)
		}
	}
	if left > 0 {
		log.Warn().Int("left_out", left).Msg("Left out the collections, spaces and sites that not every member of the organization may open; to catalog one of them, list it in spaces with every other space you want")
	}
	if len(untold) > 0 {
		log.Warn().Strs("organizations", untold).Msg("GitBook names no default access for any collection or space of these organizations, so none is left out; use a token that sees only what everyone may")
	}
}

// leaveOutOf drops what is restricted in one organization and returns how much that is, or drops nothing when GitBook told no level in it. What inherits all the way up stays, as GitBook sends null for an organization in which only people who join by themselves are guests too.
func (r *reader) leaveOutOf(orgID string, orgRole defaultLevel) (int, bool) {
	inOrg := func(id string) bool { return id == orgID }
	told := slices.ContainsFunc(r.collections, func(c collection) bool { return inOrg(c.Organization) && c.DefaultLevel.told() }) ||
		slices.ContainsFunc(r.spaces, func(s space) bool { return inOrg(s.Organization) && s.DefaultLevel.told() })

	collections := map[string]collection{}
	for _, c := range r.collections {
		collections[c.ID] = c
	}
	// fromOrg is set once something takes its access from the organization.
	fromOrg := false
	var collectionClosed func(id string, depth int) bool
	collectionClosed = func(id string, depth int) bool {
		c, ok := collections[id]
		if !ok || depth > 100 || !c.DefaultLevel.told() {
			return true
		}
		if c.DefaultLevel.value != inheritLevel {
			return false
		}
		if c.Parent == "" {
			fromOrg = true
			return false
		}
		return collectionClosed(c.Parent, depth+1)
	}
	// A list of sites leaves the level out for a member who may only see some spaces, so such a site closes nothing. Anyone can read a public one, whatever members may do in it.
	siteClosed := func(s catalogSite) bool {
		return s.site.DefaultLevel.sent && !s.site.DefaultLevel.told() && (!s.site.Published || s.site.Visibility != "public")
	}
	inClosedSite, inOpenSite := map[string]bool{}, map[string]bool{}
	unsaid := 0
	unsaidSite := map[string]bool{}
	for _, s := range r.sites {
		if !inOrg(s.org) {
			continue
		}
		level := s.site.DefaultLevel
		if !level.sent {
			unsaid++
		}
		fromOrg = fromOrg || level.value == inheritLevel && (!s.site.Published || s.site.Visibility != "public")
		for _, id := range s.spaces {
			unsaidSite[id] = unsaidSite[id] || !level.sent
			inClosedSite[id] = inClosedSite[id] || siteClosed(s)
			inOpenSite[id] = inOpenSite[id] || slices.Contains(memberLevels, level.value)
		}
	}
	if unsaid > 0 {
		log.Warn().Str("organization", orgID).Int("sites", unsaid).Msg("GitBook names no default access for some sites, so a space that one of them closes is not left out")
	}
	// GitBook takes the first of these that says something: the space, its site, its collection and the organization.
	spaceClosed := func(s space) bool {
		switch {
		case slices.Contains(r.config.Spaces, s.ID), s.Visibility == "public":
			return false
		case !s.DefaultLevel.told():
			return true
		case s.DefaultLevel.value != inheritLevel:
			return false
		}
		if inClosedSite[s.ID] || inOpenSite[s.ID] {
			return inClosedSite[s.ID]
		}
		if s.Parent == "" {
			fromOrg = true
			return false
		}
		return collectionClosed(s.Parent, 0)
	}
	orgOpen := slices.Contains(memberLevels, orgRole.value)
	// everyMember reports whether GitBook names a level for every member in what holds a space, all the way up.
	everyMember := func(s space) bool {
		if s.Visibility == "public" || slices.Contains(memberLevels, s.DefaultLevel.value) {
			return true
		}
		if s.DefaultLevel.value != inheritLevel || inClosedSite[s.ID] || unsaidSite[s.ID] || r.sitesUnsaid[orgID] {
			return false
		}
		if inOpenSite[s.ID] {
			return true
		}
		parent := s.Parent
		for range 100 {
			if parent == "" {
				return orgOpen
			}
			c, ok := collections[parent]
			if !ok || c.DefaultLevel.value != inheritLevel {
				return ok && slices.Contains(memberLevels, c.DefaultLevel.value)
			}
			parent = c.Parent
		}
		return false
	}
	for _, s := range r.spaces {
		if inOrg(s.Organization) && (slices.Contains(r.config.Spaces, s.ID) || everyMember(s)) {
			r.open[s.ID] = true
		}
	}
	// An empty list of collections doesn't tell which are closed.
	noCollections := !slices.ContainsFunc(r.collections, func(c collection) bool { return inOrg(c.Organization) })
	unplaced := func(s space) bool {
		return noCollections && s.Parent != "" && s.DefaultLevel.value == inheritLevel && !inClosedSite[s.ID] && !inOpenSite[s.ID]
	}

	closedCollections := map[string]bool{}
	for _, c := range r.collections {
		closedCollections[c.ID] = inOrg(c.Organization) && collectionClosed(c.ID, 0)
	}
	var spaces []space
	for _, s := range r.spaces {
		if !inOrg(s.Organization) || !spaceClosed(s) {
			spaces = append(spaces, s)
		}
	}
	var sites []catalogSite
	for _, s := range r.sites {
		if !inOrg(s.org) || !siteClosed(s) {
			sites = append(sites, s)
		}
	}
	kept := slices.DeleteFunc(slices.Clone(r.collections), func(c collection) bool { return closedCollections[c.ID] })
	left := len(r.collections) - len(kept) + len(r.spaces) - len(spaces) + len(r.sites) - len(sites)
	// Null on everything says nothing about any one of them, and leaving it all out would empty the catalog.
	if told {
		if fromOrg && orgRole.sent && !orgRole.told() {
			log.Warn().Str("organization", orgID).Msg("GitBook names no default role for this organization, so what takes its access from it is catalogued; use a token that sees only what everyone may")
		}
		for _, s := range r.spaces {
			if !inOrg(s.Organization) || !spaceClosed(s) {
				continue
			}
			if unplaced(s) {
				r.unplaced = append(r.unplaced, s.ID)
			} else {
				r.closed = append(r.closed, s.ID)
			}
		}
		r.collections, r.spaces, r.sites = kept, spaces, sites
	}
	return left, told
}
