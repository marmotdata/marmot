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
}

func (l *defaultLevel) UnmarshalJSON(raw []byte) error {
	*l = defaultLevel{null: string(raw) == "null"}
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
	left := 0
	var untold []string
	for _, o := range r.orgs {
		n, told := r.leaveOutOf(o.ID)
		if told {
			left += n
		} else if n > 0 {
			untold = append(untold, o.ID)
		}
	}
	if left > 0 {
		log.Warn().Int("left_out", left).Msg("Left out the collections, spaces and sites that not every member of the organization may open; name a space in spaces to catalog it")
	}
	if len(untold) > 0 {
		log.Warn().Strs("organizations", untold).Msg("GitBook names no default access for any collection or space of these organizations, so none is left out; use a token that sees only what everyone may")
	}
}

// leaveOutOf drops what is restricted in one organization and returns how much that is, or drops nothing when GitBook told no level in it.
func (r *reader) leaveOutOf(orgID string) (int, bool) {
	inOrg := func(id string) bool { return id == orgID }
	told := slices.ContainsFunc(r.collections, func(c collection) bool { return inOrg(c.Organization) && c.DefaultLevel.told() }) ||
		slices.ContainsFunc(r.spaces, func(s space) bool { return inOrg(s.Organization) && s.DefaultLevel.told() }) ||
		slices.ContainsFunc(r.sites, func(s catalogSite) bool { return inOrg(s.org) && s.site.DefaultLevel.told() })

	collections := map[string]collection{}
	for _, c := range r.collections {
		collections[c.ID] = c
	}
	var collectionClosed func(id string, depth int) bool
	collectionClosed = func(id string, depth int) bool {
		c, ok := collections[id]
		if !ok || depth > 100 || !c.DefaultLevel.told() {
			return true
		}
		return c.DefaultLevel.value == inheritLevel && c.Parent != "" && collectionClosed(c.Parent, depth+1)
	}
	// A list of sites leaves the level out for a member who may only see some spaces, so only a site that says null is closed. Anyone can read a public one, whatever members may do in it.
	siteClosed := func(s catalogSite) bool {
		return s.site.DefaultLevel.null && (!s.site.Published || s.site.Visibility != "public")
	}
	inClosedSite := map[string]bool{}
	for _, s := range r.sites {
		if siteClosed(s) {
			for _, id := range s.spaces {
				inClosedSite[id] = true
			}
		}
	}
	spaceClosed := func(s space) bool {
		switch {
		case slices.Contains(r.config.Spaces, s.ID), s.Visibility == "public":
			return false
		case !s.DefaultLevel.told():
			return true
		case s.DefaultLevel.value != inheritLevel:
			return false
		}
		return inClosedSite[s.ID] || (s.Parent != "" && collectionClosed(s.Parent, 0))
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
		r.collections, r.spaces, r.sites = kept, spaces, sites
	}
	return left, told
}
