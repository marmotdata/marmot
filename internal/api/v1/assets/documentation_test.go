package assets

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Pipeline runs store their documents under sources starting "run:", which they replace and delete as they please, so a document written through the API may not take one.
func TestDocumentationRefusesTheSourcesPipelineRunsUse(t *testing.T) {
	db := pgtest.TempDB(t)
	docs := assetdocs.NewService(assetdocs.NewPostgresRepository(db))
	h := &Handler{assetDocsService: docs}
	mrn := "mrn://asset/table/postgresql/orders"

	body, _ := json.Marshal(DocumentationCreateRequest{MRN: mrn, Content: "hand", Source: "run:p/postgresql|readme"})
	rec := httptest.NewRecorder()
	h.createAssetDocumentation(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assets/documentation/", bytes.NewReader(body)))
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	body, _ = json.Marshal(BatchDocumentationRequest{Documentation: []assetdocs.Documentation{
		{MRN: mrn, Content: "hand", Source: "run:p/postgresql|readme"},
		{MRN: mrn, Content: "hand", Source: "wiki"},
	}})
	rec = httptest.NewRecorder()
	h.batchCreateDocumentation(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assets/documentation/batch", bytes.NewReader(body)))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp BatchDocumentationResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Results, 2)
	assert.Equal(t, "failed", resp.Results[0].Status)
	assert.Equal(t, "created", resp.Results[1].Status)

	stored, err := docs.Get(t.Context(), mrn)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	assert.Equal(t, "wiki", stored[0].Source)
}
