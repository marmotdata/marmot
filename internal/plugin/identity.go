package plugin

import (
	"context"
	"errors"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/plugin/community"
)

// Marmot identity tokens for plugin calls.
//
// A config that signs in with Marmot's identity carries an audience, and
// the host mints a token for it before each call and keeps it fresh while
// the call runs. The audience is the host's to decide: BindIdentityAudience
// derives it from the plugin's sign-in methods and writes it into the very
// config the plugin is called with, and OnlyAudience keeps the minter from
// minting for any other, so a config pointed at someone else's server never
// yields a token ours would accept.

type identityMinterKey struct{}

// WithIdentityMinter attaches the minter for a call's identity tokens. The
// plugin SDK reads it for a plugin process; a host that runs plugins in
// process reads it back with IdentityMinterFrom. Use it wherever
// pluginsdk.WithIdentityMinter would be used.
func WithIdentityMinter(ctx context.Context, mint pluginsdk.IdentityMinter) context.Context {
	ctx = pluginsdk.WithIdentityMinter(ctx, mint)
	return context.WithValue(ctx, identityMinterKey{}, mint)
}

// IdentityMinterFrom returns the minter WithIdentityMinter attached.
func IdentityMinterFrom(ctx context.Context) (pluginsdk.IdentityMinter, bool) {
	mint, ok := ctx.Value(identityMinterKey{}).(pluginsdk.IdentityMinter)
	return mint, ok && mint != nil
}

// ErrAudienceNotBound is returned when a plugin asks for a token for an
// audience other than the one the host bound its config to.
var ErrAudienceNotBound = errors.New("the plugin asked for a Marmot identity token for another audience than the one Marmot bound its config to")

// BindIdentityAudience derives the audience a federated config is minted
// for from its plugin's sign-in methods (pluginsdk.DeriveAudience), writes
// it into config over whatever the config said, and returns it. It returns
// "" for a config that does not federate. A config that holds the settings
// of a cloud sign-in with Marmot's identity federates without saying so in
// "audience" (community.FederatedAudience), as a community plugin's stored
// config does. Call it on the very config the plugin is called with, before
// minting.
func BindIdentityAudience(pluginID string, config RawPluginConfig) (string, error) {
	var methods []pluginsdk.SignInMethod
	if entry, err := GetRegistry().Get(pluginID); err == nil {
		methods = entry.Meta.SignIn
	}
	if audience, ok := community.FederatedAudience(config, methods); ok {
		pluginsdk.SetAudience(pluginsdk.RawConfig(config), audience)
		return audience, nil
	}
	audience, federated, err := pluginsdk.DeriveAudience(methods, pluginsdk.RawConfig(config))
	if err != nil || !federated {
		return "", err
	}
	pluginsdk.SetAudience(pluginsdk.RawConfig(config), audience)
	return audience, nil
}

// OnlyAudience narrows a minter to one audience, so a plugin that rewrites
// its config during a call still cannot obtain a token for another.
func OnlyAudience(mint pluginsdk.IdentityMinter, audience string) pluginsdk.IdentityMinter {
	return func(ctx context.Context, requested string) (string, error) {
		if requested != audience {
			return "", ErrAudienceNotBound
		}
		return mint(ctx, audience)
	}
}
