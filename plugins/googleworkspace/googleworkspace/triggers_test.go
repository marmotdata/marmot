package googleworkspace

import (
	"context"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func activity(at, qualifier, group, user, actor string) map[string]any {
	return map[string]any{
		"kind":      "admin#reports#activity",
		"id":        map[string]any{"time": at, "uniqueQualifier": qualifier, "applicationName": "admin", "customerId": "C01abc23d"},
		"actor":     map[string]any{"email": actor, "profileId": "1234", "callerType": "USER"},
		"ipAddress": "192.0.2.10",
		"events": []map[string]any{{
			"type": "GROUP_SETTINGS", "name": "ADD_GROUP_MEMBER",
			"parameters": []map[string]any{{"name": "USER_EMAIL", "value": user}, {"name": "GROUP_EMAIL", "value": group}},
		}},
	}
}

func TestMemberAddedFiresOncePerAddToWatchedGroups(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	s := f.source()
	s.now = clock

	var got []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { got = append(got, ev); return nil }
	params := map[string]any{"groups": []string{"Admins@example.com"}}
	w, err := newMemberWatch(params, "my_customer", emit, clock)
	require.NoError(t, err)
	cfg, err := loadConfig(testConfig(nil))
	require.NoError(t, err)
	w.svc, err = s.connect(context.Background(), cfg, []string{scopeReportsRead}, userAgent)
	require.NoError(t, err)

	// Before the watch started: never reported.
	f.activity = []map[string]any{activity("2026-12-20T11:55:00.000Z", "1", "admins@example.com", "old@example.com", "it-admin@example.com")}
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, got)

	// Google lists newest first; an unwatched group is ignored.
	now = now.Add(2 * time.Minute)
	f.activity = append([]map[string]any{
		activity("2026-12-20T12:01:30.000Z", "3", "eng@example.com", "grace@example.com", "it-admin@example.com"),
		activity("2026-12-20T12:01:00.000Z", "2", "ADMINS@example.com", "mallory@example.com", "it-admin@example.com"),
	}, f.activity...)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, got, 1)
	ev := got[0]
	assert.Equal(t, triggerMemberAdded, ev.Trigger)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindGroup, Name: "admins@example.com"}, ev.Target)
	assert.Equal(t, map[string]any{"group": "admins@example.com", "member": "mallory@example.com", "actor": "it-admin@example.com", "actor_type": "USER"}, ev.Facts)
	_, err = pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
	require.NoError(t, err)

	// The overlap reads the same event again; it is not reported twice.
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Len(t, got, 1)

	for _, r := range f.requests {
		if strings.Contains(r, "/activity/") {
			assert.Contains(t, r, "eventName=ADD_GROUP_MEMBER")
			assert.NotContains(t, r, "customerId=")
		}
	}
}

func TestWatchRefusesBadParams(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), testConfig(nil), triggerMemberAdded, map[string]any{}, func(pluginsdk.TriggerEvent) error { return nil })
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
	err = f.source().Watch(context.Background(), testConfig(nil), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, codeOf(err))
}

func TestWatchFailsFirstPollWhenDenied(t *testing.T) {
	f := newFake(t)
	f.fail["/admin/reports/"] = 403
	err := f.source().Watch(context.Background(), testConfig(nil), triggerMemberAdded, map[string]any{"groups": []string{"admins@example.com"}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err)
}
