package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestUpsertByMRNAddsOwnersToAnExistingAsset(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	teams := team.NewService(team.NewPostgresRepository(db))
	h := &Handler{assetService: svc, teamService: teams}
	principal := auth.NewServiceAccountPrincipal("sa1", "automation", nil, nil)
	ctx := context.WithValue(context.Background(), common.PrincipalContextKey, principal)

	name, mrn := "orders", "mrn://table/postgresql/orders"
	created, err := svc.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "table", Providers: []string{"postgresql"}, CreatedBy: "test"})
	require.NoError(t, err)

	uiTeam, err := teams.CreateTeam(ctx, "Finance", "", nil)
	require.NoError(t, err)
	require.NoError(t, teams.AddAssetOwner(ctx, created.ID, team.OwnerTypeTeam, uiTeam.ID))
	dataTeam, err := teams.CreateTeam(ctx, "Data platform", "", nil)
	require.NoError(t, err)

	put := func(owners []CreateOwner) *httptest.ResponseRecorder {
		var req UpsertRequest
		req.MRN = mrn
		req.Owners = owners
		body, _ := json.Marshal(req)
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assets/by-mrn", bytes.NewReader(body)).WithContext(ctx)
		rec := httptest.NewRecorder()
		h.upsertByMRN(rec, r)
		return rec
	}

	for i := 0; i < 2; i++ {
		rec := put([]CreateOwner{{Type: team.OwnerTypeTeam, ID: dataTeam.ID}})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}

	owners, err := teams.ListAssetOwners(ctx, created.ID)
	require.NoError(t, err)
	ids := make([]string, 0, len(owners))
	for _, o := range owners {
		ids = append(ids, o.ID)
	}
	assert.ElementsMatch(t, []string{uiTeam.ID, dataTeam.ID}, ids)

	rec := put([]CreateOwner{{Type: "group", ID: dataTeam.ID}})
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	rec = put([]CreateOwner{{Type: team.OwnerTypeTeam, ID: "0b8f3c2a-1d4e-4f5a-8b6c-7d8e9f0a1b2c"}})
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}
