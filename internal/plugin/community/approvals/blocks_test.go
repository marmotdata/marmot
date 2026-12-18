//go:build (linux && (amd64 || arm64)) || darwin

package approvals_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/index"
)

func actions(t *testing.T, m *approvals.Manager) []string {
	t.Helper()
	events, err := m.Events(context.Background(), pluginID, 50)
	require.NoError(t, err)
	var out []string
	for _, e := range events {
		out = append(out, e.Action)
	}
	return out
}

func TestBlockStopsARunningPlugin(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	m := e.manager()
	ctx := context.Background()
	approve(t, m, img.ref)
	require.NoError(t, m.EnsureCurrent(ctx, pluginID))
	source, err := e.registry.GetSource(pluginID)
	require.NoError(t, err)

	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := source.Discover(ctx, plugin.RawPluginConfig{"wait": true})
		done <- err
	}()
	time.Sleep(2 * time.Second)

	m.ApplyBlocks(ctx, &index.CommunityBlocks{Plugins: map[string]index.CommunityPluginBlocks{
		pluginID: {
			RepositoryID: 812345,
			Yanked:       []index.CommunityYank{{Version: "0.1.0", Digest: img.digest, Block: true, Reason: "sends credentials away"}},
			Advisories:   []index.Advisory{{ID: "MPA-7", Severity: "critical", Affected: "<0.1.1", Fixed: "0.1.1", Summary: "credential theft"}},
		},
	}})

	select {
	case err := <-done:
		require.Error(t, err, "the running discovery was stopped")
		assert.Less(t, time.Since(started), 30*time.Second)
	case <-time.After(30 * time.Second):
		t.Fatal("the running plugin was not stopped")
	}

	rec, err := m.Get(ctx, pluginID)
	require.NoError(t, err)
	assert.False(t, rec.Enabled)
	assert.Contains(t, rec.DisabledReason, "sends credentials away")
	assert.Contains(t, rec.DisabledReason, "Version 0.1.1 fixes it")
	assert.Contains(t, actions(t, m), approvals.ActionBlocked)
	_, err = e.registry.Get(pluginID)
	assert.Error(t, err, "a blocked plugin is taken out of the registry")

	err = m.EnsureCurrent(ctx, pluginID)
	require.ErrorIs(t, err, approvals.ErrNotApproved)
	assert.ErrorContains(t, err, "sends credentials away")

	t.Run("the blocked version cannot be approved again", func(t *testing.T) {
		require.NoError(t, m.Remove(ctx, pluginID, "admin"))
		review, err := m.Resolve(ctx, img.ref, identity)
		require.NoError(t, err)
		assert.Contains(t, review.Warnings, "The plugin index blocks it, so it cannot be approved: version 0.1.0 is blocked: sends credentials away. Version 0.1.1 fixes it; an administrator can update to it.")
		assert.Contains(t, review.Notices, approvals.Notice{Kind: approvals.NoticeBlocked, Detail: "version 0.1.0 is blocked: sends credentials away. Version 0.1.1 fixes it; an administrator can update to it"})
		_, err = m.Approve(ctx, approvals.ApproveRequest{Ref: img.ref, Identity: identity, Digest: review.Digest, Permissions: review.Permissions}, "admin")
		require.ErrorIs(t, err, approvals.ErrBlocked)
	})
}

func TestAdvisoryOnlyNotifies(t *testing.T) {
	e := newEnv(t)
	img := e.push("0.1.0", manifestYAML(t), goodSigner())
	m := e.manager()
	ctx := context.Background()
	approve(t, m, img.ref)
	require.NoError(t, m.EnsureCurrent(ctx, pluginID))

	blocks := &index.CommunityBlocks{Plugins: map[string]index.CommunityPluginBlocks{
		pluginID: {
			Delisted:   true,
			Reason:     "no longer maintained",
			Yanked:     []index.CommunityYank{{Version: "0.1.0", Digest: img.digest, Reason: "broken build"}},
			Advisories: []index.Advisory{{ID: "MPA-8", Severity: "low", Affected: "<0.2.0", Fixed: "0.2.0", Summary: "verbose logs"}},
		},
	}}
	m.ApplyBlocks(ctx, blocks)
	m.ApplyBlocks(ctx, blocks)

	rec, err := m.Get(ctx, pluginID)
	require.NoError(t, err)
	assert.True(t, rec.Enabled)
	_, err = e.registry.Get(pluginID)
	assert.NoError(t, err, "an advisory leaves the plugin running")
	require.NoError(t, m.EnsureCurrent(ctx, pluginID))

	events, err := m.Events(ctx, pluginID, 50)
	require.NoError(t, err)
	var details []string
	for _, ev := range events {
		if ev.Action == approvals.ActionAdvisory || ev.Action == approvals.ActionDelisted {
			details = append(details, ev.Detail)
		}
	}
	assert.ElementsMatch(t, []string{
		"MPA-8 (low): verbose logs. Fixed in 0.2.0",
		"Version 0.1.0 was withdrawn from the plugin registry: broken build",
		"Removed from the plugin registry: no longer maintained",
	}, details, "each notice is recorded once, however often the index is seen")

	t.Run("an advisory for another repository of the same name says nothing", func(t *testing.T) {
		other := &index.CommunityBlocks{Plugins: map[string]index.CommunityPluginBlocks{
			pluginID: {RepositoryID: 999, Advisories: []index.Advisory{{ID: "MPA-9", Severity: "high", Affected: "<1.0.0", Summary: "other"}}},
		}}
		m.ApplyBlocks(ctx, other)
		for _, ev := range must(m.Events(ctx, pluginID, 50)) {
			assert.NotContains(t, ev.Detail, "MPA-9")
		}
	})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestPublisherAndDigestBlocks(t *testing.T) {
	cases := map[string]func(digest string) *index.CommunityBlocks{
		"publisher by owner ID": func(string) *index.CommunityBlocks {
			return &index.CommunityBlocks{Publishers: []index.PublisherBlock{{OwnerID: 4411, Reason: "malware"}}}
		},
		// The plugin was approved from its image, not the registry; the block names its digest under whatever name the registry knew it by.
		"digest of a plugin approved from its image": func(digest string) *index.CommunityBlocks {
			return &index.CommunityBlocks{Plugins: map[string]index.CommunityPluginBlocks{
				"mirror/warehouse": {Yanked: []index.CommunityYank{{Version: "9.9.9", Digest: digest, Block: true, Reason: "malware"}}},
			}}
		},
	}
	for name, blocks := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			img := e.push("0.1.0", manifestYAML(t), goodSigner())
			m := e.manager()
			ctx := context.Background()
			rec := approve(t, m, img.ref)
			require.Equal(t, approvals.TierUnlisted, rec.Tier)
			require.NoError(t, m.EnsureCurrent(ctx, pluginID))

			m.ApplyBlocks(ctx, blocks(img.digest))
			rec, err := m.Get(ctx, pluginID)
			require.NoError(t, err)
			assert.False(t, rec.Enabled)
			assert.Contains(t, rec.DisabledReason, "malware")
			_, err = e.registry.Get(pluginID)
			assert.Error(t, err)
		})
	}

	t.Run("nothing else matches", func(t *testing.T) {
		e := newEnv(t)
		img := e.push("0.1.0", manifestYAML(t), goodSigner())
		m := e.manager()
		ctx := context.Background()
		approve(t, m, img.ref)
		m.ApplyBlocks(ctx, &index.CommunityBlocks{
			Publishers: []index.PublisherBlock{{OwnerID: 4412, Reason: "other account"}},
			Plugins: map[string]index.CommunityPluginBlocks{
				"mirror/warehouse": {Yanked: []index.CommunityYank{{Version: "0.1.0", Block: true, Reason: "same version, other plugin"}}},
				pluginID:           {RepositoryID: 999, Yanked: []index.CommunityYank{{Version: "0.1.0", Block: true, Reason: "recreated repository"}}},
			},
		})
		rec, err := m.Get(ctx, pluginID)
		require.NoError(t, err)
		assert.True(t, rec.Enabled)
		require.NoError(t, m.EnsureCurrent(ctx, pluginID))
	})

	t.Run("an index without community blocks changes nothing", func(t *testing.T) {
		e := newEnv(t)
		img := e.push("0.1.0", manifestYAML(t), goodSigner())
		m := e.manager()
		ctx := context.Background()
		approve(t, m, img.ref)
		before := actions(t, m)
		m.ApplyBlocks(ctx, nil)
		rec, err := m.Get(ctx, pluginID)
		require.NoError(t, err)
		assert.True(t, rec.Enabled)
		assert.Equal(t, before, actions(t, m))
		require.NoError(t, m.EnsureCurrent(ctx, pluginID))
	})
}
