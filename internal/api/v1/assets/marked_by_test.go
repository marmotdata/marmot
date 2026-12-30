package assets

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
)

func TestAVisitorDoesNotSeeWhoMarkedAField(t *testing.T) {
	m := newMarked(t)
	m.h.assetRuleService = noLinks{}
	m.with(map[string]string{"columns": `[{"name":"theme","type":"keyword"}]`})
	m.before("columns", "theme")
	someone, visitor := auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"}), auth.NewUserPrincipal(&user.User{Username: "anonymous"})
	for name, handle := range map[string]http.HandlerFunc{"its markers": m.h.listFieldAnnotations, "the asset": func(w http.ResponseWriter, r *http.Request) {
		a, err := m.h.assetService.Get(r.Context(), m.id)
		require.NoError(t, err)
		common.RespondJSON(w, http.StatusOK, m.h.enrichAssetResponse(r, a))
	}} {
		w := m.as(someone, http.MethodGet, nil, handle)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"updated_by":"ada"`, name)
		w = m.as(visitor, http.MethodGet, nil, handle)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"pii":true`, name)
		assert.NotContains(t, strings.ReplaceAll(w.Body.String(), m.id, ""), "ada", name, "the id may have these letters")
	}
}

func TestAVisitorDoesNotSeeWhoCreatedAnAsset(t *testing.T) {
	m := newMarked(t)
	m.h.assetRuleService = noLinks{}
	m.with(map[string]string{"columns": `[{"name":"theme","type":"keyword"}]`})
	_, err := m.db.Exec(t.Context(), `UPDATE assets SET created_by = 'ada' WHERE id = $1`, m.id)
	require.NoError(t, err)
	someone, visitor := auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"}), auth.NewUserPrincipal(&user.User{Username: "anonymous"})
	for name, handle := range map[string]http.HandlerFunc{
		"the asset": func(w http.ResponseWriter, r *http.Request) {
			a, err := m.h.assetService.Get(r.Context(), m.id)
			require.NoError(t, err)
			common.RespondJSON(w, http.StatusOK, m.h.enrichAssetResponse(r, a))
		},
		"a batch": m.h.batchGetAssets,
	} {
		body := BatchGetRequest{IDs: []string{m.id}}
		w := m.as(someone, http.MethodPost, body, handle)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), `"created_by":"ada"`, name)
		w = m.as(visitor, http.MethodPost, body, handle)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), m.id, name)
		assert.NotContains(t, strings.ReplaceAll(w.Body.String(), m.id, ""), "ada", name, "the id may have these letters")
	}
	ada := "ada"
	w := m.as(visitor, http.MethodGet, nil, func(w http.ResponseWriter, r *http.Request) {
		respondTerms(w, r, []asset.AssetTerm{{TermName: "Shade", CreatedBy: &ada, CreatedByUsername: &ada}})
	})
	assert.Contains(t, w.Body.String(), "Shade")
	assert.NotContains(t, w.Body.String(), "ada")
}

type named struct{ user.Service }

func (named) Get(context.Context, string) (*user.User, error) { return &user.User{Name: "Ada"}, nil }

func TestAVisitorDoesNotSeeWhoWroteOfAnAsset(t *testing.T) {
	m := newMarked(t)
	m.h.userService = named{}
	_, err := m.db.Exec(t.Context(), `INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, 'api:user:u7', 'manual', '{}')`, m.id)
	require.NoError(t, err)
	w := m.as(auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"}), http.MethodGet, nil, m.h.getIdentity)
	assert.Contains(t, w.Body.String(), `"principal_name":"Ada"`)
	w = m.as(auth.NewUserPrincipal(&user.User{Username: "anonymous"}), http.MethodGet, nil, m.h.getIdentity)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"kind":"api"`)
	assert.NotContains(t, w.Body.String(), "Ada")
}

func TestAVisitorDoesNotSeeWhoSaidThatATableIsNotAboutPeople(t *testing.T) {
	m := newMarked(t)
	m.h.assetRuleService = noLinks{}
	m.h.WithMeasured(tablefacts.NewReader(m.db, m.h.assetService, m.h.details, nothingMarked{}))
	m.with(map[string]string{"columns": `[{"name":"theme","type":"keyword"}]`})
	a, err := m.h.assetService.Get(t.Context(), m.id)
	require.NoError(t, err)
	require.NoError(t, m.h.details.SayNotPeople(t.Context(), m.id, assetdetail.NotPeople{Name: *a.Name, By: "oliver", At: time.Now()}))
	someone, visitor := auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"}), auth.NewUserPrincipal(&user.User{Username: "anonymous"})
	for name, handle := range map[string]http.HandlerFunc{"its markers": m.h.listFieldAnnotations, "the asset": func(w http.ResponseWriter, r *http.Request) {
		common.RespondJSON(w, http.StatusOK, m.h.enrichAssetResponse(r, a))
	}} {
		assert.Contains(t, m.as(someone, http.MethodGet, nil, handle).Body.String(), `"not_by":"oliver"`, name)
		w := m.as(visitor, http.MethodGet, nil, handle)
		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, w.Body.String(), "oliver", name, "a name that no id can hold")
	}
}
