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
