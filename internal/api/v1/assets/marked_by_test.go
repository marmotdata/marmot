package assets

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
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
		assert.NotContains(t, w.Body.String(), "ada", name)
	}
}
