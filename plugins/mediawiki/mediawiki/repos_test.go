package mediawiki

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRepoMRN(t *testing.T) {
	m := repoMapper{githubHosts: []string{"github.com", "ghe.acme.test:8443"}, gitlabHosts: []string{"gitlab.com", "git.acme.test"}, zones: map[string]string{"git.acme.test": "eu"}}
	for link, want := range map[string]string{
		"https://github.com/acme/orders":                            "mrn://asset/repository/github/acme.orders",
		"https://github.com/acme/orders/tree/main/src":              "mrn://asset/repository/github/acme.orders",
		"https://github.com/acme/orders.git":                        "mrn://asset/repository/github/acme.orders",
		"http://ghe.acme.test:8443/data/loader/blob/main/x.go":      "mrn://asset/repository/github/data.loader",
		"https://gitlab.com/acme/data/loader":                       `mrn://asset/repository/gitlab/"gitlab.com".acme.data.loader`,
		"https://gitlab.com/acme/data/loader/-/blob/main/README.md": `mrn://asset/repository/gitlab/"gitlab.com".acme.data.loader`,
		"https://git.acme.test/platform/etl/-/merge_requests/4":     `mrn://asset/repository/gitlab@eu/"git.acme.test".platform.etl`,
		"https://github.com/acme":                                   "",
		"https://github.com/orgs/acme/people":                       "",
		"https://github.com/topics/data":                            "",
		"https://gitlab.com/explore/projects":                       "",
		"https://gitlab.com/acme/-/issues":                          "",
		"https://example.com/acme/orders":                           "",
		"mailto:someone@github.com":                                 "",
		"//github.com/acme/orders":                                  "",
		"ftp://github.com/acme/orders":                              "",
	} {
		got, ok := m.repoMRN(link)
		if want == "" {
			assert.False(t, ok, link)
			continue
		}
		assert.True(t, ok, link)
		assert.Equal(t, want, got, link)
	}
}
