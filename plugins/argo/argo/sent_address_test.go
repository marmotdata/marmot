package argo

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestApplicationIsSentWithoutSecrets(t *testing.T) {
	a := application{Spec: appSpec{Source: &appSource{RepoURL: "https://u:p4ss@h.example.com:8443/x?t=p4ss"}, Destination: appDestination{Server: "https://u:p4ss@h.example.com:8443/x?t=p4ss"}}}
	m := applicationMetadata(a)
	assert.Equal(t, "https://h.example.com:8443/x", m["repo_url"])
	assert.Equal(t, "https://h.example.com:8443/x", m["destination_server"])
	assert.Equal(t, "https://h.example.com:8443/x", sourceSummary(&a)[0]["repo_url"])
	a.Spec.Sources = []appSource{{RepoURL: "https://u:p4ss@h.example.com:8443/x?t=p4ss"}, {RepoURL: "https://u:p4 ss@h"}}
	assert.Equal(t, []string{"https://h.example.com:8443/x"}, applicationMetadata(a)["repo_urls"])

	var p appProject
	p.Spec.SourceRepos = []string{"*", "!https://p4ss@h.example.com/*", "https://github.com/me/*"}
	p.Spec.Destinations = []projectDestination{{Server: "https://u:p4ss@h.example.com:8443/x?t=p4ss", Namespace: "shop"}, {Server: "*", Namespace: "*"}}
	assert.Equal(t, []string{"*", "!https://h.example.com/*", "https://github.com/me/*"}, projectMetadata(p)["source_repos"])
	assert.Equal(t, []string{"https://h.example.com:8443/x shop", "* *"}, projectMetadata(p)["destinations"])
}
