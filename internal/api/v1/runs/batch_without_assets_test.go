package runs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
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
	pool    *pgxpool.Pool
	runs    runs.Service
	assets  asset.Service
}

func newBatchEnv(t *testing.T) batchEnv {
	t.Helper()
	pool := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(pool, quietRecorder{}))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	svc := runs.NewService(runs.NewPostgresRepository(pool), assets, lineageService, nil, nil, quietRecorder{})
	return batchEnv{handler: &Handler{runService: svc}, pool: pool, runs: svc, assets: assets}
}

// post starts a run of pipeline and sends body, with the run's names filled in, to the batch handler.
func (e batchEnv) post(t *testing.T, pipeline, body string) (int, BatchCreateResponseBody) {
	t.Helper()
	return e.postAs(t, "ana", "user:ana", pipeline, body)
}

// postAs is post by a caller for a run of owner.
func (e batchEnv) postAs(t *testing.T, caller, owner, pipeline, body string) (int, BatchCreateResponseBody) {
	t.Helper()
	ctx := context.Background()
	run, err := e.runs.StartRunAs(ctx, pipeline, "postgresql", "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)

	var fields map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &fields))
	fields["pipeline_name"] = pipeline
	fields["source_name"] = "postgresql"
	fields["run_id"] = run.RunID
	encoded, err := json.Marshal(fields)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/assets/batch", strings.NewReader(string(encoded)))
	if caller != "" {
		req = req.WithContext(context.WithValue(ctx, common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: caller})))
	}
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
	assert.Contains(t, got.Warnings[0], "Marmot kept the 2 assets it knew")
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
	assert.Contains(t, got.Warnings[0], "Marmot kept the 2 assets it knew")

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

func TestBatchCreate_OnlyWhoeverStartedARunSendsWithIt(t *testing.T) {
	for owner, others := range map[string][]string{
		"user:ana":      {"", "bob", "an", "ana2"},
		"user:ana/home": {"", "bob", "an"},
		"schedule:ana":  {"", "ana"},
		"":              {"", "ana"},
	} {
		t.Run(owner, func(t *testing.T) {
			e := newBatchEnv(t)
			// Scheduled runs and those from before runs had owners send nothing through the API.
			run, err := e.runs.StartRunAs(t.Context(), "warehouse", "postgresql", "tester", owner, plugin.RawPluginConfig{})
			require.NoError(t, err)
			_, err = e.runs.ProcessEntities(t.Context(), run.RunID, []runs.CreateAssetInput{{Name: "orders", Type: "Table", Providers: []string{"PostgreSQL"}}}, nil, nil, nil, nil, "warehouse", "postgresql")
			require.NoError(t, err)
			require.NoError(t, e.runs.CompleteRun(t.Context(), run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))

			for _, other := range others {
				want := http.StatusForbidden
				if other == "" {
					want = http.StatusUnauthorized
				}
				for _, body := range []string{`{"remove_all":true}`, twoTables} {
					code, _ := e.postAs(t, other, owner, "warehouse", body)
					assert.Equal(t, want, code, "as %q", other)
				}
				assert.True(t, e.exists(t, ordersMRN), "as %q", other)
			}
		})
	}

	e := newBatchEnv(t)
	code, _ := e.postAs(t, "ana", "user:ana/home", "warehouse", twoTables)
	require.Equal(t, http.StatusOK, code)
	code, _ = e.postAs(t, "bob", "user:bob", "warehouse", `{"remove_all":true}`)
	assert.Equal(t, http.StatusOK, code, "Bob's own run")
	assert.True(t, e.exists(t, ordersMRN), "takes nothing of Ana's")
	code, _ = e.postAs(t, "ana", "user:ana/home", "warehouse", `{"remove_all":true}`)
	assert.Equal(t, http.StatusOK, code, "her own run in a zone")
	assert.False(t, e.exists(t, ordersMRN))
}

func TestBatchCreate_StoresATagOnceAndNoEmptyOne(t *testing.T) {
	e := newBatchEnv(t)
	for _, pipeline := range []string{"warehouse", "warehouse", "dbt"} {
		code, _ := e.post(t, pipeline, `{"assets":[{"name":"orders","type":"Table","providers":["PostgreSQL"],"tags":["daily","","daily","finance"]}]}`)
		require.Equal(t, http.StatusOK, code)

		found, err := e.assets.GetByMRNs(t.Context(), []string{ordersMRN})
		require.NoError(t, err)
		require.NotNil(t, found[ordersMRN])
		assert.ElementsMatch(t, []string{"daily", "finance"}, found[ordersMRN].Tags)
	}
}

func TestBatchCreate_MendsTagsStoredTwice(t *testing.T) {
	e := newBatchEnv(t)
	for range 2 {
		code, _ := e.post(t, "warehouse", `{"assets":[{"name":"orders","type":"Table","providers":["PostgreSQL"],"tags":["daily","","finance"]}]}`)
		require.Equal(t, http.StatusOK, code)
		found, err := e.assets.GetByMRNs(t.Context(), []string{ordersMRN})
		require.NoError(t, err)
		if slices.Contains(found[ordersMRN].Tags, "finance") {
			_, err = e.assets.RemoveTag(t.Context(), found[ordersMRN].ID, "finance")
			require.NoError(t, err)
			// As a release that kept empty and repeated tags left it
			_, err = e.pool.Exec(t.Context(), `UPDATE assets SET tags = '{mine,"",daily,mine}'`)
			require.NoError(t, err)
			continue
		}
		assert.Equal(t, []string{"mine", "daily"}, found[ordersMRN].Tags, "what a person took off stays off")
	}
}
