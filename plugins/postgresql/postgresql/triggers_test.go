package postgresql

import (
	"context"
	"errors"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeShapes stands in for PostgreSQL's catalog: each database's tables as the next poll will read them, or an error.
type fakeShapes struct {
	tables map[string]map[tableKey]tableShape
	fail   map[string]error
	calls  map[string][]string
}

func (f *fakeShapes) shapes(_ context.Context, database string, schemas []string) (map[tableKey]tableShape, error) {
	if f.calls == nil {
		f.calls = map[string][]string{}
	}
	f.calls[database] = schemas
	if err := f.fail[database]; err != nil {
		return nil, err
	}
	out := map[tableKey]tableShape{}
	for k, v := range f.tables[database] {
		out[k] = v
	}
	return out, nil
}

func shape(kind string, columns map[string]string, constraints map[string]string) tableShape {
	if constraints == nil {
		constraints = map[string]string{}
	}
	return tableShape{kind: kind, columns: columns, constraints: constraints}
}

func collect(t *testing.T, w *schemaWatch) []pluginsdk.TriggerEvent {
	t.Helper()
	var events []pluginsdk.TriggerEvent
	require.NoError(t, w.poll(context.Background(), time.Unix(1700000000, 0), func(ev pluginsdk.TriggerEvent) error {
		checked, err := pluginsdk.CheckTriggerEvent(TriggerSpecs()[0], ev)
		require.NoError(t, err)
		events = append(events, checked)
		return nil
	}))
	return events
}

func TestSchemaWatchFiresOncePerChange(t *testing.T) {
	orders := tableKey{"shop", "sales", "orders"}
	f := &fakeShapes{tables: map[string]map[tableKey]tableShape{"shop": {
		orders: shape("r", map[string]string{"id": "integer not null", "status": "text"}, map[string]string{"orders_pkey": "p PRIMARY KEY (id)"}),
	}}}
	cfg := &Config{}
	w, err := newSchemaWatch(cfg, f, map[string]any{"schemas": []any{"shop.sales", "shop.inventory", "shop.sales"}})
	require.NoError(t, err)

	assert.Empty(t, collect(t, w), "the first poll only records the starting point")
	assert.Equal(t, []string{"sales", "inventory"}, f.calls["shop"], "one read per database, each schema once")
	assert.Empty(t, collect(t, w), "nothing changed")

	// A column added, one retyped, one constraint added.
	f.tables["shop"][orders] = shape("r",
		map[string]string{"id": "bigint not null", "status": "text", "note": "text"},
		map[string]string{"orders_pkey": "p PRIMARY KEY (id)", "status_check": "c CHECK (status <> '')"})
	events := collect(t, w)
	require.Len(t, events, 1)
	ev := events[0]
	assert.Equal(t, kindTable, ev.Target.Kind)
	assert.Equal(t, "shop", ev.Target.Namespace)
	assert.Equal(t, "sales.orders", ev.Target.Name)
	assert.Equal(t, conditionAltered, ev.Facts["condition"])
	assert.Equal(t, int64(1), ev.Facts["added_columns"])
	assert.Equal(t, int64(0), ev.Facts["dropped_columns"])
	assert.Equal(t, int64(1), ev.Facts["altered_columns"])
	assert.Equal(t, int64(1), ev.Facts["added_constraints"])
	assert.Equal(t, "table", ev.Facts["kind"])
	assert.Equal(t, "mrn://asset/table/postgresql/shop.sales.orders", ev.Facts["mrn"])
	assert.Equal(t, "added columns: note; altered columns: id; added constraints: status_check", ev.Detail)
	first := ev.Fingerprint

	assert.Empty(t, collect(t, w), "the same change fires once")

	// Changed back: a new event with a new fingerprint.
	f.tables["shop"][orders] = shape("r", map[string]string{"id": "integer not null", "status": "text"}, map[string]string{"orders_pkey": "p PRIMARY KEY (id)"})
	events = collect(t, w)
	require.Len(t, events, 1)
	assert.Equal(t, int64(1), events[0].Facts["dropped_columns"])
	assert.NotEqual(t, first, events[0].Fingerprint)
}

func TestSchemaWatchReportsCreatedAndDroppedTables(t *testing.T) {
	f := &fakeShapes{tables: map[string]map[tableKey]tableShape{"shop": {
		{"shop", "sales", "old"}: shape("r", map[string]string{"id": "integer"}, nil),
	}}}
	cfg := &Config{BaseConfig: pluginsdk.BaseConfig{Zone: "eu"}}
	w, err := newSchemaWatch(cfg, f, map[string]any{"schemas": []string{"shop.sales"}})
	require.NoError(t, err)
	collect(t, w)

	f.tables["shop"] = map[tableKey]tableShape{
		{"shop", "sales", "a view"}: shape("v", map[string]string{"id": "integer", "n": "bigint"}, nil),
	}
	events := collect(t, w)
	require.Len(t, events, 2)
	assert.Equal(t, conditionCreated, events[0].Facts["condition"])
	assert.Equal(t, "sales.a%20view", events[0].Target.Name, "a name with a space is encoded for the target")
	assert.Equal(t, "a view", events[0].Facts["table"])
	assert.Equal(t, int64(2), events[0].Facts["added_columns"])
	assert.Equal(t, "view", events[0].Facts["kind"])
	assert.Equal(t, assetMRN(cfg, "View", "shop", "sales", "a view"), events[0].Facts["mrn"], "the MRN discovery gives the view")
	assert.Equal(t, conditionDropped, events[1].Facts["condition"])
	assert.Equal(t, int64(1), events[1].Facts["dropped_columns"])
}

func TestSchemaWatchKeepsItsStartingPointWhenAReadFails(t *testing.T) {
	k := tableKey{"shop", "sales", "orders"}
	f := &fakeShapes{
		tables: map[string]map[tableKey]tableShape{
			"shop":  {k: shape("r", map[string]string{"id": "integer"}, nil)},
			"other": {{"other", "public", "t"}: shape("r", map[string]string{"id": "integer"}, nil)},
		},
		fail: map[string]error{},
	}
	w, err := newSchemaWatch(&Config{}, f, map[string]any{"schemas": []any{"shop.sales", "other.public"}})
	require.NoError(t, err)
	collect(t, w)

	// shop cannot be read: no drops reported for it, and other still reports its change.
	f.fail["shop"] = errors.New("permission denied")
	f.tables["other"][tableKey{"other", "public", "t"}] = shape("r", map[string]string{"id": "integer", "x": "text"}, nil)
	var events []pluginsdk.TriggerEvent
	err = w.poll(context.Background(), time.Now(), func(ev pluginsdk.TriggerEvent) error { events = append(events, ev); return nil })
	assert.ErrorContains(t, err, "1 of 2 databases could not be read")
	require.Len(t, events, 1)
	assert.Equal(t, "other", events[0].Facts["database"])

	// Readable again and unchanged: nothing to report.
	delete(f.fail, "shop")
	assert.Empty(t, collect(t, w))
}

func TestSchemaWatchNeedsSchemas(t *testing.T) {
	for _, params := range []map[string]any{{}, {"schemas": []any{"noschema"}}, {"schemas": []any{"a.b.c"}}, {"schemas": []any{".b"}}} {
		_, err := newSchemaWatch(&Config{}, &fakeShapes{}, params)
		assert.Error(t, err, params)
	}
}

func TestWatchRefusesUnknownTrigger(t *testing.T) {
	err := (&Source{}).Watch(context.Background(), pluginsdk.RawConfig{"host": "h", "user": "u"}, "nope", nil, nil)
	assert.ErrorContains(t, err, "unknown trigger")
}
