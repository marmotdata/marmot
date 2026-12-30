package jenkins

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}

// TestRepoMRN pins the repository MRN for each remote form, matching how plugins/github and plugins/gitlab name repositories.
func TestRepoMRN(t *testing.T) {
	m := repoMapper{
		githubHosts: []string{"github.com", "ghe.example.com"},
		gitlabHosts: []string{"gitlab.com", "gitlab.example.com:8443"},
		zones:       map[string]string{"ghe.example.com": "corp"},
	}
	for _, tc := range []struct {
		name string
		ref  repoRef
		want string
	}{
		{"github https", repoRef{URL: "https://github.com/shop/orders.git"}, "mrn://asset/repository/github/shop.orders"},
		{"github https with token", repoRef{URL: "https://x-access-token:abc@github.com/Shop/Orders"}, "mrn://asset/repository/github/shop.orders"},
		{"github scp", repoRef{URL: "git@github.com:shop/orders.git"}, "mrn://asset/repository/github/shop.orders"},
		{"github ssh", repoRef{URL: "ssh://git@github.com/shop/orders.git"}, "mrn://asset/repository/github/shop.orders"},
		{"github enterprise with zone", repoRef{URL: "https://ghe.example.com/shop/orders.git"}, "mrn://asset/repository/github@corp/shop.orders"},
		{"github branch source", repoRef{Owner: "shop", Repo: "orders", APIURL: "https://api.github.com"}, "mrn://asset/repository/github/shop.orders"},
		{"github branch source without api", repoRef{Owner: "shop", Repo: "orders"}, "mrn://asset/repository/github/shop.orders"},
		{"github enterprise branch source", repoRef{Owner: "shop", Repo: "orders", APIURL: "https://ghe.example.com/api/v3"}, "mrn://asset/repository/github@corp/shop.orders"},
		{"gitlab nested group", repoRef{URL: "https://gitlab.com/shop/data/etl.git"}, `mrn://asset/repository/gitlab/"gitlab.com".shop.data.etl`},
		{"gitlab self managed ssh with port", repoRef{URL: "ssh://git@gitlab.example.com:2222/shop/etl.git"}, `mrn://asset/repository/gitlab/"gitlab.example.com".shop.etl`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := m.repoMRN(tc.ref)
			require.True(t, ok)
			assert.Equal(t, tc.want, got)
		})
	}
	for _, ref := range []repoRef{
		{URL: "https://bitbucket.org/shop/orders.git"},
		{URL: "https://github.com/shop"},
		{URL: "https://github.com/shop/orders/sub"},
		{URL: "/srv/git/orders.git"},
		{URL: ""},
		{Owner: "shop", Repo: "orders", APIURL: "https://unknown.example.com/api/v3"},
	} {
		_, ok := m.repoMRN(ref)
		assert.False(t, ok, ref)
	}
}

func TestRepositoryWithoutCredentials(t *testing.T) {
	assert.Equal(t, "https://github.com/shop/orders.git", cleanAddress("https://ci:s3cret@github.com/shop/orders.git", true))
	assert.Equal(t, "https://github.com/shop/orders.git", cleanAddress("https://token@github.com/shop/orders.git", true))
	assert.Equal(t, "ssh://git@github.com/shop/orders.git", cleanAddress("ssh://git@github.com/shop/orders.git", true))
	assert.Equal(t, "ssh://github.com/shop/orders.git", cleanAddress("ssh://git:pw@github.com/shop/orders.git", true))
	assert.Equal(t, "git@github.com:shop/orders.git", cleanAddress("git@github.com:shop/orders.git", true))
}
