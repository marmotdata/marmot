package lineage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
)

type oneTable struct {
	lineage.Service
	a *asset.Asset
}

func (s oneTable) GetAssetLineage(context.Context, string, int, string) (*lineage.LineageResponse, error) {
	return &lineage.LineageResponse{Nodes: []lineage.LineageNode{{ID: "missing"}, {ID: s.a.ID, Asset: s.a}}}, nil
}

type wordless struct{}

func (wordless) GetTermsOf(context.Context, []string) (map[string][]asset.AssetTerm, error) {
	return nil, nil
}

func (wordless) GetByIDs(context.Context, []string) ([]*asset.Asset, error) { return nil, nil }

type quiet struct{ lookups.Recorder }

func (quiet) Record(context.Context, lookups.Category) {}

func TestTheAssistantReadsNoKeyThatWasTurnedOffInLineage(t *testing.T) {
	db := pgtest.TempDB(t)
	a := &asset.Asset{ID: "11111111-1111-1111-1111-111111111111", Metadata: map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"id"}, "referenced_table": "shop.carts", "source": "dbt"}}}}
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'orders', 'mrn://asset/table/postgresql/shop.orders', 'Table', '{PostgreSQL}', 't')`, a.ID)
	require.NoError(t, err)
	reader := tablefacts.NewReader(db, wordless{}, assetdetail.NewStore(db), nil).WithoutCounts()
	page, err := reader.Page(t.Context(), a, tablefacts.SeesAll(true), false)
	require.NoError(t, err)
	require.NoError(t, reader.TurnOff(t.Context(), a, tablefacts.SeesAll(true), page.References[0].ID, "Ana"))
	h := (&Handler{lineageService: oneTable{a: a}, lookups: quiet{}}).WithMeasured(reader)
	read := func(ctx context.Context) string {
		rec := httptest.NewRecorder()
		h.getAssetLineage(rec, httptest.NewRequest(http.MethodGet, "/api/v1/lineage/assets/"+a.ID, nil).WithContext(ctx))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	a.CreatedBy = "grace"
	as := func(u *user.User) context.Context {
		return context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(u))
	}
	ada := as(&user.User{ID: "u-1", Username: "ada"})
	assert.Contains(t, read(ada), "shop.carts")
	told := read(origin.WithAssistant(ada))
	assert.NotContains(t, told, "shop.carts")
	assert.Contains(t, told, "grace")
	for _, ctx := range []context.Context{as(&user.User{Username: "anonymous"}), origin.WithAssistant(as(&user.User{Username: "anonymous"}))} {
		a.CreatedBy = "grace"
		visitor := read(ctx)
		assert.Contains(t, visitor, a.ID)
		assert.NotContains(t, visitor, "shop.carts")
		assert.NotContains(t, visitor, "grace")
	}
}
