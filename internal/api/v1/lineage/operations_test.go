package lineage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingService captures the column lineage handed to CreateDeclaredLineage.
type recordingService struct {
	lineage.Service
	columnLineage [][]lineage.ColumnEdge
}

func (s *recordingService) CreateDeclaredLineage(_ context.Context, _, _, _, _, _ string, columnLineage []lineage.ColumnEdge) (string, error) {
	s.columnLineage = append(s.columnLineage, columnLineage)
	return "edge-1", nil
}

func (s *recordingService) DeclareLineage(ctx context.Context, source, target, lineageType, jobMRN, declaredBy string, columnLineage []lineage.ColumnEdge) (lineage.DeclareOutcome, error) {
	id, err := s.CreateDeclaredLineage(ctx, source, target, lineageType, jobMRN, declaredBy, columnLineage)
	return lineage.DeclareOutcome{EdgeID: id}, err
}

func TestCreateDirectLineageStoresColumnLineage(t *testing.T) {
	columns := []lineage.ColumnEdge{{FromColumns: []string{"id"}, ToColumn: "customer_id", Transform: "identity"}}
	edge := lineage.LineageEdge{Source: "postgres://db/public/a", Target: "postgres://db/public/b", ColumnLineage: columns}

	tests := []struct {
		name    string
		handler func(h *Handler) http.HandlerFunc
		body    any
	}{
		{name: "direct", handler: func(h *Handler) http.HandlerFunc { return h.createDirectLineage }, body: edge},
		{name: "batch", handler: func(h *Handler) http.HandlerFunc { return h.batchCreateLineage }, body: []lineage.LineageEdge{edge}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &recordingService{}
			h := &Handler{lineageService: svc}

			body, err := json.Marshal(tt.body)
			require.NoError(t, err)

			rec := httptest.NewRecorder()
			tt.handler(h)(rec, httptest.NewRequest(http.MethodPost, "/api/v1/lineage/"+tt.name, bytes.NewReader(body)))

			require.Equal(t, http.StatusOK, rec.Code)
			require.Len(t, svc.columnLineage, 1)
			assert.Equal(t, columns, svc.columnLineage[0])
		})
	}
}

// failingEdgeService fails to write the edges whose source it names.
type failingEdgeService struct {
	recordingService
	failCreate, failCheck string
}

func (s *failingEdgeService) DeclareLineage(ctx context.Context, source, target, lineageType, jobMRN, declaredBy string, columnLineage []lineage.ColumnEdge) (lineage.DeclareOutcome, error) {
	if source == s.failCheck {
		return lineage.DeclareOutcome{}, errors.New("connection reset")
	}
	if source == s.failCreate {
		return lineage.DeclareOutcome{}, errors.New("insert or update on table \"lineage_edges\" violates foreign key constraint")
	}
	return s.recordingService.DeclareLineage(ctx, source, target, lineageType, jobMRN, declaredBy, columnLineage)
}

func TestBatchLineageReportsEveryEdge(t *testing.T) {
	svc := &failingEdgeService{failCreate: "mrn://asset/table/postgresql/unknown", failCheck: "mrn://asset/table/postgresql/flaky"}
	h := &Handler{lineageService: svc}
	edges := []lineage.LineageEdge{
		{Source: "mrn://asset/table/postgresql/a", Target: "mrn://asset/table/postgresql/b"},
		{Source: "mrn://asset/table/postgresql/unknown", Target: "mrn://asset/table/postgresql/b"},
		{Source: "mrn://asset/table/postgresql/flaky", Target: "mrn://asset/table/postgresql/b"},
	}

	rec := post(t, h.batchCreateLineage, marshal(t, edges), nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var results []BatchLineageResult
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &results))
	require.Len(t, results, len(edges), "every edge sent has a result")

	assert.Equal(t, "created", results[0].Status)
	assert.Empty(t, results[0].Error)
	for _, r := range results[1:] {
		assert.Equal(t, "failed", r.Status, r.Edge.Source)
		assert.NotEmpty(t, r.Error, r.Edge.Source)
		assert.NotContains(t, r.Error, "lineage_edges", "database detail stays in the server log")
	}
	assert.Equal(t, edges[1].Source, results[1].Edge.Source)
	assert.Equal(t, edges[2].Source, results[2].Edge.Source)
}

type noLookups struct{ lookups.Recorder }

func (noLookups) Record(context.Context, lookups.Category) {}

func (*recordingService) GetAssetLineage(context.Context, string, int, string) (*lineage.LineageResponse, error) {
	return &lineage.LineageResponse{Nodes: []lineage.LineageNode{{ID: "a", Asset: &asset.Asset{ID: "a", CreatedBy: "ada"}}, {ID: "gone"}}, Edges: []lineage.LineageEdge{{ID: "e", DeclaredBy: "ada"}}}, nil
}

func TestAVisitorDoesNotSeeWhoCreatedAnAssetInItsLineage(t *testing.T) {
	h := &Handler{lineageService: &recordingService{}, lookups: noLookups{}}
	ask := func(p auth.Principal) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/lineage/assets/a", nil)
		req.SetPathValue("id", "a")
		rec := httptest.NewRecorder()
		h.getAssetLineage(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, p)))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	assert.Contains(t, ask(auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"})), "ada")
	assert.NotContains(t, ask(auth.NewUserPrincipal(&user.User{Username: "anonymous"})), "ada")
}

func (*recordingService) GetDirectLineage(context.Context, string) (*lineage.LineageEdge, error) {
	return &lineage.LineageEdge{ID: "e", DeclaredBy: "ada"}, nil
}

func TestAVisitorDoesNotSeeWhoDeclaredALink(t *testing.T) {
	h := &Handler{lineageService: &recordingService{}, lookups: noLookups{}}
	for name, handle := range map[string]http.HandlerFunc{"the lineage": h.getAssetLineage, "the link": h.getDirectLineage} {
		ask := func(p auth.Principal) string {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/lineage/direct/e", nil)
			req.SetPathValue("id", "e")
			rec := httptest.NewRecorder()
			handle(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, p)))
			require.Equal(t, http.StatusOK, rec.Code)
			return rec.Body.String()
		}
		assert.Contains(t, ask(auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"})), `"declared_by":"ada"`, name)
		assert.NotContains(t, ask(auth.NewUserPrincipal(&user.User{Username: "anonymous"})), "ada", name)
	}
}
