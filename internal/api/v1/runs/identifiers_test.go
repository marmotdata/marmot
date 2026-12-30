package runs

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

const answering = `{"assets":[{"name":"loki","type":"Service","providers":["Kubernetes"],"answers_to":[{"kind":"host","value":"loki.example.com:3100"}]}],"reached_at":[{"kind":"host","value":"203.0.113.7:6443"}]}`

func (e batchEnv) identifiers(t *testing.T) (writers []string) {
	t.Helper()
	require.NoError(t, e.pool.QueryRow(context.Background(), `SELECT COALESCE(array_agg(writer || ' ' || standing ORDER BY writer), '{}') FROM asset_identifiers`).Scan(&writers))
	return writers
}

// Who sent a batch comes from the request, and nobody else can send one into a run under its names.
func TestBatchCreate_TakesIdentifiersFromWhoeverStartedTheRun(t *testing.T) {
	for name, tc := range map[string]struct {
		caller, owner string
		code          int
		want          []string
	}{
		"their own run":           {"ana", "user:ana", http.StatusOK, []string{"run:warehouse/postgresql#user:ana 2"}},
		"their own run in a zone": {"ana", "user:ana/home", http.StatusOK, []string{"run:warehouse/postgresql#user:ana/home 2"}},
		"a scheduled run":         {"ana", "schedule:7f0c1a52-0000-4000-8000-000000000001", http.StatusForbidden, []string{}},
		"somebody else's":         {"bob", "user:ana", http.StatusForbidden, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newBatchEnv(t)
			e.runs.SetIdentifiers(assetlinks.New(e.pool, nil))
			code, got := e.postAs(t, tc.caller, tc.owner, "warehouse", answering)
			require.Equal(t, tc.code, code)
			assert.Equal(t, tc.want, e.identifiers(t))
			if tc.code == http.StatusOK {
				require.Len(t, got.Assets, 1)
				assert.Empty(t, got.Warnings)
			}
		})
	}
}

// Identifiers are fields of a run's batch and nothing else. The same words in metadata or in an OpenLineage event stay words.
func TestIdentifiersComeByNoOtherRoad(t *testing.T) {
	e := newBatchEnv(t)
	e.runs.SetIdentifiers(assetlinks.New(e.pool, nil))
	code, _ := e.post(t, "warehouse", `{"assets":[{"name":"loki","type":"Service","providers":["Kubernetes"],"metadata":{"answers_to":[{"kind":"host","value":"loki.example.com:3100"}],"points_at":[{"relation":"served_by","kind":"host","value":"loki.example.com:3100"}]}}]}`)
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, e.identifiers(t))

	event, err := lineage.ParseEvent([]byte(`{"eventType":"COMPLETE","eventTime":"2026-12-30T00:00:00Z","producer":"https://example.com","schemaURL":"https://openlineage.io/spec/2-0-2/OpenLineage.json#/$defs/RunEvent",
		"answers_to":[{"kind":"host","value":"loki.example.com:3100"}],
		"run":{"runId":"0190a1b2-0000-7000-8000-000000000001","facets":{"answers_to":[{"kind":"host","value":"loki.example.com:3100"}]}},
		"job":{"namespace":"jobs","name":"load"},
		"outputs":[{"namespace":"postgres://db.example.com:5432","name":"shop.public.orders","answers_to":[{"kind":"host","value":"loki.example.com:3100"}],"facets":{"answers_to":{"kind":"host","value":"loki.example.com:3100"}}}]}`))
	require.NoError(t, err)
	require.NoError(t, lineage.NewService(lineage.NewPostgresRepository(e.pool), e.assets).ProcessOpenLineageEvent(context.Background(), event, "openlineage"))
	assert.Empty(t, e.identifiers(t))
}
