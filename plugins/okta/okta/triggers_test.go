package okta

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func logObj(uuid, published, outcome, groupID, groupName, userID string) map[string]any {
	return map[string]any{
		"uuid": uuid, "published": published, "eventType": membershipAddEvent,
		"actor":   map[string]any{"id": "00uADMIN0000000000a", "type": "User", "alternateId": "admin@acme.com", "displayName": "Ida Admin"},
		"outcome": map[string]any{"result": outcome},
		"client":  map[string]any{"ipAddress": "203.0.113.7"},
		"target": []map[string]any{
			{"id": userID, "type": "User", "alternateId": "ada@acme.com", "displayName": "Ada Lovelace"},
			{"id": groupID, "type": "UserGroup", "alternateId": "unknown", "displayName": groupName},
		},
	}
}

func watchFor(t *testing.T, f *fake, params map[string]any, now *time.Time) (*memberWatch, *[]pluginsdk.TriggerEvent) {
	t.Helper()
	spec := TriggerSpecs()[0]
	require.NoError(t, pluginsdk.ValidateTriggerParams(spec, params))
	var events []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(spec, ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}
	w, err := newMemberWatch(pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return *now })
	require.NoError(t, err)
	config, err := loadConfig(baseConfig())
	require.NoError(t, err)
	w.a, err = newAPI(config, f.source().transport, "test", nil)
	require.NoError(t, err)
	return w, &events
}

func TestMemberAdded(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	w, events := watchFor(t, f, map[string]any{"groups": []any{gAdmins}}, &now)
	f.logs = []map[string]any{
		logObj("before-start", "2026-12-20T08:59:00.000Z", "SUCCESS", gAdmins, "Okta Admins", uAda),
	}
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events, "an event from before the watch started is not reported")

	f.logs = append(f.logs,
		logObj("e1", "2026-12-20T09:00:10.000Z", "SUCCESS", gAdmins, "Okta Admins", uAda),
		logObj("e2", "2026-12-20T09:00:20.000Z", "FAILURE", gAdmins, "Okta Admins", uGrace),
		logObj("e3", "2026-12-20T09:00:30.000Z", "SUCCESS", gEng, "Engineering", uGrace),
	)
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindGroup, Name: gAdmins}, ev.Target)
	assert.Equal(t, map[string]any{"group_id": gAdmins, "user_id": uAda, "user_login": "ada@acme.com", "actor_type": "User", "actor_id": "00uADMIN0000000000a"}, ev.Facts)
	assert.Equal(t, "Ada Lovelace added to Okta Admins by Ida Admin", ev.Detail)
	assert.Equal(t, time.Date(2026, 12, 20, 9, 0, 10, 0, time.UTC), ev.ObservedAt)

	// The overlap reads e1 again; it is not reported twice. A late-indexed event inside the overlap is.
	f.logs = append(f.logs, logObj("e4", "2026-12-20T09:00:15.000Z", "SUCCESS", gAdmins, "Okta Admins", uGrace))
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 2)
	assert.Equal(t, uGrace, (*events)[1].Facts["user_id"])
	assert.NotEqual(t, (*events)[0].Fingerprint, (*events)[1].Fingerprint)
}

func TestWatchRefusals(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), baseConfig(), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	f.fail["/api/v1/logs"] = 403
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = f.source().Watch(ctx, baseConfig(), triggerMemberAdded, map[string]any{"groups": []string{gAdmins}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err, "a denied first poll ends the watch")
	assert.Equal(t, 403, statusOf(err))
}
