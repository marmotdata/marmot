package gitbook

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRepositoryMRN(t *testing.T) {
	hosts := map[string]string{"ghe.acme.example": "github", "git.acme.example": "gitlab"}
	zones := map[string]string{"git.acme.example": "onprem"}
	for _, tc := range []struct {
		url  string
		want string
	}{
		{"https://github.com/acme/web-ui", "mrn://asset/repository/github/acme.web-ui"},
		{"https://github.com/acme/web-ui.git", "mrn://asset/repository/github/acme.web-ui"},
		{"https://github.com/Acme/Web-UI/blob/main/src/Button.tsx#L10", "mrn://asset/repository/github/acme.web-ui"},
		{"https://www.github.com/acme/web-ui/pull/12", "mrn://asset/repository/github/acme.web-ui"},
		{"https://ghe.acme.example/design/tokens/tree/main", "mrn://asset/repository/github@host=ghe.acme.example/design.tokens"},
		{"https://gitlab.com/acme/web", `mrn://asset/repository/gitlab/"gitlab.com".acme.web`},
		{"https://gitlab.com/acme/design/avatar/-/blob/main/Avatar.vue", `mrn://asset/repository/gitlab/"gitlab.com".acme.design.avatar`},
		{"https://gitlab.com/acme/design/avatar.git", `mrn://asset/repository/gitlab/"gitlab.com".acme.design.avatar`},
		{"https://git.acme.example/platform/ui/-/merge_requests/4", `mrn://asset/repository/gitlab@onprem/"git.acme.example".platform.ui`},
		{"https://github.com/acme", ""},
		{"https://github.com/orgs/acme/projects/1", ""},
		{"https://gitlab.com/groups/acme/-/epics/1", ""},
		{"https://gitlab.com/-/snippets/1", ""},
		{"https://storybook.acme.example/?path=/button", ""},
		{"https://linear.app/acme/issue/DS-1", ""},
		{"ftp://github.com/acme/web", ""},
		{"https://user:pass@github.com/acme/web", ""},
		{"not a url", ""},
	} {
		got, ok := repositoryMRN(tc.url, hosts, zones)
		assert.Equal(t, tc.want, got, tc.url)
		assert.Equal(t, tc.want != "", ok, tc.url)
	}
}

func TestRepositoryMRNZoneForGitHub(t *testing.T) {
	got, ok := repositoryMRN("https://github.com/acme/web-ui", nil, map[string]string{"github.com": "cloud"})
	assert.True(t, ok)
	assert.Equal(t, "mrn://asset/repository/github@cloud/acme.web-ui", got)
}

func TestGitBranchAndRepositoryURL(t *testing.T) {
	assert.Equal(t, "main", gitBranch("https://github.com/acme/docs/tree/main/handbook", "github"))
	assert.Equal(t, "release", gitBranch("https://github.com/acme/docs/tree/release", "github"))
	assert.Equal(t, "", gitBranch("https://github.com/acme/docs", "github"))
	assert.Equal(t, "", gitBranch("https://github.com/acme/tree/x", "github"), "a repository named tree is not a branch")
	assert.Equal(t, "develop", gitBranch("https://gitlab.com/acme/platform/docs/-/tree/develop/guides", "gitlab"))
	assert.Equal(t, "", gitBranch("https://gitlab.com/acme/tree/docs", "gitlab"))

	assert.Equal(t, "https://github.com/acme/docs/tree/main", gitRepositoryURL(&gitSync{URL: "https://github.com/acme/docs/tree/main", RepoName: "acme/docs"}, "github"))
	assert.Equal(t, "https://github.com/acme/docs", gitRepositoryURL(&gitSync{RepoName: "acme/docs"}, "github"))
	assert.Equal(t, "https://gitlab.com/acme/platform/docs", gitRepositoryURL(&gitSync{RepoName: "acme/platform/docs"}, "gitlab"))
	assert.Equal(t, "", gitRepositoryURL(&gitSync{RepoName: "acme/docs"}, "bitbucket"))

	// The folder URL GitBook reports for a synced space maps to the repository the GitHub or GitLab plugin catalogues.
	m, ok := repositoryMRN(gitRepositoryURL(&gitSync{URL: "https://github.com/acme/docs/tree/main/handbook"}, "github"), nil, nil)
	assert.True(t, ok)
	assert.Equal(t, "mrn://asset/repository/github/acme.docs", m)
	m, ok = repositoryMRN("https://gitlab.com/acme/platform/docs/-/tree/develop/guides", nil, nil)
	assert.True(t, ok)
	assert.Equal(t, `mrn://asset/repository/gitlab/"gitlab.com".acme.platform.docs`, m)
}
