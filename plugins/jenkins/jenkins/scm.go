package jenkins

import (
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// scpLike matches the scp-style address git accepts, such as git@github.com:shop/orders.git.
var scpLike = regexp.MustCompile(`^(?:[^@/\s]+@)?([^:/\s]+):([^/\s].*)$`)

// parseRepoURL splits a git remote into its host and repository path, without credentials, port or .git suffix.
func parseRepoURL(raw string) (host string, path []string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, false
	}
	var p string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return "", nil, false
		}
		host, p = u.Hostname(), u.Path
	} else if m := scpLike.FindStringSubmatch(raw); m != nil {
		host, p = m[1], m[2]
	} else {
		return "", nil, false
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			path = append(path, seg)
		}
	}
	if len(path) < 2 {
		return "", nil, false
	}
	return strings.ToLower(host), path, true
}

// redactURL drops any credentials from a remote, so a token written into a URL never reaches the catalog.
func redactURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.User != nil {
		// The user part of ssh://git@host is not a secret, but a password is.
		if _, hasPassword := u.User.Password(); hasPassword || u.Scheme == "http" || u.Scheme == "https" {
			u.User = nil
		}
	}
	return u.String()
}

// repoMapper names the repository a remote points at the way the GitHub and GitLab plugins name it.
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
		if h == host {
			return true
		}
	}
	return false
}

// repoMRN returns the MRN of the repository a ref names, and false for a host neither plugin is configured for. GitHub repositories are Repository/GitHub/<owner>/<repo>, as plugins/github names them; GitLab projects are Repository/GitLab/<host>/<group>/.../<project>, as plugins/gitlab names them.
func (m repoMapper) repoMRN(ref repoRef) (string, bool) {
	var host string
	var path []string
	if ref.URL != "" {
		var ok bool
		host, path, ok = parseRepoURL(ref.URL)
		if !ok {
			return "", false
		}
	} else {
		if ref.Owner == "" || ref.Repo == "" {
			return "", false
		}
		host = "github.com"
		if ref.APIURL != "" {
			u, err := url.Parse(ref.APIURL)
			if err != nil || u.Hostname() == "" {
				return "", false
			}
			host = strings.ToLower(u.Hostname())
			if host == "api.github.com" {
				host = "github.com"
			}
		}
		if !hostIn(host, m.githubHosts) {
			return "", false
		}
		path = []string{ref.Owner, ref.Repo}
	}
	zone := strings.TrimSpace(m.zones[host])
	switch {
	case hostIn(host, m.githubHosts):
		if len(path) != 2 {
			return "", false
		}
		return mrn.Asset("Repository", "GitHub", path[0], path[1]).WithZone(zone).String(), true
	case hostIn(host, m.gitlabHosts):
		return mrn.Asset("Repository", "GitLab", append([]string{host}, path...)...).WithZone(zone).String(), true
	}
	return "", false
}
