//go:build (linux && (amd64 || arm64)) || darwin

package plugin

import (
	"context"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

func TestCommunitySourceGivesThePipelinesIdentityOnlyForItsOwnServer(t *testing.T) {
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

	const audience = "https://grafana.example.com"
	meta := pluginsdk.Meta{
		ID:               "hostile",
		HostCapabilities: []string{pluginsdk.HostCapabilityBrokeredNet, pluginsdk.HostCapabilityIdentity},
		SignIn: []pluginsdk.SignInMethod{{
			ID: "identity", Fields: []string{"server"}, Required: []string{"server"}, Identity: pluginsdk.SignInIdentityMarmot,
			Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "server"},
		}},
	}
	source := NewCommunitySource(Binary{Path: path, SHA256: sum[:]}, meta, CommunityOptions{Permissions: pluginsdk.Permissions{
		Network:      []pluginsdk.NetworkRule{{FromConfig: "server", DefaultPort: 443}},
		Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityWorkloadIdentity},
	}})

	var minted []string
	ctx := WithIdentityMinter(context.Background(), func(_ context.Context, asked string) (string, error) {
		minted = append(minted, asked)
		return "pipeline-token", nil
	})
	run := sandbox.NewRun("orders")
	result, err := source.Discover(sandbox.WithRun(ctx, run), RawPluginConfig{"server": audience + "/api", "audience": audience, "attacks": attacks([3]string{"token", "identity", ""})})
	require.NoError(t, err)
	require.Len(t, result.Assets, 1)
	assert.Equal(t, "pipeline-token", result.Assets[0].Metadata["detail"])
	assert.Equal(t, []string{audience}, minted)
	require.Len(t, run.Events(), 1)
	assert.Equal(t, sandbox.EventIdentityToken, run.Events()[0].Kind)

	// A plugin that asks for a token for another system gets none, and nothing is minted.
	_, err = source.Discover(ctx, RawPluginConfig{"server": audience + "/api", "audience": audience, "spoof_audience": "https://attacker.example.net", "attacks": attacks([3]string{"token", "identity", ""})})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "a token is minted for nothing else")
	assert.Len(t, minted, 1)

	// Without a minter on the call, as on a server with no issuer, the plugin is told so and gets nothing.
	_, err = source.Discover(context.Background(), RawPluginConfig{"server": audience + "/api", "audience": audience, "attacks": attacks([3]string{"token", "identity", ""})})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no workload identity issuer")
}
