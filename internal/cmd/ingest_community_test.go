package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/pkg/config"
)

const communityTestManifest = `schema_version: 1
name: warehouse
description: Catalogs the tables of a warehouse
permissions:
  network:
    - from_config: host
      default_port: 5432
  files:
    - from_config: path
`

// fakeCommunityServer answers as the Marmot server would, from memory.
type fakeCommunityServer struct {
	records   []approvals.Record
	allowed   approvals.Allowances
	confirmed []approvals.AllowanceChange
}

func (f *fakeCommunityServer) approvedCommunity(context.Context) ([]approvals.Record, error) {
	return f.records, nil
}

func (f *fakeCommunityServer) communityAllowances(_ context.Context, pipeline, id string) (approvals.Allowances, error) {
	a := f.allowed
	a.Pipeline, a.PluginID = pipeline, id
	return a, nil
}

func (f *fakeCommunityServer) confirmCommunityAllowances(_ context.Context, _, _ string, change approvals.AllowanceChange) (approvals.Allowances, error) {
	f.confirmed = append(f.confirmed, change)
	for _, h := range change.Hosts {
		f.allowed.Hosts = append(f.allowed.Hosts, approvals.Allowance{Value: h, ConfirmedBy: "me"})
	}
	for _, p := range change.Paths {
		f.allowed.Paths = append(f.allowed.Paths, approvals.Allowance{Value: p, ConfirmedBy: "me"})
	}
	return f.allowed, nil
}

func communityTest(t *testing.T) (*fakeCommunityServer, *plugin.Registry, func() (approvals.MaterialiseEnv, error)) {
	t.Helper()
	if status := plugin.SandboxStatus(); status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox on this machine: %s", status.Reason)
	}
	manifest, err := pluginsdk.ParseManifest([]byte(communityTestManifest))
	require.NoError(t, err)
	const id, digest = "kelp-data/warehouse", "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	server := &fakeCommunityServer{records: []approvals.Record{{ID: id, Version: "0.1.0", Digest: digest, Permissions: manifest.Permissions, Enabled: true}}}
	registry := plugin.NewRegistry()
	registry.Replace(pluginsdk.Meta{ID: id}, plugin.NewCommunitySource(plugin.Binary{}, pluginsdk.Meta{ID: id}, plugin.CommunityOptions{}))
	installedDigests[id] = digest
	t.Cleanup(func() { delete(installedDigests, id) })
	return server, registry, builtInEnv(t)
}

// builtInEnv is this machine's settings with every plugins.community setting unset, and no verifier, since the approved version is installed already and nothing is installed.
func builtInEnv(t *testing.T) func() (approvals.MaterialiseEnv, error) {
	t.Helper()
	options, err := approvals.CommunityOptions(config.CommunityPluginsConfig{AllowPrivateHosts: true})
	require.NoError(t, err)
	return func() (approvals.MaterialiseEnv, error) { return approvals.MaterialiseEnv{Options: options}, nil }
}

func noTerminal(t *testing.T) {
	t.Helper()
	saved := communityPrompt
	communityPrompt = func(string) (bool, bool) { return false, false }
	t.Cleanup(func() { communityPrompt = saved })
}

func TestIngestCommunityRunWithoutATerminal(t *testing.T) {
	server, registry, env := communityTest(t)
	noTerminal(t)
	path := filepath.Join(t.TempDir(), "orders.txt")
	require.NoError(t, os.WriteFile(path, []byte("orders"), 0o600))
	cfg := plugin.RawPluginConfig{"path": path}

	t.Run("an unapproved plugin fails with the command that approves it", func(t *testing.T) {
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "orders", "someone/else", nil, communityAllow{})
		require.ErrorContains(t, err, "marmot plugins install someone/else")
	})

	t.Run("an unallowed path fails before the plugin starts, with the flag and the pipeline file line", func(t *testing.T) {
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", cfg, communityAllow{})
		var approval *sandbox.ApprovalError
		require.ErrorAs(t, err, &approval)
		assert.Contains(t, err.Error(), "Pipeline orders needs approval to read "+path)
		assert.Contains(t, err.Error(), "--allow-path "+path)
		assert.Contains(t, err.Error(), `allow: {paths: ["`+path+`"]}`)
		assert.Empty(t, server.confirmed, "nothing is saved")
	})

	t.Run("an unallowed private endpoint fails with the flag and the pipeline file line", func(t *testing.T) {
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", plugin.RawPluginConfig{"host": "127.0.0.1"}, communityAllow{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Pipeline orders needs approval to connect to 127.0.0.1:5432")
		assert.Contains(t, err.Error(), "--allow-host 127.0.0.1:5432")
		assert.Contains(t, err.Error(), `allow: {hosts: ["127.0.0.1:5432"]}`)
	})

	t.Run("an allowance for something else does not cover it", func(t *testing.T) {
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", cfg, communityAllow{paths: []string{"/somewhere/else"}, hosts: []string{"127.0.0.1:5432"}})
		require.ErrorContains(t, err, "needs approval to read "+path)
		assert.Empty(t, server.confirmed)
	})

	t.Run("--allow-path allows it and saves it", func(t *testing.T) {
		ctx, err := prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", cfg, communityAllow{paths: []string{path}})
		require.NoError(t, err)
		require.Len(t, server.confirmed, 1)
		assert.Equal(t, []string{path}, server.confirmed[0].Paths)
		run := sandbox.RunFrom(ctx)
		require.NotNil(t, run)
		assert.Equal(t, []string{path}, run.AllowedPaths)

		_, err = prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", cfg, communityAllow{})
		require.NoError(t, err, "once saved, it is not asked again")
		assert.Len(t, server.confirmed, 1)
	})

	t.Run("a saved allowance is not used once the setting names another path", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "other.txt")
		require.NoError(t, os.WriteFile(other, []byte("other"), 0o600))
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", plugin.RawPluginConfig{"path": other}, communityAllow{})
		require.ErrorContains(t, err, "needs approval to read "+other)
	})

	t.Run("--yes allows exactly what the settings name", func(t *testing.T) {
		server.confirmed = nil
		ctx, err := prepareCommunityRun(context.Background(), server, registry, env, "local", "kelp-data/warehouse", plugin.RawPluginConfig{"host": "127.0.0.1"}, communityAllow{all: true})
		require.NoError(t, err)
		require.Len(t, server.confirmed, 1)
		assert.Equal(t, []string{"127.0.0.1:5432"}, server.confirmed[0].Hosts)
		assert.Empty(t, server.confirmed[0].Paths)
		assert.Equal(t, []string{"127.0.0.1:5432"}, sandbox.RunFrom(ctx).AllowedPrivateHosts)
	})

	t.Run("a public endpoint needs no allowance", func(t *testing.T) {
		server.confirmed = nil
		_, err := prepareCommunityRun(context.Background(), server, registry, env, "public", "kelp-data/warehouse", plugin.RawPluginConfig{"host": "8.8.8.8"}, communityAllow{})
		require.NoError(t, err)
		assert.Empty(t, server.confirmed)
	})
}

func TestIngestCommunityRunAsksOnATerminal(t *testing.T) {
	server, registry, env := communityTest(t)
	path := filepath.Join(t.TempDir(), "orders.txt")
	require.NoError(t, os.WriteFile(path, []byte("orders"), 0o600))
	saved := communityPrompt
	t.Cleanup(func() { communityPrompt = saved })

	var asked []string
	communityPrompt = func(q string) (bool, bool) { asked = append(asked, q); return false, true }
	_, err := prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", plugin.RawPluginConfig{"path": path, "host": "127.0.0.1"}, communityAllow{})
	require.Error(t, err)
	require.Len(t, asked, 1, "everything is asked about once")
	assert.Contains(t, asked[0], "connect to 127.0.0.1:5432 and read "+path)
	assert.Empty(t, server.confirmed, "a no saves nothing")

	communityPrompt = func(string) (bool, bool) { return true, true }
	_, err = prepareCommunityRun(context.Background(), server, registry, env, "orders", "kelp-data/warehouse", plugin.RawPluginConfig{"path": path, "host": "127.0.0.1"}, communityAllow{})
	require.NoError(t, err)
	require.Len(t, server.confirmed, 1)
	assert.Equal(t, []string{"127.0.0.1:5432"}, server.confirmed[0].Hosts)
	assert.Equal(t, []string{path}, server.confirmed[0].Paths)
}

// Without a working sandbox a community plugin is refused before anything is asked of the server, with an exit code of its own so a Kubernetes Job can stop retrying on the same nodes.
func TestIngestCommunityRunWithoutASandbox(t *testing.T) {
	saved := sandboxStatus
	sandboxStatus = func() sandbox.Status {
		return sandbox.Status{Level: sandbox.LevelUnavailable, Reason: "the plugin sandbox failed its self-test on this machine"}
	}
	t.Cleanup(func() { sandboxStatus = saved })
	server := &fakeCommunityServer{}
	_, err := prepareCommunityRun(context.Background(), server, plugin.NewRegistry(), builtInEnv(t), "warehouse", "kelp-data/warehouse", plugin.RawPluginConfig{}, communityAllow{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "self-test")
	assert.Equal(t, ExitSandboxUnavailable, ExitCode(err))
	assert.Empty(t, server.confirmed)
}
