package argo

import (
	"net"
	"net/url"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// This file is the only place the MRN forms of assets other plugins own live: Kubernetes objects an Argo CD application deploys and the Git repositories it reads.

// kubernetesKinds maps the kinds of an application's resources to the asset types the kubernetes plugin gives them. Other kinds are not catalogued by that plugin and get no lineage.
var kubernetesKinds = map[string]string{
	"Namespace":   "Namespace",
	"Deployment":  "Deployment",
	"StatefulSet": "StatefulSet",
	"Service":     "Service",
	"CronJob":     "CronJob",
}

// kubernetesMRN names a Kubernetes object as the kubernetes plugin does: AssetMRN(<type>, Kubernetes, "[<cluster_name>/]<namespace>/<name>") as one part, so its slashes become dashes. The zone is the one configured for the destination, else the API server's host is sent as a hint, else there is none.
func kubernetesMRN(assetType, clusterName, zone, serverURL string, parts ...string) string {
	if clusterName != "" {
		parts = append([]string{clusterName}, parts...)
	}
	m := mrn.Asset(assetType, "Kubernetes", strings.Join(parts, "/"))
	if zone != "" {
		return m.WithZone(zone).String()
	}
	if host := apiServerHost(serverURL); host != "" {
		return m.WithHost(host).String()
	}
	return m.String()
}

// apiServerHost is the lowercase host and port of an API server URL, with the scheme's default port, as the kubernetes plugin binds it.
func apiServerHost(raw string) string {
	u, err := url.Parse(cleanAddress(raw, false))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// gitRepo is a repository an application's source points at.
type gitRepo struct {
	Host string
	Path []string
}

// parseGitURL reads the host and path of a Git URL in https, ssh or scp-like form. It returns false for anything else, such as a Helm or OCI repository.
func parseGitURL(raw string) (gitRepo, bool) {
	raw = strings.TrimSpace(raw)
	var host, path string
	switch {
	case strings.HasPrefix(raw, "https://"), strings.HasPrefix(raw, "http://"), strings.HasPrefix(raw, "ssh://"), strings.HasPrefix(raw, "git://"):
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return gitRepo{}, false
		}
		host = u.Hostname()
		if u.Scheme == "https" || u.Scheme == "http" {
			host = u.Host
		}
		path = u.Path
	case strings.Contains(raw, "@") && strings.Contains(raw, ":") && !strings.Contains(raw, "://"):
		// git@github.com:acme/repo.git
		_, rest, _ := strings.Cut(raw, "@")
		host, path, _ = strings.Cut(rest, ":")
	default:
		return gitRepo{}, false
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	var parts []string
	for _, p := range strings.Split(path, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if host == "" || len(parts) < 2 {
		return gitRepo{}, false
	}
	return gitRepo{Host: strings.ToLower(host), Path: parts}, true
}

// gitProvider normalises a configured provider name.
func gitProvider(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "github":
		return "GitHub", true
	case "gitlab":
		return "GitLab", true
	}
	return "", false
}

// repositoryMRN names a Git repository as its plugin does: the github plugin's AssetMRN(Repository, GitHub, <owner>, <repo>), or the gitlab plugin's AssetMRN(Repository, GitLab, <host>, <group>..., <project>). github.com and gitlab.com are known; other hosts need an entry in providers. It returns "" for a repository no plugin catalogues.
func repositoryMRN(r gitRepo, providers, zones map[string]string) string {
	provider := ""
	switch r.Host {
	case "github.com":
		provider = "GitHub"
	case "gitlab.com":
		provider = "GitLab"
	}
	hostname := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		hostname = h
	}
	if p := lookup(providers, r.Host, hostname); p != "" {
		provider, _ = gitProvider(p)
	}
	var m mrn.MRN
	switch provider {
	case "GitHub":
		if len(r.Path) != 2 {
			return ""
		}
		m = mrn.Asset("Repository", "GitHub", r.Path[0], r.Path[1])
	case "GitLab":
		m = mrn.Asset("Repository", "GitLab", append([]string{r.Host}, r.Path...)...)
	default:
		return ""
	}
	return m.WithZone(lookup(zones, r.Host, hostname)).String()
}
