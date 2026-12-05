package plugin

import (
	"context"
	"errors"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A guard set by the server runs before every call reaches the plugin, so a
// refused path is never read: not on Validate, Discover or a query.
func TestFileGuardRunsBeforeThePlugin(t *testing.T) {
	registerFakeQuerier(t)
	refused := errors.New("refused")
	var checked []map[string]any
	SetFileGuard(func(meta pluginsdk.Meta, config map[string]any) error {
		assert.Equal(t, "fakequerier", meta.ID)
		checked = append(checked, config)
		if config["token_file"] == "/var/run/secrets/kubernetes.io/serviceaccount/token" {
			return refused
		}
		return nil
	})
	t.Cleanup(func() { SetFileGuard(nil) })

	source, err := registeredSource("fakequerier")
	require.NoError(t, err)
	manager := NewInstanceManager(time.Minute)
	t.Cleanup(manager.Stop)
	bad := RawPluginConfig{"name": "w", "token_file": "/var/run/secrets/kubernetes.io/serviceaccount/token"}

	_, err = source.Validate(bad)
	require.ErrorIs(t, err, refused)
	_, err = source.Discover(context.Background(), bad)
	require.ErrorIs(t, err, refused)
	_, err = manager.PlanQuery(context.Background(), "fakequerier", bad, pluginsdk.QueryRequest{Statement: "SELECT 1"})
	require.ErrorIs(t, err, refused)
	_, err = manager.ExecuteQuery(context.Background(), "fakequerier", bad, pluginsdk.QueryRequest{Statement: "SELECT 1"})
	require.ErrorIs(t, err, refused)
	assert.Len(t, checked, 4)

	_, err = source.Validate(RawPluginConfig{"name": "w", "token_file": "/allowed"})
	require.NoError(t, err)
}

// Without a guard, as in the CLI and runners, configs pass unchecked.
func TestNoFileGuardChecksNothing(t *testing.T) {
	registerFakeQuerier(t)
	SetFileGuard(nil)
	require.NoError(t, CheckConfigFiles("not-registered", map[string]any{"token_file": "/etc/shadow"}))
	source, err := registeredSource("fakequerier")
	require.NoError(t, err)
	_, err = source.Validate(RawPluginConfig{"name": "w", "token_file": "/etc/shadow"})
	require.NoError(t, err)
}
