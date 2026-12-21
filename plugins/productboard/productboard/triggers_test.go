package productboard

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func watchFor(t *testing.T, f *fake, params map[string]any) (*statusWatch, *[]pluginsdk.TriggerEvent) {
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
	w, err := newStatusWatch(pluginsdk.NormalizeTriggerParams(spec, params), emit, func() time.Time { return f.clock })
	require.NoError(t, err)
	cfg, err := loadConfig(pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	w.c, err = f.source().newAPIClient(context.Background(), cfg, "test")
	require.NoError(t, err)
	w.h = newHierarchy(w.c)
	return w, &events
}

func setStatus(f *fake, id, status string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entities[id]["fields"].(map[string]any)["status"] = map[string]any{"id": "eeeeeeee-eeee-4eee-8eee-000000000009", "name": status}
	f.entities[id]["updatedAt"] = at.UTC().Format(time.RFC3339)
}

func TestFeatureStatusChanged(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, map[string]any{"products": []any{idPayments}})
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))
	assert.Empty(t, *events, "the first poll only learns statuses")
	assert.Equal(t, "In progress", w.statuses[idOneClick])
	assert.NotContains(t, w.statuses, idLegacy, "features of other products are not watched")

	f.clock = f.clock.Add(2 * time.Minute)
	setStatus(f, idApplePay, "Planned", f.clock)
	setStatus(f, idLegacy, "Planned", f.clock)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1)
	ev := (*events)[0]
	assert.Equal(t, triggerStatusChanged, ev.Trigger)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindFeature, Namespace: idPayments, Name: idApplePay}, ev.Target)
	assert.Equal(t, map[string]any{"product_id": idPayments, "feature_id": idApplePay, "feature_type": "subfeature", "from_status": "New idea", "to_status": "Planned"}, ev.Facts)
	assert.Equal(t, "Apple Pay button", ev.Detail, "the name travels only as detail")

	var search map[string]any
	for _, r := range f.requests {
		if r.Path == "/entities/search" {
			search = r.Body
		}
	}
	require.NotNil(t, search)
	assert.Equal(t, map[string]any{"fields": []any{"name", "status"}}, search["return"])

	// The overlap sees the same change again; it fires once.
	f.clock = f.clock.Add(2 * time.Minute)
	require.NoError(t, w.pollOnce(ctx))
	assert.Len(t, *events, 1)
}

func TestFeatureStatusChangedFilter(t *testing.T) {
	f := newFake(t)
	w, events := watchFor(t, f, map[string]any{"products": []any{idPayments}, "to_statuses": []any{"done"}})
	ctx := context.Background()
	require.NoError(t, w.pollOnce(ctx))
	f.clock = f.clock.Add(time.Minute)
	setStatus(f, idVelocity, "In progress", f.clock)
	setStatus(f, idOneClick, "Done", f.clock)
	require.NoError(t, w.pollOnce(ctx))
	require.Len(t, *events, 1)
	assert.Equal(t, idOneClick, (*events)[0].Facts["feature_id"])
}

func TestWatchRefusesUnknownProduct(t *testing.T) {
	f := newFake(t)
	w, _ := watchFor(t, f, map[string]any{"products": []any{"12345678-1234-4234-8234-123456789012"}})
	assert.Equal(t, "NotFound", codeOf(w.pollOnce(context.Background())))
	w, _ = watchFor(t, f, map[string]any{"products": []any{idCheckout}})
	assert.Equal(t, "InvalidArgument", codeOf(w.pollOnce(context.Background())))
}
