package figma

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
