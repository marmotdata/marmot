package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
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

// tokenOfApp knows one token that an app holds, and any other as a person's own.
type tokenOfApp struct{ auth.Service }

func (tokenOfApp) ValidateToken(_ context.Context, token string) (*auth.Claims, error) {
	if token == "app" {
		return &auth.Claims{ClientID: "some-app"}, nil
	}
	return &auth.Claims{}, nil
}

// Ask Marmot reads through the same route as people and hears less: what may be limited at its source, or is marked, stays out.
func TestDocumentationForAModelLeavesOutWhatMayBeLimited(t *testing.T) {
	db := pgtest.TempDB(t)
	docs := assetdocs.NewService(assetdocs.NewPostgresRepository(db))
	h := &Handler{assetDocsService: docs, assetService: asset.NewService(asset.NewPostgresRepository(db, noRecorder{})), authService: tokenOfApp{}}
	mrn := "mrn://asset/page/confluence/7"
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by) VALUES ('p7', 'Refunds', $1, 'Page', '{Confluence}', '{}', '{"url": "https://wiki.example.com/7"}', '{}', 'test')`, mrn)
	require.NoError(t, err)
	require.NoError(t, docs.Upsert(t.Context(), mrn, "run:nightly/atlassian|confluence", "open words", true))
	require.NoError(t, docs.Upsert(t.Context(), mrn, "run:nightly/notion|notion", "canary", false))
	require.NoError(t, docs.Upsert(t.Context(), mrn, "run:weekly/atlassian|confluence", "canary of old", false))
	require.NoError(t, docs.Create(t.Context(), assetdocs.Documentation{MRN: mrn, Source: "handbook", Content: "words by hand"}))
	manager := []user.Role{{Name: "keeper", Permissions: []user.Permission{{ResourceType: "ingestion", Action: "manage"}}}}
	readAs := func(ctx context.Context, name, token string, roles ...user.Role) string {
		ctx = context.WithValue(ctx, common.PrincipalContextKey, auth.Principal(auth.NewUserPrincipal(&user.User{ID: "u1", Username: name, Roles: roles})))
		ctx = context.WithValue(ctx, common.ContextKey("credential"), auth.Credential{Type: auth.CredentialSession})
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(mrn), nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.getAssetDocumentation(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	read := func(ctx context.Context) string { return readAs(ctx, "alice", "own", manager...) }
	person, model := read(t.Context()), read(origin.WithAssistant(t.Context()))
	assert.Contains(t, person, "canary")
	var got []AssetDocumentation
	require.NoError(t, json.Unmarshal([]byte(person), &got))
	limited := map[string]bool{}
	for _, d := range got {
		limited[d.Name] = d.Limited
	}
	// Both runs of Confluence come under one name
	assert.True(t, limited["notion"])
	for _, d := range got {
		switch d.Source {
		case "run:nightly/atlassian|confluence":
			assert.False(t, d.Limited)
		case "run:weekly/atlassian|confluence":
			assert.True(t, d.Limited)
		}
	}
	assert.NotContains(t, model, "canary")
	assert.Contains(t, model, "open words")
	assert.Contains(t, model, "can't tell who may see it")
	assert.Contains(t, model, "after the next run with a newer plugin")
	for who, heard := range map[string]string{
		"an app that signs in as somebody":      readAs(t.Context(), "alice", "app", manager...),
		"somebody without an account":           readAs(t.Context(), "anonymous", "own"),
		"somebody who may not manage ingestion": readAs(t.Context(), "bob", "own", user.Role{Name: "viewer", Permissions: []user.Permission{{ResourceType: "assets", Action: "view"}, {ResourceType: "ingestion", Action: "view"}}}),
	} {
		assert.NotContains(t, heard, "canary", who)
		assert.Contains(t, heard, "words by hand", who)
		assert.Contains(t, heard, "this link to it: https://wiki.example.com/7", who)
		assert.Contains(t, heard, "open words", who)
		assert.Contains(t, heard, `"limited":true`, who)
	}

	_, err = db.Exec(t.Context(), `UPDATE assets SET tags = '{pii}' WHERE id = 'p7'`)
	require.NoError(t, err)
	assert.NotContains(t, read(origin.WithAssistant(t.Context())), "open words")
}
