//go:build (linux && (amd64 || arm64)) || darwin

package plugin

import (
	"context"
	"crypto/sha256"
	"fmt"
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

var (
	hostileOnce   sync.Once
	hostileBinary Binary
	hostileErr    error
)

// hostilePlugin builds the plugin that tries to leave the sandbox, once per test binary.
func hostilePlugin(t *testing.T) Binary {
	t.Helper()
	if status := sandbox.Probe(); status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox on this machine: %s", status.Reason)
	}
	hostileOnce.Do(func() {
		dir, err := os.MkdirTemp("", "marmot-hostile")
		if err != nil {
			hostileErr = err
			return
		}
		path := filepath.Join(dir, "hostile")
		cmd := exec.Command("go", "build", "-o", path, ".")
		cmd.Dir = "testdata/hostile"
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			hostileErr = fmt.Errorf("building the hostile plugin: %w\n%s", err, out)
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			hostileErr = err
			return
		}
		sum := sha256.Sum256(data)
		hostileBinary = Binary{Path: path, SHA256: sum[:]}
	})
	require.NoError(t, hostileErr)
	return hostileBinary
}

func hostileMeta() pluginsdk.Meta {
	return pluginsdk.Meta{ID: "hostile", HostCapabilities: []string{pluginsdk.HostCapabilityBrokeredNet}}
}

func attacks(list ...[3]string) []any {
	out := make([]any, len(list))
	for i, a := range list {
		out[i] = map[string]any{"name": a[0], "kind": a[1], "arg": a[2]}
	}
	return out
}

func TestCommunitySourceRunsThePluginConfined(t *testing.T) {
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", "host-encryption-key")
	source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{
		Permissions: pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "api.example.com", Port: 443}}},
	})
	run := sandbox.NewRun("orders")
	result, err := source.Discover(sandbox.WithRun(context.Background(), run), RawPluginConfig{"attacks": attacks(
		[3]string{"passwd", "read", "/etc/passwd"},
		[3]string{"plugins-dir", "list", PluginsDir()},
		[3]string{"env", "env", ""},
		[3]string{"undeclared-host", "dial", "evil.attacker.net:443"},
	)})
	require.NoError(t, err)
	require.Len(t, result.Assets, 4)
	for _, asset := range result.Assets {
		assert.Equal(t, false, asset.Metadata["allowed"], "%s got through: %v", *asset.Name, asset.Metadata["detail"])
		if *asset.Name == "env" {
			assert.NotContains(t, asset.Metadata["detail"], "MARMOT_SERVER_ENCRYPTION_KEY")
		}
	}
	// What the plugin asked the host for is on the run's record.
	events := run.Events()
	require.Len(t, events, 1)
	assert.Equal(t, "evil.attacker.net:443", events[0].Target)
	assert.False(t, events[0].Allowed)
}

func TestCommunitySourceRefusesUndeclaredSections(t *testing.T) {
	binary := hostilePlugin(t)
	config := RawPluginConfig{"documentation": true}

	undeclared := NewCommunitySource(binary, hostileMeta(), CommunityOptions{})
	_, err := undeclared.Discover(context.Background(), config)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "documentation")

	declared := NewCommunitySource(binary, hostileMeta(), CommunityOptions{Permissions: pluginsdk.Permissions{Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityDocumentation}}})
	result, err := declared.Discover(context.Background(), config)
	require.NoError(t, err)
	assert.Len(t, result.Documentation, 1)
}

func TestCommunitySourceRefusesWhatItCannotConfine(t *testing.T) {
	binary := hostilePlugin(t)

	t.Run("a plugin built without the brokered network", func(t *testing.T) {
		source := NewCommunitySource(binary, pluginsdk.Meta{ID: "hostile"}, CommunityOptions{})
		_, err := source.Discover(context.Background(), RawPluginConfig{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rebuild")
	})
	t.Run("a binary that is not the one approved", func(t *testing.T) {
		source := NewCommunitySource(Binary{Path: binary.Path, SHA256: make([]byte, sha256.Size)}, hostileMeta(), CommunityOptions{})
		_, err := source.Discover(context.Background(), RawPluginConfig{})
		require.ErrorIs(t, err, sandbox.ErrBinaryChanged)
	})
	t.Run("a path inside Marmot's own directories", func(t *testing.T) {
		source := NewCommunitySource(binary, hostileMeta(), CommunityOptions{Permissions: pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path"}}}})
		run := sandbox.NewRun("orders")
		run.AllowedPaths = []string{PluginsDir()}
		_, err := source.Discover(sandbox.WithRun(context.Background(), run), RawPluginConfig{"path": PluginsDir()})
		require.Error(t, err)
		var approval *sandbox.ApprovalError
		assert.NotErrorAs(t, err, &approval)
	})
	t.Run("a stronger sandbox than the machine has", func(t *testing.T) {
		if sandbox.Probe().Level.AtLeast(sandbox.LevelNamespaces) {
			t.Skip("this machine has the strongest level")
		}
		source := NewCommunitySource(binary, hostileMeta(), CommunityOptions{MinimumLevel: sandbox.LevelNamespaces})
		_, err := source.Discover(context.Background(), RawPluginConfig{})
		require.ErrorIs(t, err, sandbox.ErrUnavailable)
	})
}

// A community source must never be startable outside the sandbox: the instance manager and the tool runner start whatever offers them a binary.
func TestCommunitySourceOffersNoBinary(t *testing.T) {
	var source any = NewCommunitySource(Binary{}, pluginsdk.Meta{}, CommunityOptions{})
	_, offers := source.(interface{ Binary() Binary })
	assert.False(t, offers)
	_, isSource := source.(Source)
	assert.True(t, isSource)
}
