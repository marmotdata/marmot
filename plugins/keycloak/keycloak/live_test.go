package keycloak

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveTools runs the tools and the trigger against a Keycloak seeded from test/e2e/plugins/keycloak/fixture/acme-realm.json, such as the e2e stack's container. It skips unless KEYCLOAK_LIVE_URL names that server.
func TestLiveTools(t *testing.T) {
	base := os.Getenv("KEYCLOAK_LIVE_URL")
	if base == "" {
		t.Skip("KEYCLOAK_LIVE_URL is not set")
	}
	const (
		finance = "e2e00000-0000-4000-8000-00000000d005"
		linus   = "e2e00000-0000-4000-8000-00000000e004"
	)
	ctx := context.Background()
	s := &Source{}
	raw := pluginsdk.RawConfig{
		"url": base, "realm": "acme", "client_id": "marmot-tools", "client_secret": "e2e-marmot-tools-secret",
		"tools": map[string]any{"write_groups": []any{finance}},
	}

	list, err := s.ExecuteTool(ctx, raw, pluginsdk.ToolRequest{Tool: toolListMembers, Params: map[string]any{"group_id": finance}, Identity: "user:alice@example.com", Origin: "task_run:live"})
	require.NoError(t, err)
	assert.True(t, list.Untrusted)
	assert.Contains(t, string(list.Output), `"username":"grace"`)
	assert.NotContains(t, string(list.Output), "+1 202")

	events := make(chan pluginsdk.TriggerEvent, 4)
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- s.Watch(wctx, raw, triggerMemberAdded, map[string]any{"groups": []string{finance}, "poll_seconds": int64(30)}, func(ev pluginsdk.TriggerEvent) error {
			events <- ev
			return nil
		})
	}()
	time.Sleep(3 * time.Second)

	add := pluginsdk.ToolRequest{Tool: toolAddMember, Params: map[string]any{"group_id": finance, "user": "linus"}, Identity: "user:alice@example.com", Origin: "task_run:live"}
	plan, err := s.PlanTool(ctx, raw, add)
	require.NoError(t, err)
	add.Precondition = plan.Precondition
	res, err := s.ExecuteTool(ctx, raw, add)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveMember, res.Undo.Tool)

	select {
	case ev := <-events:
		assert.Equal(t, finance, ev.Facts["group_id"])
		assert.Equal(t, linus, ev.Facts["user_id"])
		assert.Equal(t, "linus", ev.Facts["user_login"])
	case err := <-watchErr:
		t.Fatalf("watch ended: %v", err)
	case <-time.After(45 * time.Second):
		t.Fatal("no group_member_added event")
	}

	undo := *res.Undo
	undo.Identity, undo.Origin = add.Identity, add.Origin
	plan, err = s.PlanTool(ctx, raw, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(ctx, raw, undo)
	require.NoError(t, err)

	// A stale precondition is refused.
	add.Precondition = "sha256:" + strings.Repeat("0", 64)
	_, err = s.ExecuteTool(ctx, raw, add)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plan it again")
}

// TestLiveDiscover checks that discovery on the same server leaves out secrets and user attributes.
func TestLiveDiscover(t *testing.T) {
	base := os.Getenv("KEYCLOAK_LIVE_URL")
	if base == "" {
		t.Skip("KEYCLOAK_LIVE_URL is not set")
	}
	s := &Source{}
	res, err := s.Discover(context.Background(), pluginsdk.RawConfig{
		"url": base, "realm": "acme", "client_id": "marmot", "client_secret": "e2e-marmot-secret", "include_members": true,
	})
	require.NoError(t, err)
	out, _ := json.MarshalIndent(res, "", "  ")
	for _, secret := range []string{"must-not-appear", "+44 7700", "phoneNumber", "e2e-marmot-secret"} {
		assert.NotContains(t, string(out), secret)
	}
}
