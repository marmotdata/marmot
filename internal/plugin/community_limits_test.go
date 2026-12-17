//go:build linux && (amd64 || arm64)

package plugin

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/community"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// A plugin that needs more memory than it may have is stopped, and the error names the setting that would let it run and its value now, whichever mechanism holds it: one that holds a little more than its limit, and one that asks for far more at once.
func TestAPluginOverItsMemoryLimitIsToldWhichSettingToRaise(t *testing.T) {
	for name, config := range map[string]RawPluginConfig{
		"over the limit": {"alloc_bytes": 400 << 20, "hold_millis": 1500},
		"far over it":    {"alloc_bytes": 1 << 30},
	} {
		t.Run(name, func(t *testing.T) {
			eachCommunityLevel(t, func(t *testing.T, level sandbox.Level) {
				source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{ForceLevel: level, Resources: community.ResourceSettings{Memory: 256 << 20}})
				_, err := source.Discover(context.Background(), config)
				require.ErrorIs(t, err, community.ErrOverLimit)
				var limit *sandbox.LimitError
				require.ErrorAs(t, err, &limit)
				assert.Equal(t, sandbox.ResourceMemory, limit.Resource)
				assert.Contains(t, err.Error(), "plugins.community.limits.memory (now 256MiB)")
				assert.Contains(t, err.Error(), "held by the "+string(sandbox.Probe().Resources))
			})
		})
	}
}

// eachCommunityLevel runs f at every sandbox level this machine has.
func eachCommunityLevel(t *testing.T, f func(*testing.T, sandbox.Level)) {
	status := sandbox.Probe()
	if status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox here: %s", status.Reason)
	}
	for _, level := range []sandbox.Level{sandbox.LevelNamespaces, sandbox.LevelRestricted} {
		if status.Level.AtLeast(level) {
			t.Run(string(level), func(t *testing.T) { f(t, level) })
		}
	}
}

// A plugin that runs more threads than it may is stopped or refused them, and the error names the setting.
func TestAPluginOverItsProcessLimitIsToldWhichSettingToRaise(t *testing.T) {
	eachCommunityLevel(t, func(t *testing.T, level sandbox.Level) {
		source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{ForceLevel: level, Resources: community.ResourceSettings{Processes: 48}})
		_, err := source.Discover(context.Background(), RawPluginConfig{"threads": 200, "hold_millis": 1500})
		require.ErrorIs(t, err, community.ErrOverLimit)
		assert.Contains(t, err.Error(), "plugins.community.limits.processes (now 48)")
	})
}

// A pipeline that sets its own limit is told to change that limit, not the operator's.
func TestAPipelineOverItsOwnLimitIsToldToChangeIt(t *testing.T) {
	eachCommunityLevel(t, func(t *testing.T, level sandbox.Level) {
		source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{ForceLevel: level})
		run := sandbox.NewRun("orders")
		run.MemoryBytes = 256 << 20
		_, err := source.Discover(sandbox.WithRun(context.Background(), run), RawPluginConfig{"alloc_bytes": 400 << 20, "hold_millis": 1500})
		require.ErrorIs(t, err, community.ErrOverLimit)
		assert.Contains(t, err.Error(), "raise the pipeline's resources.memory (now 256MiB)")
	})
}

// A plugin whose manifest declares more memory than the default runs with what it declares, and when it goes past even that the error says where the limit came from.
func TestAPluginGetsTheResourcesItDeclares(t *testing.T) {
	eachCommunityLevel(t, func(t *testing.T, level sandbox.Level) {
		perms := pluginsdk.Permissions{Resources: &pluginsdk.Resources{Memory: "512MiB"}}
		source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{ForceLevel: level, Permissions: perms, Resources: community.ResourceSettings{Memory: 256 << 20}})
		_, err := source.Discover(context.Background(), RawPluginConfig{"alloc_bytes": 400 << 20, "hold_millis": 1000})
		require.NoError(t, err, "the plugin was held to the default though it declared more")

		_, err = source.Discover(sandbox.WithRun(context.Background(), sandbox.NewRun("big")), RawPluginConfig{"alloc_bytes": 700 << 20, "hold_millis": 1500})
		require.ErrorIs(t, err, community.ErrOverLimit)
		assert.Contains(t, err.Error(), "the plugin's manifest asks for this much) (now 512MiB)")
	})
}

// The defaults must never stop a legitimate plugin: one that holds 2 GiB and 300 threads through its run, as a plugin reading a large source might, runs to the end.
func TestAHeavyPluginRunsUnderTheDefaultLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates 2 GiB")
	}
	eachCommunityLevel(t, func(t *testing.T, level sandbox.Level) {
		source := NewCommunitySource(hostilePlugin(t), hostileMeta(), CommunityOptions{ForceLevel: level})
		result, err := source.Discover(context.Background(), RawPluginConfig{"alloc_bytes": 2 << 30, "threads": 300, "hold_millis": 1500, "pad_bytes": 512 << 10})
		require.NoError(t, err)
		assert.Len(t, result.Assets, 1)
	})
}
