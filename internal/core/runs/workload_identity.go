package runs

import (
	"context"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/plugin"
)

// IdentityMinter mints workload identity tokens for a pipeline whose
// plugin config signs in with Marmot's identity. *workloadidentity.Issuer
// satisfies it.
type IdentityMinter interface {
	Mint(ctx context.Context, c workloadidentity.Claims) (string, error)
}

// ErrNoIssuer is returned for a config that signs in with Marmot's
// identity on a server that has no issuer to mint with.
var ErrNoIssuer = fmt.Errorf("this source signs in with Marmot's identity, but this server has no workload identity issuer: set server.root_url to its https address and server.encryption_key")

// WithPipelineIdentity gives a config that signs in with Marmot's identity
// the means to mint the pipeline's tokens: a minter on the context that the
// plugin SDK, or the host for a plugin compiled in, calls before the call
// and again while it runs. Every call path goes through it, so a run, a
// connection test, a query and a tool call each mint for what they are.
// A config that does not federate gets the context back unchanged. One
// that does has its audience derived and written into config in place, so
// config must be the very map the plugin is called with, and the minter
// mints for that audience only. It is refused when the audience cannot be
// derived or the server has no issuer. Actor names who the call is made
// for, for the mint audit.
func WithPipelineIdentity(ctx context.Context, identity IdentityMinter, schedule *Schedule, config plugin.RawPluginConfig, operation, actor string) (context.Context, error) {
	if !pluginsdk.Federated(pluginsdk.RawConfig(config)) {
		return ctx, nil
	}
	audience, err := plugin.BindIdentityAudience(schedule.PluginID, config)
	if err != nil {
		return ctx, err
	}
	if identity == nil {
		return ctx, ErrNoIssuer
	}
	return plugin.WithIdentityMinter(ctx, plugin.OnlyAudience(PipelineMinter(identity, schedule, operation, actor), audience)), nil
}

// PipelineMinter mints tokens for one pipeline: its subject in the
// server's form, the name and id alongside, and the operation the token is
// for.
func PipelineMinter(identity IdentityMinter, schedule *Schedule, operation, actor string) pluginsdk.IdentityMinter {
	return func(ctx context.Context, audience string) (string, error) {
		return identity.Mint(ctx, workloadidentity.Claims{
			Kind:       workloadidentity.KindPipeline,
			Pipeline:   schedule.Name,
			PipelineID: schedule.ID,
			Operation:  operation,
			Audience:   audience,
			Actor:      actor,
		})
	}
}

// PipelineIdentity is what a system must trust to accept a pipeline's
// tokens: Marmot's issuer and the key set URL it publishes, the pipeline's
// subject, and, for a config that signs in with Marmot's identity, the
// audience the host derives for it.
type PipelineIdentity struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
	// Subject is empty for a pipeline not yet saved on a server that names
	// pipelines by id.
	Subject  string `json:"subject"`
	Audience string `json:"audience,omitempty"`
} // @name PipelineIdentity
