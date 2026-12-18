package githubapp

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/integrations/signin"
)

type approvedPermissions map[string]pluginsdk.Permissions

func (a approvedPermissions) ApprovedPermissions(_ context.Context, id string) (pluginsdk.Permissions, error) {
	return a[id], nil
}

// A community plugin that declares the github sign-in is given a token minted from the pipeline's connection, limited to the repositories and the access chosen when it was connected, exactly as the GitHub plugin is.
func TestCommunityGitHubSignInIsLimitedToTheConnectedRepositories(t *testing.T) {
	gh := &fakeGitHub{installations: oneInstallation()}
	s := newTestService(t, gh)
	setUpApp(t, s, 4242)
	grant, err := s.keys.signGrant(Grant{AppID: 4242, Installation: 77, Read: []int64{10, 11}, Write: []int64{10}})
	require.NoError(t, err)

	reach := pluginsdk.NetworkRule{Host: "api.github.com", Port: 443}
	approved := approvedPermissions{
		"alice/issues":   {Network: []pluginsdk.NetworkRule{reach}, SignIn: []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInGitHub}}},
		"alice/unsigned": {Network: []pluginsdk.NetworkRule{reach}},
		"alice/offline":  {SignIn: []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInGitHub}}},
	}
	inj := signin.New(githubconnect.NewInjector(&githubconnect.Providers{App: s}), nil, approved)
	ctx := context.Background()

	config := map[string]any{"connection": grant, "owner": "acme"}
	keys, err := inj.Inject(ctx, "alice/issues", config, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"token"}, keys)
	assert.Equal(t, "ghs_minted", config["token"])
	assert.NotContains(t, config, "connection", "the plugin never sees the grant")
	require.Len(t, gh.mints, 1)
	assert.Equal(t, int64(77), gh.mints[0].installation)
	assert.Equal(t, []int64{10, 11}, gh.mints[0].repos)
	assert.Equal(t, readPermissions, gh.mints[0].perms)

	config = map[string]any{"connection": grant}
	_, err = inj.Inject(ctx, "alice/issues", config, true)
	require.NoError(t, err)
	require.Len(t, gh.mints, 2)
	assert.Equal(t, []int64{10}, gh.mints[1].repos, "a write token covers only the repositories chosen for writing")
	assert.Equal(t, writePermissions, gh.mints[1].perms)

	t.Run("a plugin that does not declare the sign-in gets nothing", func(t *testing.T) {
		config := map[string]any{"connection": grant}
		keys, err := inj.Inject(ctx, "alice/unsigned", config, false)
		require.NoError(t, err)
		assert.Empty(t, keys)
		assert.NotContains(t, config, "token")
		assert.Len(t, gh.mints, 2)
	})
	t.Run("a plugin whose rules do not reach GitHub is refused", func(t *testing.T) {
		_, err := inj.Inject(ctx, "alice/offline", map[string]any{"connection": grant}, false)
		require.ErrorContains(t, err, "api.github.com:443")
		assert.Len(t, gh.mints, 2)
	})
	t.Run("the GitHub plugin is unchanged", func(t *testing.T) {
		config := map[string]any{"connection": grant}
		keys, err := inj.Inject(ctx, githubconnect.PluginID, config, false)
		require.NoError(t, err)
		assert.Equal(t, []string{"token"}, keys)
		assert.Equal(t, "ghs_minted", config["token"])
		assert.Equal(t, "marmot-acme", config["app_slug"])
	})
	t.Run("another core plugin is untouched", func(t *testing.T) {
		config := map[string]any{"connection": grant}
		keys, err := inj.Inject(ctx, "postgresql", config, false)
		require.NoError(t, err)
		assert.Empty(t, keys)
		assert.Equal(t, grant, config["connection"])
	})
}
