package metrics

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestViewsOfWhatIsGoneAreNotNamed(t *testing.T) {
	db := pgtest.TempDB(t)
	store := NewPostgresStore(db)
	now := time.Now().UTC()
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('here', 'Orders', 'mrn://asset/page/confluence/orders', 'Page', '{Confluence}', 'test')`)
	require.NoError(t, err)
	require.NoError(t, store.CreatePartition(t.Context(), now))
	view := func(id, name string) Metric {
		return Metric{Name: "asset_views_total", Type: Counter, Value: 1, Timestamp: now, Labels: map[string]string{"asset_id": id, "asset_type": "Page", "asset_name": name, "asset_provider": "Confluence"}}
	}
	require.NoError(t, store.RecordMetrics(t.Context(), []Metric{view("gone", "Lay-offs in May"), view("here", "Orders"),
		{Name: "http_requests_total", Type: Counter, Value: 1, Timestamp: now, Labels: map[string]string{"path": "/"}}}))
	span := TimeRange{Start: now.Add(-24 * time.Hour), End: now.Add(24 * time.Hour)}

	var names []string
	raw, err := store.GetMetrics(t.Context(), QueryOptions{TimeRange: span})
	require.NoError(t, err)
	require.Len(t, raw, 2, "what is no view stays")
	for _, m := range raw {
		names = append(names, m.Labels["asset_name"])
	}
	summed, err := store.GetAggregatedMetrics(t.Context(), QueryOptions{TimeRange: span, MetricNames: []string{"asset_views_total"}})
	require.NoError(t, err)
	require.Len(t, summed, 1)
	assert.Equal(t, "Orders", summed[0].Labels["asset_name"])
	assert.ElementsMatch(t, []string{"Orders", ""}, names)
}
