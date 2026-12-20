package argo

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestKubernetesMRN(t *testing.T) {
	for name, tc := range map[string]struct {
		assetType, cluster, zone, server string
		parts                            []string
		want                             string
	}{
		"namespace in a zone":   {"Namespace", "", "prod", "https://kubernetes.default.svc", []string{"shop"}, "mrn://asset/namespace/kubernetes@prod/shop"},
		"deployment in a zone":  {"Deployment", "", "prod", "", []string{"shop", "api"}, "mrn://asset/deployment/kubernetes@prod/shop-api"},
		"with cluster name":     {"StatefulSet", "eu-1", "prod", "", []string{"shop", "redis"}, "mrn://asset/statefulset/kubernetes@prod/eu-1-shop-redis"},
		"service by host hint":  {"Service", "", "", "https://10.0.0.5:6443", []string{"shop", "api"}, "mrn://asset/service/kubernetes@host=10.0.0.5:6443/shop-api"},
		"cronjob default port":  {"CronJob", "", "", "https://API.example.com", []string{"jobs", "cleanup"}, "mrn://asset/cronjob/kubernetes@host=api.example.com:443/jobs-cleanup"},
		"no server and no zone": {"Namespace", "", "", "", []string{"shop"}, "mrn://asset/namespace/kubernetes/shop"},
		"http server port 80":   {"Namespace", "", "", "http://k8s.local", []string{"a"}, "mrn://asset/namespace/kubernetes@host=k8s.local:80/a"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, kubernetesMRN(tc.assetType, tc.cluster, tc.zone, tc.server, tc.parts...))
		})
	}
}

func TestRepositoryMRN(t *testing.T) {
	providers := map[string]string{"git.example.com": "GitLab", "ghe.example.com": "github"}
	zones := map[string]string{"github.com": "gh"}
	for raw, want := range map[string]string{
		"https://github.com/acme/shop-deploy.git":       "mrn://asset/repository/github@gh/acme.shop-deploy",
		"https://github.com/Acme/Shop-Deploy":           "mrn://asset/repository/github@gh/acme.shop-deploy",
		"git@github.com:acme/shop-deploy.git":           "mrn://asset/repository/github@gh/acme.shop-deploy",
		"ssh://git@github.com/acme/shop-deploy.git":     "mrn://asset/repository/github@gh/acme.shop-deploy",
		"https://github.com/acme/shop-deploy/tree/main": "",
		"https://gitlab.com/acme/platform/charts.git":   `mrn://asset/repository/gitlab/"gitlab.com".acme.platform.charts`,
		"git@gitlab.com:acme/platform/charts.git":       `mrn://asset/repository/gitlab/"gitlab.com".acme.platform.charts`,
		"https://git.example.com:8443/team/app.git":     `mrn://asset/repository/gitlab/"git.example.com:8443".team.app`,
		"https://ghe.example.com/team/app":              "mrn://asset/repository/github/team.app",
		"https://bitbucket.org/acme/app.git":            "",
		"https://charts.bitnami.com/bitnami":            "",
		"registry-1.docker.io/bitnamicharts":            "",
	} {
		t.Run(raw, func(t *testing.T) {
			got := ""
			if r, ok := parseGitURL(raw); ok {
				got = repositoryMRN(r, providers, zones)
			}
			assert.Equal(t, want, got)
		})
	}
}
