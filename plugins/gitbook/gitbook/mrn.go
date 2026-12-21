package gitbook

import (
	"net/url"
	"slices"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// githubReserved are first path segments of github.com that are not an owner, so a link to one is not a repository.
var githubReserved = []string{
	"about", "apps", "codespaces", "collections", "enterprise", "enterprises", "events", "explore", "features", "issues",
	"login", "marketplace", "new", "notifications", "orgs", "organizations", "pricing", "pulls", "search", "settings",
	"site", "sponsors", "topics", "trending", "users",
}

// gitlabReserved are first path segments of a GitLab instance that are not a group or user.
var gitlabReserved = []string{"-", "admin", "dashboard", "explore", "groups", "help", "projects", "search", "users"}

// repositoryMRN maps the URL of a Git-synced space's repository, or any link into it, to the MRN of that repository, as the matching Marmot plugin names it: plugins/github names a repository by owner and name, AssetMRN(Repository, GitHub, owner, repo), and plugins/gitlab by the instance host and the project's full path, AssetMRN(Repository, GitLab, host, group..., project). It is the only place those forms live, and it returns false for a URL on any other host or one that does not name a repository.
//
// hosts maps a self-hosted host to github or gitlab; github.com and gitlab.com are known. zones maps a host to the Marmot zone its plugin runs in. Without an entry, github.com and every GitLab host use no zone (GitLab's host is already in the name), and a GitHub Enterprise host is sent as a host hint for Marmot to resolve.
func repositoryMRN(rawURL string, hosts, zones map[string]string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", false
	}
	host := strings.ToLower(u.Host)
	var parts []string
	for _, p := range strings.Split(u.Path, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	kind := hosts[host]
	switch host {
	case "github.com", "www.github.com":
		kind, host = "github", "github.com"
	case "gitlab.com", "www.gitlab.com":
		kind, host = "gitlab", "gitlab.com"
	}
	zone, mapped := zones[host]
	switch kind {
	case "github":
		if len(parts) < 2 || slices.Contains(githubReserved, strings.ToLower(parts[0])) {
			return "", false
		}
		m := mrn.Asset("Repository", "GitHub", parts[0], strings.TrimSuffix(parts[1], ".git"))
		switch {
		case mapped:
			m = m.WithZone(zone)
		case host != "github.com":
			m = m.WithHost(host)
		}
		return m.String(), true
	case "gitlab":
		// GitLab separates a project's path from what is inside it with a lone "-" segment.
		if i := slices.Index(parts, "-"); i >= 0 {
			parts = parts[:i]
		}
		if len(parts) < 2 || slices.Contains(gitlabReserved, strings.ToLower(parts[0])) {
			return "", false
		}
		parts[len(parts)-1] = strings.TrimSuffix(parts[len(parts)-1], ".git")
		m := mrn.Asset("Repository", "GitLab", append([]string{host}, parts...)...)
		if mapped {
			m = m.WithZone(zone)
		}
		return m.String(), true
	}
	return "", false
}

// gitRepositoryURL is the address of a Git-synced space's repository: the folder URL GitBook reports, or, without one, the repository name on github.com or gitlab.com.
func gitRepositoryURL(g *gitSync, kind string) string {
	if g.URL != "" {
		return g.URL
	}
	name := strings.Trim(strings.TrimSpace(g.RepoName), "/")
	if name == "" || strings.ContainsAny(name, " ?#") {
		return ""
	}
	switch kind {
	case "github":
		return "https://github.com/" + name
	case "gitlab":
		return "https://gitlab.com/" + name
	}
	return ""
}

// gitBranch reads the branch out of the folder URL GitBook reports for a Git-synced space: the segment after /tree/ on GitHub or /-/tree/ on GitLab. GitBook does not report the branch on its own, so a branch whose name holds a slash shows only up to it.
func gitBranch(rawURL, kind string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return ""
	}
	var parts []string
	for _, p := range strings.Split(u.Path, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] != "tree" {
			continue
		}
		switch {
		case kind == "github" && i == 2:
			return parts[i+1]
		case kind == "gitlab" && i > 0 && parts[i-1] == "-":
			return parts[i+1]
		}
	}
	return ""
}
