package wikijs

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	readPagesRight = "read:pages"
	guestsGroupID  = 2
	manageSystem   = "manage:system"
	groupListQuery = `{ groups { list { id userCount } } }`
)

// closedReason says what opens a text when Wiki.js does not let the key read its groups, which hold who may see which pages.
const closedReason = "Wiki.js does not say who may see it. Use a key that sees only what everyone may and turn on include_limited, or give the key's group the permission write:groups."

// unsureReason is for a page whose readers may be most of the wiki's people or not, as somebody in two groups counts in both.
const unsureReason = "The sizes of the wiki's groups do not tell whether most of its people may see it. Turn on include_limited if everyone may see all that the key sees."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

type pageRule struct {
	Deny    bool     `json:"deny"`
	Match   string   `json:"match"`
	Roles   []string `json:"roles"`
	Path    string   `json:"path"`
	Locales []string `json:"locales"`
}

type group struct {
	ID          int64      `json:"id"`
	Permissions []string   `json:"permissions"`
	Rules       []pageRule `json:"pageRules"`
	users       int64
}

// matchRank orders the ways a rule can match for rules whose paths are equally long: a later one wins.
var matchRank = map[string]int{"START": 1, "END": 2, "REGEX": 3, "TAG": 4, "EXACT": 5}

// sees reports whether the group's members see a page, the way Wiki.js decides it: of the rules that match, the one with the longest path holds, and of two alike the one that denies. A pattern that can't be read here counts as unseen.
func (g *group) sees(locale, path string, tags []string) bool {
	if !slices.Contains(g.Permissions, readPagesRight) {
		return false
	}
	var held *pageRule
	for i := range g.Rules {
		r := &g.Rules[i]
		if !slices.Contains(r.Roles, readPagesRight) || len(r.Locales) > 0 && !slices.Contains(r.Locales, locale) {
			continue
		}
		matches := false
		switch r.Match {
		case "START":
			matches = strings.HasPrefix("/"+path, "/"+r.Path)
		case "END":
			matches = strings.HasSuffix(path, r.Path)
		case "REGEX":
			re, err := regexp.Compile(r.Path)
			if err != nil {
				return false
			}
			matches = re.MatchString(path)
		case "TAG":
			matches = slices.Contains(tags, r.Path)
		case "EXACT":
			matches = path == r.Path
		default:
			return false
		}
		if !matches {
			continue
		}
		if held != nil {
			longer, rank := len(r.Path)-len(held.Path), matchRank[r.Match]-matchRank[held.Match]
			if longer < 0 || longer == 0 && (rank < 0 || rank == 0 && held.Deny && !r.Deny) {
				continue
			}
		}
		held = r
	}
	return held != nil && !held.Deny
}

// limits knows which pages only some of the wiki's people may see.
type limits struct {
	// untold says that Wiki.js does not let the key read its groups. No page is known to be limited then, and none to be open.
	untold bool
	guests *group
	// groups are those with people in them, without administrators, who see everything, and guests.
	groups []*group
}

func readLimits(ctx context.Context, c *client) (*limits, error) {
	var listed struct {
		Groups struct {
			List []struct {
				ID    int64 `json:"id"`
				Users int64 `json:"userCount"`
			} `json:"list"`
		} `json:"groups"`
	}
	if err := c.query(ctx, groupListQuery, nil, &listed); err != nil {
		return untoldOr(err)
	}
	l := &limits{}
	list := listed.Groups.List
	for start := 0; start < len(list); start += batchSize {
		batch := list[start:min(start+batchSize, len(list))]
		var b strings.Builder
		b.WriteString("{ groups {")
		for i, g := range batch {
			fmt.Fprintf(&b, " g%d: single(id: %d) { id permissions pageRules { deny match roles path locales } }", i, g.ID)
		}
		b.WriteString(" } }")
		var resp struct {
			Groups map[string]*group `json:"groups"`
		}
		if err := c.query(ctx, b.String(), nil, &resp); err != nil {
			return untoldOr(err)
		}
		for i := range batch {
			g := resp.Groups["g"+strconv.Itoa(i)]
			switch {
			case g == nil || slices.Contains(g.Permissions, manageSystem):
			case g.ID == guestsGroupID:
				l.guests = g
			case batch[i].Users > 0:
				g.users = batch[i].Users
				l.groups = append(l.groups, g)
			}
		}
	}
	return l, nil
}

func untoldOr(err error) (*limits, error) {
	if forbidden(err) {
		return &limits{untold: true}, nil
	}
	return nil, fmt.Errorf("reading who may see the wiki's pages: %w", err)
}

// limited reports whether it is known that only some of the wiki's people may see a page.
func (l *limits) limited(locale, path string, tags []string) bool {
	limited, _ := l.sight(locale, path, tags)
	return limited
}

// sight tells whether only some may see a page, and if not, whether it is sure that everyone does: guests do, or the groups that see it hold most of the wiki's people and are all those that see the wiki by default. Somebody in two groups counts twice, so where everyone is in one group and teams have their own, the half may not show. It isn't taken for limited then, as long as those that see the wiki by default are no fewer than any group left out.
func (l *limits) sight(locale, path string, tags []string) (limited, sure bool) {
	if l == nil || l.untold || l.guests != nil && l.guests.sees(locale, path, tags) {
		return false, true
	}
	var see, all, whole, left int64
	for _, g := range l.groups {
		all += g.users
		sees, byDefault := g.sees(locale, path, tags), g.seesByDefault(locale)
		switch {
		case !sees && byDefault:
			return true, true
		case !sees:
			left = max(left, g.users)
			continue
		case byDefault:
			whole += g.users
		}
		see += g.users
	}
	sure = all == 0 || 2*see > all
	return !sure && whole < left, sure
}

// seesByDefault reports whether a rule for the whole wiki lets the group in.
func (g *group) seesByDefault(locale string) bool {
	whole := *g
	whole.Rules = nil
	for _, r := range g.Rules {
		if r.Match == "START" && r.Path == "" {
			whole.Rules = append(whole.Rules, r)
		}
	}
	return whole.sees(locale, "", nil)
}

// closed is why search and assistants may not read a page's text, or empty if everyone may see it.
func (l *limits) closed(p *page) string {
	switch {
	case l == nil:
		return ""
	case l.untold:
		return closedReason
	case p.IsPrivate:
		return "It is private in Wiki.js. include_limited opens it."
	case !p.IsPublished:
		return "It is not published in Wiki.js. include_limited opens it."
	}
	if _, sure := l.sight(p.Locale, p.Path, p.rawTags()); !sure {
		return unsureReason
	}
	return ""
}

// leftOut is an asset the run leaves out because only some may see it.
type leftOut struct{ mrn, assetType string }

// letGo names the assets left out of whose type nothing is sent. Marmot keeps every asset of a type a run finds none of, unless the run names it: an attach-only asset that no other source describes is withdrawn. It carries the MRN alone.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, left []leftOut) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	types := map[string]bool{}
	for _, a := range result.Assets {
		types[a.Type] = true
	}
	for _, l := range left {
		if !types[l.assetType] {
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &l.mrn, Type: l.assetType, Providers: []string{provider}, AttachOnly: true})
		}
	}
}
