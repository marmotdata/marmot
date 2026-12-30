package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeSource struct {
	discover func(ctx context.Context) (*plugin.DiscoveryResult, error)
}

func (f fakeSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) { return c, nil }

func (f fakeSource) Discover(ctx context.Context, _ plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return f.discover(ctx)
}

func named(name, assetType string) asset.Asset {
	return asset.Asset{Name: &name, Type: assetType}
}

func TestConnectionTestCountsWhatTheSourceCanSee(t *testing.T) {
	t.Parallel()
	source := fakeSource{discover: func(context.Context) (*plugin.DiscoveryResult, error) {
		return &plugin.DiscoveryResult{
			Assets:  []asset.Asset{named("orders", "Table"), named("order_totals", "View"), named("shop", "Database")},
			Lineage: []lineage.LineageEdge{{Source: "a", Target: "b"}},
		}, nil
	}}

	got := TestConnection(context.Background(), pluginsdk.Meta{}, source, plugin.RawPluginConfig{}, time.Second)

	assert.True(t, got.Succeeded)
	assert.False(t, got.TimedOut)
	assert.Empty(t, got.Error)
	assert.Equal(t, 3, got.Assets)
	assert.Equal(t, 2, got.Tables)
	assert.Equal(t, 1, got.Lineage)
	assert.Equal(t, map[string]int{"Table": 1, "View": 1, "Database": 1}, got.AssetTypes)
}

func TestConnectionTestReportsThePluginError(t *testing.T) {
	t.Parallel()
	source := fakeSource{discover: func(context.Context) (*plugin.DiscoveryResult, error) {
		return nil, errors.New("password authentication failed for user marmot")
	}}

	got := TestConnection(context.Background(), pluginsdk.Meta{}, source, plugin.RawPluginConfig{}, time.Second)

	assert.False(t, got.Succeeded)
	assert.False(t, got.TimedOut)
	assert.Equal(t, "password authentication failed for user marmot", got.Error)
}

func TestConnectionTestShowsThePluginsWordsWithoutGRPCs(t *testing.T) {
	t.Parallel()
	refused := status.Error(codes.Unknown, "connecting to Redis: connection refused")
	for want, err := range map[string]error{
		"connecting to Redis: connection refused":                     refused,
		"running the plugin: connecting to Redis: connection refused": fmt.Errorf("running the plugin: %w", refused),
	} {
		source := fakeSource{discover: func(context.Context) (*plugin.DiscoveryResult, error) { return nil, err }}
		assert.Equal(t, want, TestConnection(context.Background(), pluginsdk.Meta{}, source, plugin.RawPluginConfig{}, time.Second).Error)
	}
}

func TestShortError(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "connection refused", ShortError("connection refused"))
	got := ShortError("x" + strings.Repeat("é", 1<<20))
	assert.LessOrEqual(t, len(got), maxErrorLength+len("…"))
	assert.True(t, utf8.ValidString(got))
	assert.True(t, strings.HasSuffix(got, "é…"))
}

func TestConnectionTestStopsAtTheTimeout(t *testing.T) {
	t.Parallel()
	source := fakeSource{discover: func(ctx context.Context) (*plugin.DiscoveryResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}

	started := time.Now()
	got := TestConnection(context.Background(), pluginsdk.Meta{}, source, plugin.RawPluginConfig{}, 50*time.Millisecond)

	assert.Less(t, time.Since(started), time.Second)
	assert.False(t, got.Succeeded)
	assert.True(t, got.TimedOut)
	assert.Empty(t, got.Error)
}

func TestConnectionTestTimeout(t *testing.T) {
	t.Parallel()
	assert.Equal(t, DefaultConnectionTestTimeout, ConnectionTestTimeout(pluginsdk.Meta{}), "a plugin that asks for nothing gets the default")
	assert.Equal(t, 2*time.Minute, ConnectionTestTimeout(pluginsdk.Meta{ConnectionTestTimeoutSeconds: 120}))
	assert.Equal(t, MaxConnectionTestTimeout, ConnectionTestTimeout(pluginsdk.Meta{ConnectionTestTimeoutSeconds: 3600}), "capped")
	assert.Equal(t, DefaultConnectionTestTimeout, ConnectionTestTimeout(pluginsdk.Meta{ConnectionTestTimeoutSeconds: -5}))
}

func TestConnectionTestSaysThatItFoundNothing(t *testing.T) {
	t.Parallel()
	source := fakeSource{discover: func(context.Context) (*plugin.DiscoveryResult, error) {
		return &plugin.DiscoveryResult{Assets: []asset.Asset{named("orders", "Table")}}, nil
	}}
	got := TestConnection(context.Background(), pluginsdk.Meta{}, source, plugin.RawPluginConfig{"filter": map[string]any{"include": []any{"^sales$"}}}, time.Second)
	assert.True(t, got.Succeeded)
	assert.Equal(t, []string{"The pipeline's filter leaves out every asset Marmot found (1): check its patterns."}, got.Warnings)
}

func TestConnectionTestSaysWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	source := fakeSource{discover: func(context.Context) (*plugin.DiscoveryResult, error) {
		return &plugin.DiscoveryResult{Assets: []asset.Asset{named("pve1", "Node")}, NotRead: []plugin.NotRead{{Type: "Tunnel", Reason: "The token can't read tunnels."}, {Type: "Tunnel Route", Reason: "The token can't read tunnels."}}}, nil
	}}
	got := TestConnection(context.Background(), pluginsdk.Meta{}, source, plugin.RawPluginConfig{}, time.Second)
	assert.True(t, got.Succeeded)
	assert.Equal(t, []string{"The token can't read tunnels."}, got.Warnings)
}
