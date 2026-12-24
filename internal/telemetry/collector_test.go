package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// ingest records every report sent to it.
type ingest struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (i *ingest) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		i.mu.Lock()
		i.bodies = append(i.bodies, body)
		i.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (i *ingest) reports() [][]byte {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([][]byte(nil), i.bodies...)
}

func TestDisabledTelemetrySendsNothingAndAsksForNoPlugins(t *testing.T) {
	var got ingest
	srv := got.server(t)
	asked := 0
	c := NewCollector(nil, CollectorConfig{
		Enabled:  false,
		Endpoint: srv.URL,
		Interval: time.Millisecond,
		CommunityPlugins: func(context.Context) []CommunityPlugin {
			asked++
			return []CommunityPlugin{{ID: "kelp-data/warehouse", Version: "0.2.0"}}
		},
	}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("a disabled collector kept running")
	}

	assert.Empty(t, got.reports())
	assert.Zero(t, asked)
}

func TestReportNamesOnlyTheCommunityPluginsItIsGiven(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	_, err := db.Exec(ctx, `INSERT INTO runs (pipeline_name, source_name, run_id) VALUES ('billing', 'someone/internal-billing', 'r1'), ('warehouse', 'kelp-data/warehouse', 'r2'), ('pg', 'postgresql', 'r3')`)
	require.NoError(t, err)

	var got ingest
	srv := got.server(t)
	c := NewCollector(db, CollectorConfig{
		Enabled:  true,
		Endpoint: srv.URL,
		Interval: time.Hour,
		Version:  "0.17.0",
		CommunityPlugins: func(context.Context) []CommunityPlugin {
			return []CommunityPlugin{{ID: "kelp-data/warehouse", Version: "0.2.0"}}
		},
	}, nil)
	installID, err := GetOrCreateInstallID(ctx, db)
	require.NoError(t, err)
	c.sendOnce(ctx, installID)

	reports := got.reports()
	require.Len(t, reports, 1)
	assert.NotContains(t, string(reports[0]), "internal-billing")

	var sent struct {
		ConnectorCounts  map[string]int    `json:"connector_counts"`
		CommunityPlugins []CommunityPlugin `json:"community_plugins"`
	}
	require.NoError(t, json.Unmarshal(reports[0], &sent))
	assert.Equal(t, []CommunityPlugin{{ID: "kelp-data/warehouse", Version: "0.2.0"}}, sent.CommunityPlugins)
	assert.Equal(t, map[string]int{"postgresql": 1, communityOther: 2}, sent.ConnectorCounts)
}

func TestReportLeavesOutCommunityPluginsWhenNoneAreListed(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	var got ingest
	srv := got.server(t)
	c := NewCollector(db, CollectorConfig{
		Enabled:          true,
		Endpoint:         srv.URL,
		Interval:         time.Hour,
		CommunityPlugins: func(context.Context) []CommunityPlugin { return nil },
	}, nil)
	installID, err := GetOrCreateInstallID(ctx, db)
	require.NoError(t, err)
	c.sendOnce(ctx, installID)

	reports := got.reports()
	require.Len(t, reports, 1)
	assert.NotContains(t, string(reports[0]), "community_plugins")
}

func TestTheSampleCompanyIsNotCounted(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	count := func() Payload { p, _ := NewCollector(db, CollectorConfig{}, nil).buildPayload(ctx, "x"); return p }
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES
			('00000000-0000-0000-0000-000000000001', 'bookings', 'mrn://asset/table/postgresql/a', 'Table', '{PostgreSQL}', 'x'), ('00000000-0000-0000-0000-000000000002', 'films', 'mrn://asset/table/postgresql/b', 'Table', '{PostgreSQL}', 'x'),
			('00000000-0000-0000-0000-000000000003', 'mine', 'mrn://asset/table/mysql/c', 'Table', '{MySQL}', 'x');
		INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('00000000-0000-0000-0000-00000000000d', now(), 'DIRECT', '{}');
		INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type) VALUES ('00000000-0000-0000-0000-00000000000d', 'mrn://asset/table/postgresql/a', 'mrn://asset/table/postgresql/b', 'DIRECT'), ('00000000-0000-0000-0000-00000000000d', 'mrn://asset/table/postgresql/a', 'mrn://asset/table/mysql/c', 'DIRECT');
		INSERT INTO runs (id, pipeline_name, source_name, run_id) VALUES ('00000000-0000-0000-0000-00000000000a', 'cinemas', 'postgresql', 'r1'), ('00000000-0000-0000-0000-00000000000b', 'mine', 'postgresql', 'r2');
		INSERT INTO ingestion_schedules (id, name, plugin_id, config, cron_expression) VALUES ('00000000-0000-0000-0000-00000000000c', 'cinemas', 'postgresql', '{"host": "sample"}', '');
		INSERT INTO ingestion_job_runs (schedule_id, plugin_run_id, status, created_by) VALUES ('00000000-0000-0000-0000-00000000000c', '00000000-0000-0000-0000-00000000000a', 'succeeded', 'x')`)
	require.NoError(t, err)
	all := count()
	assert.Equal(t, []int{3, 2, 2}, []int{all.AssetCount, all.LineageEdges, all.ConnectorCounts["postgresql"]}, "without a sample everything counts")

	_, err = db.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ('sample', '{"state": "loaded", "host": "sample", "pipeline": "00000000-0000-0000-0000-00000000000c", "assets": ["00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"]}')`)
	require.NoError(t, err)
	mine := count()
	assert.Equal(t, []int{1, 1, 1}, []int{mine.AssetCount, mine.LineageEdges, mine.ConnectorCounts["postgresql"]})

	_, err = db.Exec(ctx, `UPDATE instance_settings SET value = '{"state": "absent"}' WHERE key = 'sample'`)
	require.NoError(t, err)
	assert.Equal(t, 3, count().AssetCount, "a removed sample hides nothing")
}
