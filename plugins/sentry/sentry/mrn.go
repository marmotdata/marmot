package sentry

import (
	"net/url"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// repoProvider is the Marmot plugin that catalogues a repository, as its MRN provider.
type repoProvider string

const (
	repoGitHub repoProvider = "GitHub"
	repoGitLab repoProvider = "GitLab"
)

// repositoryMRN maps a repository Sentry knows to the MRN the matching Marmot plugin gives it: plugins/github names a repository by owner and name, plugins/gitlab by the instance host and the project's full path. It is the only place those forms live. It returns false for a repository on any other host, or one whose address does not say where it lives.
//
// zones maps a repository host to the Marmot zone its plugin runs in. Without an entry, github.com and every GitLab host use no zone (GitLab's host is already in the name), and a GitHub Enterprise host is sent as a host hint for Marmot to resolve.
func repositoryMRN(providerID, rawURL string, zones map[string]string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", false
	}
	host := strings.ToLower(u.Host)
	var parts []string
	for _, p := range strings.Split(strings.Trim(u.Path, "/"), "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) > 0 {
		parts[len(parts)-1] = strings.TrimSuffix(parts[len(parts)-1], ".git")
	}

	kind, ok := repoKind(providerID, host)
	if !ok {
		return "", false
	}
	zone, mapped := zones[host]
	switch kind {
	case repoGitHub:
		if len(parts) != 2 {
			return "", false
		}
		m := mrn.Asset("Repository", string(repoGitHub), parts[0], parts[1])
		switch {
		case mapped:
			m = m.WithZone(zone)
		case host != "github.com":
			m = m.WithHost(host)
		}
		return m.String(), true
	case repoGitLab:
		if len(parts) < 2 {
			return "", false
		}
		m := mrn.Asset("Repository", string(repoGitLab), append([]string{host}, parts...)...)
		if mapped {
			m = m.WithZone(zone)
		}
		return m.String(), true
	}
	return "", false
}

// repoKind says which plugin catalogues a repository, from Sentry's integration provider ID, such as integrations:github, or else from the host.
func repoKind(providerID, host string) (repoProvider, bool) {
	id := strings.ToLower(strings.TrimPrefix(providerID, "integrations:"))
	switch id {
	case "github", "github_enterprise":
		return repoGitHub, true
	case "gitlab":
		return repoGitLab, true
	}
	switch host {
	case "github.com":
		return repoGitHub, true
	case "gitlab.com":
		return repoGitLab, true
	}
	return "", false
}
