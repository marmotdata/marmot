package mediawiki

import (
	"net"
	"net/url"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// repoMapper names the repository a link points at the way the GitHub and GitLab plugins name it.
type repoMapper struct {
	githubHosts []string
	gitlabHosts []string
	zones       map[string]string
}

func hostIn(host string, hosts []string) bool {
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if hh, _, err := net.SplitHostPort(h); err == nil {
			h = hh
		}
		if h != "" && h == host {
			return true
		}
	}
	return false
}

// githubReserved are first path segments of github.com that are site pages, not owners.
var githubReserved = map[string]bool{
	"about": true, "apps": true, "collections": true, "contact": true, "customer-stories": true, "enterprise": true,
	"events": true, "explore": true, "features": true, "issues": true, "login": true, "marketplace": true,
	"new": true, "notifications": true, "orgs": true, "organizations": true, "pricing": true, "pulls": true,
	"search": true, "security": true, "settings": true, "site": true, "sponsors": true, "topics": true, "trending": true,
}

// gitlabReserved are first path segments of a GitLab that are site pages, not groups.
var gitlabReserved = map[string]bool{
	"-": true, "admin": true, "dashboard": true, "explore": true, "groups": true, "help": true, "projects": true,
	"search": true, "users": true, "api": true, "oauth": true,
}

// repoMRN returns the MRN of the repository a web link points into, and false for any other link. GitHub repositories are Repository/GitHub/<owner>/<repo>, as plugins/github names them, from the first two path segments of a link such as https://github.com/acme/orders/tree/main; GitLab projects are Repository/GitLab/<host>/<group>/.../<project>, as plugins/gitlab names them, from the path before GitLab's /-/ separator.
func (m repoMapper) repoMRN(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	var path []string
	for _, seg := range strings.Split(strings.Trim(u.Path, "/"), "/") {
		if seg != "" {
			path = append(path, seg)
		}
	}
	zone := strings.TrimSpace(m.zones[host])
	switch {
	case hostIn(host, m.githubHosts):
		if len(path) < 2 || githubReserved[strings.ToLower(path[0])] {
			return "", false
		}
		repo := strings.TrimSuffix(path[1], ".git")
		if repo == "" {
			return "", false
		}
		return mrn.Asset("Repository", "GitHub", path[0], repo).WithZone(zone).String(), true
	case hostIn(host, m.gitlabHosts):
		for i, seg := range path {
			if seg == "-" {
				path = path[:i]
				break
			}
		}
		if len(path) < 2 || gitlabReserved[strings.ToLower(path[0])] {
			return "", false
		}
		path[len(path)-1] = strings.TrimSuffix(path[len(path)-1], ".git")
		return mrn.Asset("Repository", "GitLab", append([]string{host}, path...)...).WithZone(zone).String(), true
	}
	return "", false
}
