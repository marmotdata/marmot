// Package signin trades the connections in a pipeline's config for short-lived credentials just before the config reaches its plugin: GitHub connect for the GitHub plugin and for community plugins that declare the github sign-in, and one-click OAuth for community plugins that declare an oauth2 one.
package signin

import (
	"context"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/integrations/oauthconnect"
	"github.com/marmotdata/marmot/internal/plugin"
)

// githubAPIHost and githubAPIPort are where a GitHub token is good, which a community plugin's approved network rules must cover before it is given one.
const (
	githubAPIHost = "api.github.com"
	githubAPIPort = 443
)

// Injector satisfies the scheduler's, the pipeline handler's and the query service's connection injector.
type Injector struct {
	github    *githubconnect.Injector
	oauth     *oauthconnect.Service
	approvals oauthconnect.Approvals
}

// New returns an injector. oauth may be nil on a server without an encryption key, and approvals nil where community plugins are not used; a core plugin's config goes to github alone either way.
func New(github *githubconnect.Injector, oauth *oauthconnect.Service, approvals oauthconnect.Approvals) *Injector {
	return &Injector{github: github, oauth: oauth, approvals: approvals}
}

// Inject sets short-lived credentials in a decrypted, in-memory config and returns the keys it set, for the caller to redact. A core plugin's config is handled exactly as githubconnect.Injector.Inject handles it. A community plugin's is handled only for the sign-ins its approved permissions declare: a github sign-in reuses GitHub connect, limited to the repositories and the read or write access chosen when the pipeline was connected, and only for a plugin whose network rules reach api.github.com; an oauth2 sign-in gets a fresh access token from oauthconnect. The plugin never sees a client secret, a refresh token or a grant.
func (i *Injector) Inject(ctx context.Context, pluginID string, config map[string]any, write bool) ([]string, error) {
	if !plugin.IsCommunityID(pluginID) {
		return i.github.Inject(ctx, pluginID, config, write)
	}
	if config == nil || i.approvals == nil {
		return nil, nil
	}
	perms, err := i.approvals.ApprovedPermissions(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	var set []string
	if perms.HasSignIn(pluginsdk.HostSignInGitHub) {
		if _, ok := config[githubconnect.ConnectionKey]; ok && !perms.Allows(nil, githubAPIHost, githubAPIPort) {
			return nil, fmt.Errorf("plugin %s declares the github sign-in but none of its approved network rules reaches %s:%d, so it is not given a GitHub token", pluginID, githubAPIHost, githubAPIPort)
		}
		keys, err := i.github.InjectConnection(ctx, config, write)
		if err != nil {
			return nil, err
		}
		set = append(set, keys...)
	}
	keys, err := i.oauth.Inject(ctx, pluginID, perms, config)
	if err != nil {
		return nil, err
	}
	return append(set, keys...), nil
}
