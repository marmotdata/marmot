package servicenow

import (
	"context"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggerManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestIncidentWatch(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg, base, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	var events []pluginsdk.TriggerEvent
	w, err := newIncidentWatch(map[string]any{"cis": []string{idCheckout}}, func(ev pluginsdk.TriggerEvent) error {
		events = append(events, ev)
		return nil
	}, s.clock)
	require.NoError(t, err)
	w.c, err = s.newAPIClient(context.Background(), cfg, base, "test")
	require.NoError(t, err)

	query := "active=true^priorityIN1,2^sys_updated_onRELATIVEGE@minute@ago@4^cmdb_ciIN" + idCheckout + "^ORbusiness_serviceIN" + idCheckout + "^ORDERBYsys_updated_on"
	assert.Equal(t, query, w.query())
	poll := func(rows ...map[string]string) {
		f.override(route{Method: http.MethodGet, Path: table("incident"), Query: query, Body: result(rows...)})
		require.NoError(t, w.pollOnce(context.Background()))
	}

	// The first poll only records what is already open.
	poll(incidentRow(map[string]string{"priority": "2"}))
	assert.Empty(t, events)

	// A new P1 fires; the known P2 does not fire again.
	newInc := incidentRow(map[string]string{"sys_id": "c2000000000000000000000000000002", "number": "INC0010024", "short_description": "Orders DB down"})
	poll(incidentRow(map[string]string{"priority": "2"}), newInc)
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, "INC0010024", ev.Target.Name)
	assert.Equal(t, idCheckout, ev.Target.Namespace)
	assert.Equal(t, "1", ev.Facts["priority"])
	assert.Equal(t, "Platform Ops", ev.Facts["assignment_group"])
	assert.Equal(t, "Orders DB down", ev.Detail)
	_, err = pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
	require.NoError(t, err)

	// The P2 rising to P1 fires; seeing it again does not.
	poll(incidentRow(map[string]string{"priority": "1"}), newInc)
	require.Len(t, events, 2)
	assert.Equal(t, "INC0010023", events[1].Target.Name)
	poll(incidentRow(map[string]string{"priority": "1"}), newInc)
	assert.Len(t, events, 2)
}

func TestIncidentWatchNeedsCIs(t *testing.T) {
	_, err := newIncidentWatch(map[string]any{}, nil, nil)
	assert.Error(t, err)
	_, err = newIncidentWatch(map[string]any{"cis": []string{"Checkout"}}, nil, nil)
	assert.Error(t, err)
}
