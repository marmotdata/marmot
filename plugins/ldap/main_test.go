package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestOverTheWire runs the built binary as Marmot does, so the tool manifest survives the gRPC boundary and the SDK's start-up checks, a config is validated across it and a tool outside its allow-list is refused with the code Marmot acts on.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "ldap", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.Equal(t, "identity", meta.Category)
	assert.True(t, meta.SupportsTools)
	assert.False(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 3)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	cfg := pluginsdk.RawConfig{"url": "ldaps://dc1.corp.example.com", "base_dn": "dc=corp,dc=example,dc=com", "bind_dn": "cn=marmot,dc=corp,dc=example,dc=com", "bind_password": "secret"}
	_, err = bin.Validate(ctx, cfg)
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"url": "ldap://dc1.corp.example.com", "start_tls": false, "base_dn": "dc=corp,dc=example,dc=com", "bind_dn": "cn=marmot,dc=corp,dc=example,dc=com", "bind_password": "secret"})
	assert.Error(t, err, "an unencrypted bind to another host is refused")

	// The allow-list is checked before the directory is reached.
	_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{
		Tool: "add_group_member", Params: map[string]any{"group_dn": "cn=Admins,dc=corp,dc=example,dc=com", "member": "ada"},
		Identity: "user:ops@example.com", Origin: "task_run:1",
	})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
}
