package githubapp

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
)

// lacksWrite returns the permissions a write token needs that perms, an App's or an installation's, does not hold at write, sorted.
func lacksWrite(perms map[string]string) []string {
	var missing []string
	for k, v := range writePermissions {
		if v == "write" && perms[k] != "write" {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	return missing
}

// permissionLabel is a permission as GitHub's settings page names it, such as "Pull requests".
func permissionLabel(p string) string {
	p = strings.ReplaceAll(p, "_", " ")
	if p == "" {
		return p
	}
	return strings.ToUpper(p[:1]) + p[1:]
}

func permissionList(perms []string) string {
	labels := make([]string, len(perms))
	for i, p := range perms {
		labels[i] = permissionLabel(p)
	}
	if len(labels) < 2 {
		return strings.Join(labels, "")
	}
	return strings.Join(labels[:len(labels)-1], ", ") + " and " + labels[len(labels)-1]
}

// appSettingsURL is the list of GitHub Apps an account owns, where the owner chooses Edit and then Permissions & events, as GitHub's docs on modifying an App registration describe. It sits beside the documented settings/apps/new address for a user or an organisation. Empty when the owner's type is not known.
func (s *Service) appSettingsURL(owner, ownerType string) string {
	switch ownerType {
	case "Organization":
		if owner == "" {
			return ""
		}
		return s.webURL + "/organizations/" + url.PathEscape(owner) + "/settings/apps"
	case "User":
		return s.webURL + "/settings/apps"
	}
	return ""
}

// writeRefusal explains why a write token cannot be had: the App was not given write access, or an installation has not accepted it yet.
type writeRefusal struct {
	appLevel bool
	app      string
	account  string
	url      string
	missing  []string
}

func (r *writeRefusal) message(withURL bool) string {
	perms := permissionList(r.missing)
	if r.appLevel {
		where := "in the App's settings on GitHub"
		if withURL && r.url != "" {
			where = "in the App's settings on GitHub at " + r.url
		}
		return "The GitHub App " + r.app + " has read-only access, and making changes needs read and write access to " + perms + ". " +
			"An owner of the App can grant it " + where + ": choose Edit next to the App, then Permissions & events. " +
			"GitHub then asks the owner of each account the App is installed on to accept the new permissions."
	}
	where := "on GitHub"
	if withURL && r.url != "" {
		where = "at " + r.url
	}
	return "The GitHub App " + r.app + " has read and write access, but its installation on " + r.account + " has not accepted write access to " + perms + " yet. " +
		"The owner of " + r.account + " can review and accept the new permissions " + where + "."
}

func (r *writeRefusal) err() *githubconnect.Error {
	return &githubconnect.Error{Op: "mint token", Status: http.StatusForbidden, Message: r.message(true), Missing: r.missing}
}

// checkWrite asks GitHub whether installation can be given a write token, and returns why not, or nil when it can or GitHub cannot say.
func (s *Service) checkWrite(ctx context.Context, gh gitHub, rec *record, installation int64) *writeRefusal {
	inst, err := gh.installation(ctx, installation)
	if err != nil {
		return nil
	}
	missing := lacksWrite(inst.Permissions)
	if len(missing) == 0 {
		return nil
	}
	r, appHasWrite := s.appRefusesWrite(ctx, gh, rec)
	if !appHasWrite {
		// When GitHub cannot say what the App holds, raising it is still the first thing to check.
		if r == nil {
			r = &writeRefusal{appLevel: true, app: appName(rec), url: s.appSettingsURL(rec.Owner, rec.OwnerType)}
		}
		r.missing = missing
		return r
	}
	return &writeRefusal{app: appName(rec), account: inst.Account.Login, url: inst.HTMLURL, missing: missing}
}

// appRefusesWrite returns why the App itself cannot be given write tokens, and whether GitHub said it holds them. Both are empty when GitHub cannot be asked.
func (s *Service) appRefusesWrite(ctx context.Context, gh gitHub, rec *record) (*writeRefusal, bool) {
	info, err := gh.app(ctx)
	if err != nil || info == nil {
		return nil, false
	}
	missing := lacksWrite(info.Permissions)
	if len(missing) == 0 {
		return nil, true
	}
	owner, ownerType := rec.Owner, rec.OwnerType
	if owner == "" {
		owner = info.Owner.Login
	}
	if ownerType == "" {
		ownerType = info.Owner.Type
	}
	return &writeRefusal{appLevel: true, app: appName(rec), url: s.appSettingsURL(owner, ownerType), missing: missing}, false
}

func appName(rec *record) string {
	if rec.Name != "" {
		return rec.Name
	}
	return rec.Slug
}
