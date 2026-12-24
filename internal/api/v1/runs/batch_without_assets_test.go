package runs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The CLI and scheduled runs send the batch after every successful discovery, so a discovery that found no assets still reaches the batch endpoint.

const (
	ordersMRN    = "mrn://asset/table/postgresql/orders"
	customersMRN = "mrn://asset/table/postgresql/customers"
)

type batchEnv struct {
	handler *Handler
	runs    runs.Service
	assets  asset.Service
}

func newBatchEnv(t *testing.T) batchEnv {
	t.Helper()
	pool := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(pool, quietRecorder{}))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	svc := runs.NewService(runs.NewPostgresRepository(pool), assets, lineageService, nil, nil, quietRecorder{})
	return batchEnv{handler: &Handler{runService: svc}, runs: svc, assets: assets}
}

// post starts a run of pipeline and sends body, with the run's names filled in, to the batch handler.
func (e batchEnv) post(t *testing.T, pipeline, body string) (int, BatchCreateResponseBody) {
	t.Helper()
	ctx := context.Background()
	run, err := e.runs.StartRun(ctx, pipeline, "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)

	var fields map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &fields))
	fields["pipeline_name"] = pipeline
	fields["source_name"] = "postgresql"
	fields["run_id"] = run.RunID
	encoded, err := json.Marshal(fields)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/assets/batch", strings.NewReader(string(encoded)))
	rec := httptest.NewRecorder()
	e.handler.batchCreateAssets(rec, req)

	var got BatchCreateResponseBody
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), rec.Body.String())
	}
	require.NoError(t, e.runs.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	return rec.Code, got
}

// BatchCreateResponseBody is the part of the batch response these tests read.
type BatchCreateResponseBody struct {
	Assets               []runs.AssetResult   `json:"assets"`
	Lineage              []runs.LineageResult `json:"lineage"`
	StaleEntitiesRemoved []string             `json:"stale_entities_removed"`
	Warnings             []string             `json:"warnings"`
}

const twoTables = `{"assets":[
	{"name":"orders","type":"Table","providers":["PostgreSQL"]},
	{"name":"customers","type":"Table","providers":["PostgreSQL"]}
]}`

func (e batchEnv) exists(t *testing.T, m string) bool {
	t.Helper()
	found, err := e.assets.GetByMRNs(context.Background(), []string{m})
	require.NoError(t, err)
	return found[m] != nil
}

func TestBatchCreate_AcceptsLineageWithoutAssets(t *testing.T) {
	for name, body := range map[string]string{
		"empty list":   `{"assets":[],"lineage":[{"source":"` + customersMRN + `","target":"` + ordersMRN + `","type":"FOREIGN_KEY"}]}`,
		"absent field": `{"lineage":[{"source":"` + customersMRN + `","target":"` + ordersMRN + `","type":"FOREIGN_KEY"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newBatchEnv(t)
			code, _ := e.post(t, "warehouse", twoTables)
			require.Equal(t, http.StatusOK, code)

			code, got := e.post(t, "dbt", body)

			require.Equal(t, http.StatusOK, code)
			assert.Empty(t, got.Assets)
			require.Len(t, got.Lineage, 1)
			assert.Equal(t, runs.StatusCreated, got.Lineage[0].Status)
		})
	}
}

// A batch that carries nothing at all may come from a source that could not be read, so it removes nothing unless its sender says that everything was.
func TestBatchCreate_AcceptsAnEmptyBatchAndKeepsWhatTheSourceSentBefore(t *testing.T) {
	e := newBatchEnv(t)
	code, _ := e.post(t, "warehouse", twoTables)
	require.Equal(t, http.StatusOK, code)

	code, got := e.post(t, "warehouse", `{}`)

	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, got.StaleEntitiesRemoved)
	require.Len(t, got.Warnings, 1)
	assert.Contains(t, got.Warnings[0], "Marmot kept the 2 assets it had")
	assert.True(t, e.exists(t, ordersMRN))
	assert.True(t, e.exists(t, customersMRN))
}

func TestBatchCreate_AnEmptyBatchRemovesNothingUnlessAskedTo(t *testing.T) {
	e := newBatchEnv(t)
	code, _ := e.post(t, "warehouse", twoTables)
	require.Equal(t, http.StatusOK, code)
	require.True(t, e.exists(t, ordersMRN))

	code, got := e.post(t, "warehouse", `{"read_in_full":true}`)

	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, got.StaleEntitiesRemoved)
	require.Len(t, got.Warnings, 1)
	assert.Contains(t, got.Warnings[0], "Marmot kept the 2 assets it had")

	code, got = e.post(t, "warehouse", `{"remove_all":true}`)

	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, got.Warnings)
	assert.ElementsMatch(t, []string{ordersMRN, customersMRN}, got.StaleEntitiesRemoved)
	assert.False(t, e.exists(t, ordersMRN))
	assert.False(t, e.exists(t, customersMRN))
}

func TestBatchCreate_KeepsThePartsTheRunCouldNotRead(t *testing.T) {
	e := newBatchEnv(t)
	code, _ := e.post(t, "warehouse", twoTables)
	require.Equal(t, http.StatusOK, code)

	code, got := e.post(t, "warehouse", `{"assets":[{"name":"orders","type":"Table","providers":["PostgreSQL"]}],"not_read":[{"under":"`+customersMRN+`","reason":"The role can't read customers."}]}`)

	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, got.StaleEntitiesRemoved)
	assert.Equal(t, []string{"The role can't read customers. Marmot kept the asset it already had from there."}, got.Warnings)
	assert.True(t, e.exists(t, customersMRN))

	code, _ = e.post(t, "warehouse", `{"not_read":[{"under":"`+customersMRN+`","reason":"The role can't read customers."}]}`)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.True(t, e.exists(t, ordersMRN))
}
