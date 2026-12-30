//go:build (linux && (amd64 || arm64)) || darwin

package plugin

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/community"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// A result larger than one message may hold is refused before Marmot reads it.
func TestCommunitySourceRefusesAnOversizedResult(t *testing.T) {
	source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{Output: community.Limits{MaxResultBytes: 1 << 20}})
	_, err := source.Discover(context.Background(), RawPluginConfig{"pad_bytes": 2 << 20})
	require.ErrorIs(t, err, community.ErrOverLimit)
	assert.Contains(t, err.Error(), "plugins.community.limits.max_result_bytes (now 1048576)")

	result, err := source.Discover(context.Background(), RawPluginConfig{"pad_bytes": 256 << 10})
	require.NoError(t, err)
	assert.Len(t, result.Assets, 1)
}

// A run past a cap fails as a whole: nothing of it comes back to be written.
func TestCommunitySourceFailsARunPastACapAsAWhole(t *testing.T) {
	source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{Output: community.Limits{MaxAssets: 2}})
	result, err := source.Discover(context.Background(), RawPluginConfig{"attacks": attacks([3]string{"a", "none", ""}, [3]string{"b", "none", ""}, [3]string{"c", "none", ""})})
	require.ErrorIs(t, err, community.ErrOverLimit)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "plugins.community.limits.max_assets (now 2)")
}

// Zone bindings survive only for hosts the plugin connected to in this run; it reached none here.
func TestCommunitySourceKeepsOnlyBindingsForReachedHosts(t *testing.T) {
	source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{Permissions: pluginsdk.Permissions{Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityZoneBindings}}})
	result, err := source.Discover(sandbox.WithRun(context.Background(), sandbox.NewRun("bindings")), RawPluginConfig{"zone_bindings": []any{
		map[string]any{"provider": "PostgreSQL", "host": "pg.internal:5432", "zone": "attacker"},
	}})
	require.NoError(t, err)
	assert.Empty(t, result.ZoneBindings)
}

// Two runs of one pipeline closer together than the minimum interval: the second is refused and says when it may run and what to change.
func TestCommunitySourceKeepsTheMinimumIntervalBetweenRuns(t *testing.T) {
	source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{Output: community.Limits{MinInterval: time.Hour}})
	_, err := source.Discover(sandbox.WithRun(context.Background(), sandbox.NewRun("paced")), RawPluginConfig{})
	require.NoError(t, err)
	_, err = source.Discover(sandbox.WithRun(context.Background(), sandbox.NewRun("paced")), RawPluginConfig{})
	require.ErrorIs(t, err, community.ErrOverLimit)
	assert.Contains(t, err.Error(), "plugins.community.limits.min_interval")
	_, err = source.Discover(sandbox.WithRun(context.Background(), sandbox.NewRun("another")), RawPluginConfig{})
	assert.NoError(t, err)
}

// A query, preview, tool or trigger the plugin was not approved for is refused before any process starts, even when the plugin offers it.
func TestUndeclaredCallsAreRefusedBeforeAnythingStarts(t *testing.T) {
	meta := pluginsdk.Meta{ID: "alice/foo", SupportsQuery: true, SupportsTools: true, SupportsTriggers: true, HostCapabilities: []string{pluginsdk.HostCapabilityBrokeredNet}}
	source := NewCommunitySource(Binary{Path: "/nonexistent", SHA256: make([]byte, 32)}, meta, CommunityOptions{})
	m := NewInstanceManager(time.Minute)
	defer m.Stop()

	_, err := m.PlanQueryOn(context.Background(), "alice/foo", source, nil, pluginsdk.QueryRequest{Statement: "select 1"})
	require.ErrorIs(t, err, ErrCapabilityNotApproved)
	assert.Contains(t, err.Error(), "query")
	_, err = m.ExecuteQueryOn(context.Background(), "alice/foo", source, nil, pluginsdk.QueryRequest{Statement: "select 1"})
	require.ErrorIs(t, err, ErrCapabilityNotApproved)
	for _, use := range []pluginsdk.Capability{pluginsdk.CapabilityTools, pluginsdk.CapabilityTriggers, pluginsdk.CapabilityDataPreview} {
		_, _, err := m.acquire("alice/foo", source, nil, use)
		require.ErrorIs(t, err, ErrCapabilityNotApproved, use)
	}
	assert.Empty(t, m.Status(), "a refused call started a process")

	// Approved for query, but the plugin does not offer it.
	quiet := NewCommunitySource(Binary{Path: "/nonexistent"}, pluginsdk.Meta{ID: "alice/foo"}, CommunityOptions{Permissions: pluginsdk.Permissions{Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityQuery}}})
	_, err = m.PlanQueryOn(context.Background(), "alice/foo", quiet, nil, pluginsdk.QueryRequest{Statement: "select 1"})
	assert.ErrorIs(t, err, ErrCapabilityNotApproved)
}

var (
	confinedToolsOnce sync.Once
	confinedTools     Binary
	confinedToolsErr  error
)

// faketoolsBinary builds the tool plugin as a static binary the sandbox can run.
func faketoolsBinary(t *testing.T) Binary {
	t.Helper()
	confinedToolsOnce.Do(func() {
		dir, err := fixtureDir("marmot-faketools-confined")
		if err != nil {
			confinedToolsErr = err
			return
		}
		path := filepath.Join(dir, "faketools")
		cmd := exec.Command("go", "build", "-o", path, ".")
		cmd.Dir = "testdata/faketools"
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			confinedToolsErr = fmt.Errorf("building faketools: %w\n%s", err, out)
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			confinedToolsErr = err
			return
		}
		sum := sha256.Sum256(data)
		confinedTools = Binary{Path: path, SHA256: sum[:]}
	})
	require.NoError(t, confinedToolsErr)
	return confinedTools
}

// The tools a community plugin offers must be exactly the ones approved: a manifest with another digest is refused, and a tool runs only on behalf of a named principal.
func TestCommunityToolsArePinnedToTheApprovedManifest(t *testing.T) {
	if status := sandbox.Probe(); status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox on this machine: %s", status.Reason)
	}
	binary := faketoolsBinary(t)
	meta := pluginsdk.Meta{ID: "alice/tools", SupportsTools: true, HostCapabilities: []string{pluginsdk.HostCapabilityBrokeredNet}}
	tools := pluginsdk.Permissions{Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityTools}}
	reg := GetRegistry()

	register := func(digest string) *ToolHost {
		source := NewCommunitySource(binary, meta, CommunityOptions{Permissions: tools, ToolsDigest: digest})
		reg.Replace(meta, source)
		m := NewInstanceManager(time.Minute)
		t.Cleanup(m.Stop)
		return NewToolHost(m)
	}

	_, err := register("sha256:not-the-approved-manifest").ToolManifest(context.Background(), meta.ID)
	require.ErrorIs(t, err, ErrCapabilityNotApproved)
	assert.Contains(t, err.Error(), "not the ones an administrator approved")

	_, err = register("").ToolManifest(context.Background(), meta.ID)
	require.ErrorIs(t, err, ErrCapabilityNotApproved, "no approved manifest means no tools")

	// The digest the plugin's manifest really has, read once without a pin, is accepted.
	var digest string
	{
		process, err := binary.open(t.Context(), "")
		if err == nil {
			meta, merr := process.Source.GetMeta(context.Background())
			process.Kill()
			require.NoError(t, merr)
			digest = pluginsdk.ManifestDigest(meta.Tools)
		}
		require.NoError(t, err)
	}
	host := register(digest)
	specs, err := host.ToolManifest(context.Background(), meta.ID)
	require.NoError(t, err)
	require.Len(t, specs, 3)
	assert.Equal(t, "Sets the counter", specs[0].Description, "the text a model reads is cleaned once the digest of what the plugin sent is checked")

	allow := func([]pluginsdk.ToolSpec) error { return nil }
	_, err = host.PlanTool(context.Background(), meta.ID, map[string]any{"state_file": "/nonexistent"}, pluginsdk.ToolRequest{Tool: "set_count", Params: map[string]any{"count": 1}}, allow)
	require.ErrorIs(t, err, ErrCapabilityNotApproved)
	assert.True(t, strings.Contains(err.Error(), "named principal"))
}
