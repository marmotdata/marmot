package sandbox

import (
	"context"
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// bearerSignIn is the sign-in of a plugin that presents Marmot's token to the server its "server" setting names.
var bearerSignIn = []pluginsdk.SignInMethod{{
	ID: "identity", Fields: []string{"server"}, Required: []string{"server"}, Identity: pluginsdk.SignInIdentityMarmot,
	Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "server"},
}}

type mintLog struct{ audiences []string }

func (m *mintLog) mint(_ context.Context, audience string) (string, error) {
	m.audiences = append(m.audiences, audience)
	return "token-for-" + audience, nil
}

func TestIdentityHandlerMintsOnlyForThePipelinesOwnServer(t *testing.T) {
	const audience = "https://grafana.example.com"
	approved := pluginsdk.Permissions{
		Network:      []pluginsdk.NetworkRule{{FromConfig: "server", DefaultPort: 443}},
		Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityWorkloadIdentity},
	}
	config := pluginsdk.RawConfig{"server": "https://grafana.example.com/api", "audience": audience}
	newHandler := func(change func(*IdentityConfig)) (pluginsdk.IdentityHandler, *mintLog, *Run) {
		log, run := &mintLog{}, NewRun("orders")
		cfg := IdentityConfig{Permissions: approved, SignIn: bearerSignIn, Config: config, Run: run, Mint: log.mint}
		if change != nil {
			change(&cfg)
		}
		return NewIdentityHandler(cfg), log, run
	}
	ctx := context.Background()

	t.Run("the audience derived from the pipeline's config", func(t *testing.T) {
		handler, log, run := newHandler(nil)
		token, err := handler(ctx, audience)
		require.NoError(t, err)
		assert.Equal(t, "token-for-"+audience, token)
		assert.Equal(t, []string{audience}, log.audiences)
		events := run.Events()
		require.Len(t, events, 1)
		assert.Equal(t, EventIdentityToken, events[0].Kind)
		assert.Equal(t, audience, events[0].Target)
		assert.True(t, events[0].Allowed)
	})

	refusals := map[string]struct {
		asked  string
		change func(*IdentityConfig)
		want   string
	}{
		"another audience":               {asked: "https://attacker.example.net", want: "pipeline orders signs in to https://grafana.example.com, and a token is minted for nothing else"},
		"another port of the server":     {asked: "https://grafana.example.com:8443", want: "a token is minted for nothing else"},
		"a cloud's audience":             {asked: "sts.amazonaws.com", want: "a token is minted for nothing else"},
		"an audience with a NUL":         {asked: "https://grafana.example.com\x00.attacker.net", want: "a token is minted for nothing else"},
		"a plugin not approved for it":   {asked: audience, change: func(c *IdentityConfig) { c.Permissions.Capabilities = nil }, want: `adds "workload_identity" to permissions.capabilities`},
		"a config that does not sign in": {asked: audience, change: func(c *IdentityConfig) { c.Config = pluginsdk.RawConfig{"server": "https://grafana.example.com"} }, want: "does not sign in with Marmot's identity"},
		"a server no rule covers": {asked: audience, change: func(c *IdentityConfig) {
			c.Permissions.Network = []pluginsdk.NetworkRule{{Host: "api.example.com", Port: 443}}
		}, want: `adds "- {host: grafana.example.com, port: 443}" to permissions.network`},
		"a server only any_public_host covers": {asked: audience, change: func(c *IdentityConfig) {
			c.Permissions.Network = []pluginsdk.NetworkRule{{AnyPublicHost: true}}
		}, want: `adds "- {host: grafana.example.com, port: 443}" to permissions.network`},
		"a config audience the plugin's sign-in does not give": {asked: "https://attacker.example.net", change: func(c *IdentityConfig) {
			c.Config = pluginsdk.RawConfig{"server": "https://grafana.example.com", "audience": "https://attacker.example.net"}
		}, want: "a token is minted for nothing else"},
		"a plain http server": {asked: "http://grafana.example.com", change: func(c *IdentityConfig) {
			c.Config = pluginsdk.RawConfig{"server": "http://grafana.example.com", "audience": "http://grafana.example.com"}
			c.Permissions.Network = []pluginsdk.NetworkRule{{FromConfig: "server", DefaultPort: 80}}
		}, want: "does not name a server"},
		"a host without an issuer": {asked: audience, change: func(c *IdentityConfig) { c.Mint = nil }, want: "no workload identity issuer"},
	}
	for name, c := range refusals {
		t.Run(name, func(t *testing.T) {
			handler, log, run := newHandler(c.change)
			_, err := handler(ctx, c.asked)
			require.Error(t, err)
			assert.Equal(t, codes.PermissionDenied, status.Code(err))
			assert.Contains(t, err.Error(), c.want)
			assert.Empty(t, log.audiences, "nothing may be minted for a refused request")
			events := run.Events()
			require.Len(t, events, 1)
			assert.Equal(t, EventIdentityToken, events[0].Kind)
			assert.False(t, events[0].Allowed)
		})
	}

	t.Run("no more tokens than one run may ask for", func(t *testing.T) {
		handler, log, run := newHandler(func(c *IdentityConfig) { c.Run.Limits = RunLimits{IdentityTokens: 2} })
		for range 2 {
			_, err := handler(ctx, audience)
			require.NoError(t, err)
		}
		_, err := handler(ctx, audience)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "the most one run may ask for")
		assert.Len(t, log.audiences, 2)
		assert.Len(t, run.Events(), 3)
	})

	t.Run("a failing issuer", func(t *testing.T) {
		handler, _, run := newHandler(func(c *IdentityConfig) {
			c.Mint = func(context.Context, string) (string, error) { return "", errors.New("signing key unavailable") }
		})
		_, err := handler(ctx, audience)
		require.Error(t, err)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.False(t, run.Events()[0].Allowed)
	})
}

func TestIdentityHandlerNeedsTheCloudsTokenServiceToBeReachable(t *testing.T) {
	ctx := context.Background()
	identity := []pluginsdk.Capability{pluginsdk.CapabilityWorkloadIdentity}
	const provider = "projects/123456789012/locations/global/workloadIdentityPools/marmot/providers/marmot"
	for name, c := range map[string]struct {
		signIn   []pluginsdk.SignInMethod
		config   pluginsdk.RawConfig
		audience string
		allowed  pluginsdk.Permissions
		missing  string
	}{
		"aws": {
			signIn:   []pluginsdk.SignInMethod{pluginsdk.AWSIdentitySignIn()},
			config:   pluginsdk.RawConfig{"credentials": map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1"}, "audience": "sts.amazonaws.com"},
			audience: "sts.amazonaws.com",
			allowed:  pluginsdk.Permissions{SignIn: []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInAWS}}},
			missing:  `adds "- {type: aws}" to permissions.sign_in`,
		},
		"gcp": {
			signIn:   []pluginsdk.SignInMethod{pluginsdk.GCPIdentitySignIn()},
			config:   pluginsdk.RawConfig{"credentials": map[string]any{"workload_identity_provider": provider}, "audience": "//iam.googleapis.com/" + provider},
			audience: "//iam.googleapis.com/" + provider,
			allowed:  pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "sts.googleapis.com", Port: 443}}},
			missing:  `adds "- {host: sts.googleapis.com, port: 443}" to permissions.network`,
		},
		"azure": {
			signIn:   []pluginsdk.SignInMethod{pluginsdk.AzureIdentitySignIn()},
			config:   pluginsdk.RawConfig{"credentials": map[string]any{"tenant_id": "11111111-2222-3333-4444-555555555555", "client_id": "66666666-7777-8888-9999-000000000000"}, "audience": "api://AzureADTokenExchange"},
			audience: "api://AzureADTokenExchange",
			allowed:  pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "login.microsoftonline.com", Port: 443}}},
			missing:  `adds "- {host: login.microsoftonline.com, port: 443}" to permissions.network`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			derived, federated, err := pluginsdk.DeriveAudience(c.signIn, c.config)
			require.NoError(t, err)
			require.True(t, federated)
			require.Equal(t, c.audience, derived, "the test's audience is the one the SDK derives")

			log := &mintLog{}
			without := NewIdentityHandler(IdentityConfig{Permissions: pluginsdk.Permissions{Capabilities: identity}, SignIn: c.signIn, Config: c.config, Mint: log.mint})
			_, err = without(ctx, c.audience)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.missing)
			assert.Empty(t, log.audiences)

			c.allowed.Capabilities = identity
			with := NewIdentityHandler(IdentityConfig{Permissions: c.allowed, SignIn: c.signIn, Config: c.config, Mint: log.mint})
			token, err := with(ctx, c.audience)
			require.NoError(t, err)
			assert.Equal(t, "token-for-"+c.audience, token)
		})
	}
}
