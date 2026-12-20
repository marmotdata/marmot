package entraid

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

// auditObj is a directory audit record as Graph's reference gives it for "Add member to group": the user target carries the group in its modified properties, and a second target is the group.
func auditObj(id, at, result, groupID, groupName, userID string) map[string]any {
	return map[string]any{
		"id": id, "category": "GroupManagement", "correlationId": "da159bfb-54fa-4092-8a38-e3a7f6c1d1f3",
		"result": result, "resultReason": "", "activityDisplayName": "Add member to group", "activityDateTime": at,
		"loggedByService": "Core Directory", "operationType": "Assign",
		"initiatedBy": map[string]any{"user": map[string]any{"id": "c0000000-0000-4000-8000-0000000000ad", "displayName": nil, "userPrincipalName": "admin@contoso.com", "ipAddress": "203.0.113.7"}},
		"targetResources": []any{
			map[string]any{"id": userID, "displayName": nil, "type": "User", "userPrincipalName": "ada@contoso.com", "modifiedProperties": []any{
				map[string]any{"displayName": "Group.ObjectID", "oldValue": nil, "newValue": `"` + groupID + `"`},
				map[string]any{"displayName": "Group.DisplayName", "oldValue": nil, "newValue": `"` + groupName + `"`},
			}},
			map[string]any{"id": groupID, "displayName": nil, "type": "Group", "modifiedProperties": []any{}},
		},
		"additionalDetails": []any{},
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
	config, _, err := loadConfig(baseConfig())
	require.NoError(t, err)
	w.g, err = newGraph(context.Background(), config, f.source(), "test")
	require.NoError(t, err)
	w.base = w.g.base(config)
	return w, &events
}

func TestMemberAdded(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	w, events := watchFor(t, f, map[string]any{"groups": []any{gAdmins}}, &now)
	f.audits = []map[string]any{auditObj("before-start", "2026-12-20T08:59:00Z", "success", gAdmins, "Tenant Admins", uAda)}
	require.NoError(t, w.pollOnce(context.Background()))
	assert.Empty(t, *events, "an event from before the watch started is not reported")

	f.audits = append(f.audits,
		auditObj("e1", "2026-12-20T09:00:10Z", "success", gAdmins, "Tenant Admins", uAda),
		auditObj("e2", "2026-12-20T09:00:20Z", "failure", gAdmins, "Tenant Admins", uGrace),
		auditObj("e3", "2026-12-20T09:00:30Z", "success", gEng, "Engineering", uGrace),
	)
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindGroup, Name: gAdmins}, ev.Target)
	assert.Equal(t, map[string]any{"group_id": gAdmins, "user_id": uAda, "user_principal_name": "ada@contoso.com", "actor_type": "user", "actor_id": "c0000000-0000-4000-8000-0000000000ad"}, ev.Facts)
	assert.Equal(t, "ada@contoso.com added to Tenant Admins by admin@contoso.com", ev.Detail)
	assert.Equal(t, time.Date(2026, 12, 20, 9, 0, 10, 0, time.UTC), ev.ObservedAt)

	// The overlap reads e1 again; it is not reported twice. A late event inside the overlap is.
	f.audits = append(f.audits, auditObj("e4", "2026-12-20T09:00:15Z", "success", gAdmins, "Tenant Admins", uGrace))
	now = now.Add(time.Minute)
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 2)
	assert.Equal(t, uGrace, (*events)[1].Facts["user_id"])
	assert.NotEqual(t, (*events)[0].Fingerprint, (*events)[1].Fingerprint)
}

func TestMemberAddedFromModifiedProperties(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	w, events := watchFor(t, f, map[string]any{"groups": []any{gAdmins}}, &now)
	ev := auditObj("e1", "2026-12-20T09:00:10Z", "success", gAdmins, "Tenant Admins", uAda)
	// Only the user target, with the group in its modified properties, and an app as the actor.
	ev["targetResources"] = ev["targetResources"].([]any)[:1]
	ev["initiatedBy"] = map[string]any{"app": map[string]any{"appId": appSF, "displayName": "Provisioning", "servicePrincipalId": spSF}}
	f.audits = []map[string]any{ev}
	require.NoError(t, w.pollOnce(context.Background()))
	require.Len(t, *events, 1)
	assert.Equal(t, gAdmins, (*events)[0].Facts["group_id"])
	assert.Equal(t, "app", (*events)[0].Facts["actor_type"])
	assert.Equal(t, spSF, (*events)[0].Facts["actor_id"])
}

func TestWatchRefusals(t *testing.T) {
	f := newFake(t)
	err := f.source().Watch(context.Background(), baseConfig(), "nope", nil, nil)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	f.fail["/v1.0/auditLogs/directoryAudits"] = 403
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = f.source().Watch(ctx, baseConfig(), triggerMemberAdded, map[string]any{"groups": []string{gAdmins}}, func(pluginsdk.TriggerEvent) error { return nil })
	require.Error(t, err, "a denied first poll ends the watch")
	assert.Equal(t, 403, statusOf(err))
}
