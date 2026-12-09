package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type noRecorder struct{}

func (noRecorder) RecordSearchQuery(context.Context, string, string)               {}
func (noRecorder) RecordAssetView(context.Context, string, string, string, string) {}
func (noRecorder) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (noRecorder) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (noRecorder) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }

func TestManualWritesRefuseNonWebExternalLinksWithBadRequest(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	h := &Handler{assetService: svc}
	principal := auth.NewServiceAccountPrincipal("sa1", "automation", nil, nil)
	ctx := context.WithValue(context.Background(), common.PrincipalContextKey, principal)

	name, mrn := "orders", "mrn://table/postgresql/orders"
	created, err := svc.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"postgresql"}, CreatedBy: "test"})
	require.NoError(t, err)

	links := []asset.ExternalLink{{Name: "Run", URL: "javascript:alert(1)"}}

	t.Run("update", func(t *testing.T) {
		body, _ := json.Marshal(UpdateRequest{ExternalLinks: links})
		req := httptest.NewRequest(http.MethodPut, "/api/v1/assets/"+created.ID, bytes.NewReader(body)).WithContext(ctx)
		req.SetPathValue("id", created.ID)
		rec := httptest.NewRecorder()
		h.updateAsset(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})

	t.Run("upsert by mrn", func(t *testing.T) {
		var req UpsertRequest
		req.MRN = mrn
		req.ExternalLinks = links
		body, _ := json.Marshal(req)
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assets/by-mrn", bytes.NewReader(body)).WithContext(ctx)
		rec := httptest.NewRecorder()
		h.upsertByMRN(rec, r)
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})

	got, err := svc.Get(ctx, created.ID)
	require.NoError(t, err)
	assert.Empty(t, got.ExternalLinks)
}
