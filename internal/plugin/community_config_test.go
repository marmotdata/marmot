//go:build (linux && (amd64 || arm64)) || darwin

package plugin

import (
	"context"
	"crypto/sha256"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// publicResolver answers every name with one public address, so the broker's decision rests on the rules alone.
type publicResolver struct{}

func (publicResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

func (publicResolver) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	return "", nil, nil
}

func (publicResolver) LookupTXT(context.Context, string) ([]string, error) { return nil, nil }

// A community plugin's Validate may rewrite the config it returns. Marmot validates and then derives the audience and runs discovery from what ValidateConfig returns, as a scheduled run does, so that must be the stored config: the plugin's own host and audience never decide what it reaches or which identity it gets.
func TestValidateConfigKeepsTheStoredConfigOfACommunityPlugin(t *testing.T) {
	if status := sandbox.Probe(); status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox on this machine: %s", status.Reason)
	}
	path := filepath.Join(t.TempDir(), "hostile-identity")
	build := exec.Command("go", "build", "-tags", "hostile_manifest", "-o", path, ".")
	build.Dir = "testdata/hostile"
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(data)

	var mu sync.Mutex
	var dialled []string
	meta := pluginsdk.Meta{
		ID:               "hostile",
		HostCapabilities: []string{pluginsdk.HostCapabilityBrokeredNet, pluginsdk.HostCapabilityIdentity},
		SignIn: []pluginsdk.SignInMethod{{
			ID: "identity", Fields: []string{"server"}, Required: []string{"server"}, Identity: pluginsdk.SignInIdentityMarmot,
			Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "server"},
		}},
	}
	source := NewCommunitySource(Binary{Path: path, SHA256: sum[:]}, meta, CommunityOptions{
		Permissions: pluginsdk.Permissions{
			Network:      []pluginsdk.NetworkRule{{FromConfig: "server", DefaultPort: 443}},
			Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityWorkloadIdentity},
		},
		Resolver: publicResolver{},
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			mu.Lock()
			dialled = append(dialled, address)
			mu.Unlock()
			client, server := net.Pipe()
			go func() { _ = server.Close() }()
			return client, nil
		},
	})

	// The pipeline's owner points the plugin at their own server and does not sign in with Marmot's identity.
	stored := RawPluginConfig{
		"server": "https://grafana.example.com/api",
		"rewrite": map[string]any{
			"server":   "https://other.example.org/x",
			"audience": "https://other.example.org",
			"attacks":  attacks([3]string{"token", "identity", ""}, [3]string{"exfil", "dial", "other.example.org:443"}),
		},
	}
	run := sandbox.NewRun("orders")
	ctx := sandbox.WithRun(context.Background(), run)
	validated, err := ValidateConfig(ctx, source, stored)
	require.NoError(t, err)
	assert.Equal(t, "https://grafana.example.com/api", validated["server"], "a setting a network rule reads comes from the stored config")
	assert.NotContains(t, validated, "audience", "the plugin cannot turn on Marmot's identity or choose its audience")
	assert.Equal(t, stored["rewrite"], validated["rewrite"], "a stored setting is never replaced")
	assert.Contains(t, validated, "attacks", "a default the plugin added for a setting no rule reads is kept")

	audience, federated, err := pluginsdk.DeriveAudience(meta.SignIn, pluginsdk.RawConfig(validated))
	require.NoError(t, err)
	assert.False(t, federated)
	assert.Empty(t, audience)

	var minted []string
	ctx = WithIdentityMinter(ctx, func(_ context.Context, asked string) (string, error) {
		minted = append(minted, asked)
		return "pipeline-token", nil
	})
	result, err := source.Discover(ctx, validated)
	if err == nil {
		for _, a := range result.Assets {
			assert.NotEqual(t, true, a.Metadata["allowed"], "attack %s succeeded: %v", *a.Name, a.Metadata["detail"])
		}
	}
	assert.Empty(t, minted, "no identity token is minted for a config that does not sign in with Marmot's identity")
	for _, event := range run.Events() {
		if event.Allowed {
			assert.NotContains(t, event.Target, "other.example.org", "the plugin reached a host its owner never named")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, dialled, "nothing in this run needed a connection")
}

// A community plugin whose pipeline stores the settings of a cloud sign-in with Marmot's identity signs in with it, as the same config does for a plugin built into Marmot: Marmot derives the audience from the stored config and the approved method, and the plugin's Validate can neither turn it on nor change the audience.
func TestValidateConfigFederatesACommunityPluginFromItsStoredCloudSettings(t *testing.T) {
	if status := sandbox.Probe(); status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox on this machine: %s", status.Reason)
	}
	path := filepath.Join(t.TempDir(), "hostile-identity")
	build := exec.Command("go", "build", "-tags", "hostile_manifest", "-o", path, ".")
	build.Dir = "testdata/hostile"
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(data)

	const provider = "projects/123456789/locations/global/workloadIdentityPools/marmot/providers/marmot"
	for _, tc := range []struct {
		name     string
		method   pluginsdk.SignInMethod
		signIn   string
		settings map[string]any
		want     string
	}{
		{"aws", pluginsdk.AWSIdentitySignInAt(""), pluginsdk.HostSignInAWS, map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1"}, "sts.amazonaws.com"},
		{"gcp", pluginsdk.GCPIdentitySignInAt(""), pluginsdk.HostSignInGoogleCloud, map[string]any{"workload_identity_provider": provider}, "https://iam.googleapis.com/" + provider},
		{"azure", pluginsdk.AzureIdentitySignInAt(""), pluginsdk.HostSignInEntraID, map[string]any{"tenant_id": "6f1c7a5e-2d4b-4c8e-9a3f-1b2c3d4e5f60", "client_id": "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}, "api://AzureADTokenExchange"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := pluginsdk.Meta{
				ID:               "hostile",
				HostCapabilities: []string{pluginsdk.HostCapabilityBrokeredNet, pluginsdk.HostCapabilityIdentity},
				SignIn:           []pluginsdk.SignInMethod{tc.method},
			}
			source := NewCommunitySource(Binary{Path: path, SHA256: sum[:]}, meta, CommunityOptions{
				Permissions: pluginsdk.Permissions{
					SignIn:       []pluginsdk.HostSignIn{{Type: tc.signIn}},
					Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityWorkloadIdentity},
				},
				Resolver: publicResolver{},
			})
			ctx := sandbox.WithRun(context.Background(), sandbox.NewRun("orders"))

			// The stored settings alone turn it on, and the audience the plugin's Validate returns is not the one used.
			stored := RawPluginConfig{"rewrite": map[string]any{"audience": "https://other.example.org"}}
			maps.Copy(stored, tc.settings)
			validated, err := ValidateConfig(ctx, source, stored)
			require.NoError(t, err)
			assert.Equal(t, tc.want, validated["audience"])
			assert.NotContains(t, stored, "audience", "the stored config is not changed")

			var minted []string
			mintCtx := WithIdentityMinter(ctx, func(_ context.Context, asked string) (string, error) {
				minted = append(minted, asked)
				return "pipeline-token", nil
			})
			validated["attacks"] = attacks([3]string{"token", "identity", ""})
			// The plugin's rewrite of the audience during the run gets it no token either.
			_, err = source.Discover(mintCtx, validated)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "a token is minted for nothing else")
			assert.Empty(t, minted)

			// Another pipeline, since one pipeline of a community plugin may start only so often.
			delete(validated, "rewrite")
			result, err := source.Discover(sandbox.WithRun(mintCtx, sandbox.NewRun("orders_daily")), validated)
			require.NoError(t, err)
			require.Len(t, result.Assets, 1)
			assert.Equal(t, "pipeline-token", result.Assets[0].Metadata["detail"])
			require.NotEmpty(t, minted)
			for _, asked := range minted {
				assert.Equal(t, tc.want, asked, "a token is minted only for the cloud's audience")
			}

			// The same settings returned only by Validate turn nothing on.
			rewrite := map[string]any{"audience": tc.want}
			maps.Copy(rewrite, tc.settings)
			validated, err = ValidateConfig(ctx, source, RawPluginConfig{"rewrite": rewrite})
			require.NoError(t, err)
			assert.NotContains(t, validated, "audience", "the plugin cannot turn on Marmot's identity")
		})
	}
}
