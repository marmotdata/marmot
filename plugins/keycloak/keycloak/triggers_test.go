package keycloak

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestMemberWatch(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	config, err := loadConfig(f.config())
	require.NoError(t, err)

	// Before the watch starts: never reported.
	f.addEvent("ev-old", now.Add(-time.Minute), "CREATE", uAda, gFinance)

	var got []pluginsdk.TriggerEvent
	w, err := newMemberWatch(map[string]any{"groups": []string{gFinance, gEng}}, func(ev pluginsdk.TriggerEvent) error {
		got = append(got, ev)
		return nil
	}, clock)
	require.NoError(t, err)
	w.config = config
	w.login = func() (*api, error) { return newAPI(context.Background(), config, nil, "test") }
	require.NoError(t, w.checkRealms(context.Background()))
	assert.Empty(t, got)

	f.addEvent("ev-1", now.Add(10*time.Second), "CREATE", uLinus, gFinance)
	f.addEvent("ev-2", now.Add(20*time.Second), "CREATE", uAda, gData)  // not watched
	f.addEvent("ev-3", now.Add(30*time.Second), "DELETE", uGrace, gEng) // a removal
	f.addEvent("ev-4", now.Add(40*time.Second), "CREATE", uGrace, gEng)
	f.addEvent("ev-5", now.Add(50*time.Second), "CREATE", uAda, gFinance)
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	// A second poll reads the overlap again and reports nothing twice.
	require.NoError(t, w.pollOnce(context.Background()))

	require.Len(t, got, 3)
	assert.Equal(t, gFinance, got[0].Target.Name)
	assert.Equal(t, map[string]any{
		"realm": "acme", "group_id": gFinance, "user_id": uLinus, "user_login": "linus", "actor_id": uAda, "actor_client_id": cOrders,
	}, got[0].Facts)
	assert.Equal(t, "linus added to group "+gFinance+" in realm acme", got[0].Detail)
	assert.Equal(t, kindGroup, got[0].Target.Kind)
	assert.Equal(t, uGrace, got[1].Facts["user_id"])
	assert.Equal(t, uAda, got[2].Facts["user_id"])
	assert.NotEqual(t, got[0].Fingerprint, got[2].Fingerprint)
	for _, ev := range got {
		assert.NotContains(t, ev.Facts, "email")
		assert.NotContains(t, ev.Detail, "@example.com")
	}
}

func TestWatchNeedsAdminEvents(t *testing.T) {
	f := newFake(t)
	f.adminEvents = false
	err := f.source().Watch(context.Background(), f.config(), triggerMemberAdded, map[string]any{"groups": []string{gFinance}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, codeOf(err))
	assert.Contains(t, err.Error(), "admin events")

	err = f.source().Watch(context.Background(), f.config(), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	err = f.source().Watch(context.Background(), f.config(), triggerMemberAdded, map[string]any{}, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}

func TestWatchFailsWithoutAccess(t *testing.T) {
	f := newFake(t)
	f.fail["GET /admin/realms/acme/admin-events"] = 403
	err := f.source().Watch(context.Background(), f.config(), triggerMemberAdded, map[string]any{"groups": []string{gFinance}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
	assert.Equal(t, 403, statusOf(err))
}

func TestMembershipPath(t *testing.T) {
	u, g, ok := membershipPath("users/" + uAda + "/groups/" + gEng)
	assert.True(t, ok)
	assert.Equal(t, uAda, u)
	assert.Equal(t, gEng, g)
	for _, p := range []string{"users/" + uAda, "groups/" + gEng + "/members", "users/../groups/x", ""} {
		_, _, ok := membershipPath(p)
		assert.False(t, ok, p)
	}
}
