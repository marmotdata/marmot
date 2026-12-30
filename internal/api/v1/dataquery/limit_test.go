package dataquery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
)

func TestAStatementThatIsTooLongIsABadRequest(t *testing.T) {
	h := NewHandler(dataquery.NewService(nil, nil, nil, nil, nil, nil, dataquery.Options{}), nil, nil, nil)
	body := `{"source": "warehouse", "statement": "SELECT ` + strings.Repeat("1", 256<<10) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/query/run", strings.NewReader(body))
	got := httptest.NewRecorder()
	h.query(got, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, struct{ auth.Principal }{})))
	assert.Equal(t, http.StatusBadRequest, got.Code)
	assert.Contains(t, got.Body.String(), "at most 256 KB")
}
