package search

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// mockIndexer implements SearchIndexer for testing.
type mockIndexer struct {
	searchFunc func(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error)
}

func (m *mockIndexer) Index(ctx context.Context, doc SearchDocument) error       { return nil }
func (m *mockIndexer) BulkIndex(ctx context.Context, docs []SearchDocument) error { return nil }
func (m *mockIndexer) BulkDelete(context.Context, []EntityRef, int64) error {
	return nil
}
func (m *mockIndexer) Search(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error) {
	return m.searchFunc(ctx, filter)
}
func (m *mockIndexer) Entities(context.Context, *EntityRef, int) ([]EntityRef, error) {
	return nil, nil
}
func (m *mockIndexer) Current(context.Context) (bool, error) { return true, nil }
func (m *mockIndexer) MarkCurrent(context.Context) error     { return nil }
func (m *mockIndexer) Healthy(ctx context.Context) bool    { return true }
func (m *mockIndexer) CreateIndex(ctx context.Context) error { return nil }
func (m *mockIndexer) Close() error                         { return nil }

// mockPGService implements Service for testing.
type mockPGService struct {
	searchFunc func(ctx context.Context, filter Filter) (*Response, error)
}

func (m *mockPGService) Search(ctx context.Context, filter Filter) (*Response, error) {
	return m.searchFunc(ctx, filter)
}

func TestExternalSearchService_TextQueryGoesToIndexer(t *testing.T) {
	indexerCalled := false
	pgCalled := false

	indexer := &mockIndexer{
		searchFunc: func(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error) {
			indexerCalled = true
			return []*Result{{ID: "es-1", Name: "ES Result"}}, 1, &Facets{
				Types:      map[ResultType]int{},
				AssetTypes: []FacetValue{},
				Providers:  []FacetValue{},
				Tags:       []FacetValue{},
			}, nil
		},
	}

	pgSvc := &mockPGService{
		searchFunc: func(ctx context.Context, filter Filter) (*Response, error) {
			pgCalled = true
			return &Response{}, nil
		},
	}

	svc := NewExternalSearchService(indexer, pgSvc, 10*time.Second)

	resp, err := svc.Search(context.Background(), Filter{Query: "test query", Limit: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !indexerCalled {
		t.Error("expected indexer to be called for text query")
	}
	if pgCalled {
		t.Error("did not expect PG service to be called for text query")
	}
	if len(resp.Results) != 1 || resp.Results[0].ID != "es-1" {
		t.Error("expected ES result")
	}
	if resp.Total != 1 {
		t.Errorf("expected total=1, got %d", resp.Total)
	}
}

func TestExternalSearchService_EmptyQueryGoesToPG(t *testing.T) {
	indexerCalled := false
	pgCalled := false

	indexer := &mockIndexer{
		searchFunc: func(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error) {
			indexerCalled = true
			return nil, 0, nil, nil
		},
	}

	pgSvc := &mockPGService{
		searchFunc: func(ctx context.Context, filter Filter) (*Response, error) {
			pgCalled = true
			return &Response{
				Results: []*Result{{ID: "pg-1", Name: "PG Result"}},
				Total:   1,
				Facets: &Facets{
					Types:      map[ResultType]int{ResultTypeAsset: 1},
					AssetTypes: []FacetValue{},
					Providers:  []FacetValue{},
					Tags:       []FacetValue{},
				},
				Limit: 20,
			}, nil
		},
	}

	svc := NewExternalSearchService(indexer, pgSvc, 10*time.Second)

	resp, err := svc.Search(context.Background(), Filter{Query: "", Limit: 20})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if indexerCalled {
		t.Error("did not expect indexer to be called for empty query")
	}
	if !pgCalled {
		t.Error("expected PG service to be called for empty query")
	}
	if len(resp.Results) != 1 || resp.Results[0].ID != "pg-1" {
		t.Error("expected PG result")
	}
}

func TestExternalSearchService_IndexerErrorPropagates(t *testing.T) {
	indexer := &mockIndexer{
		searchFunc: func(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error) {
			return nil, 0, nil, errors.New("connection refused")
		},
	}

	pgSvc := &mockPGService{
		searchFunc: func(ctx context.Context, filter Filter) (*Response, error) {
			t.Error("PG service should not be called on indexer error")
			return nil, nil
		},
	}

	svc := NewExternalSearchService(indexer, pgSvc, 10*time.Second)

	_, err := svc.Search(context.Background(), Filter{Query: "test", Limit: 20})
	if err == nil {
		t.Fatal("expected error to propagate from indexer")
	}
}

func TestExternalSearchService_DefaultLimits(t *testing.T) {
	var capturedFilter Filter

	indexer := &mockIndexer{
		searchFunc: func(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error) {
			capturedFilter = filter
			return nil, 0, &Facets{
				Types:      map[ResultType]int{},
				AssetTypes: []FacetValue{},
				Providers:  []FacetValue{},
				Tags:       []FacetValue{},
			}, nil
		},
	}

	pgSvc := &mockPGService{}
	svc := NewExternalSearchService(indexer, pgSvc, 10*time.Second)

	// Zero limit should default to 20
	_, err := svc.Search(context.Background(), Filter{Query: "test", Limit: 0})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if capturedFilter.Limit != 20 {
		t.Errorf("expected default limit=20, got %d", capturedFilter.Limit)
	}

	// Over-limit should cap at 100
	_, err = svc.Search(context.Background(), Filter{Query: "test", Limit: 200})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if capturedFilter.Limit != 100 {
		t.Errorf("expected capped limit=100, got %d", capturedFilter.Limit)
	}

	// Negative offset should default to 0
	_, err = svc.Search(context.Background(), Filter{Query: "test", Limit: 20, Offset: -5})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if capturedFilter.Offset != 0 {
		t.Errorf("expected default offset=0, got %d", capturedFilter.Offset)
	}
}

func TestExternalSearchService_UnsupportedQueriesGoToPG(t *testing.T) {
	cases := map[string]Filter{
		"popular sort":     {Query: "orders", Sort: SortPopular},
		"too long":         {Query: strings.Repeat("a", 257)},
		"owner filter":     {Query: "orders", Owners: []string{"u1"}},
		"field conditions": {Query: `orders AND @tag = "pii"`},
		"kind condition":   {Query: `@kind = "glossary" revenue`},
	}
	for name, filter := range cases {
		t.Run(name, func(t *testing.T) {
			indexer := &mockIndexer{searchFunc: func(ctx context.Context, f Filter) ([]*Result, int, *Facets, error) {
				t.Fatal("the external index should not be asked")
				return nil, 0, nil, nil
			}}
			pgCalled := false
			pg := &mockPGService{searchFunc: func(ctx context.Context, f Filter) (*Response, error) {
				pgCalled = true
				return &Response{}, nil
			}}
			svc := NewExternalSearchService(indexer, pg, time.Second)
			if _, err := svc.Search(context.Background(), filter); err != nil {
				t.Fatal(err)
			}
			if !pgCalled {
				t.Fatal("expected Postgres to answer")
			}
		})
	}
}

func TestExternalSearchService_NameSortStaysOnIndexer(t *testing.T) {
	called := false
	indexer := &mockIndexer{searchFunc: func(ctx context.Context, f Filter) ([]*Result, int, *Facets, error) {
		called = true
		return nil, 0, &Facets{}, nil
	}}
	pg := &mockPGService{searchFunc: func(ctx context.Context, f Filter) (*Response, error) {
		t.Fatal("Postgres should not be asked")
		return nil, nil
	}}
	svc := NewExternalSearchService(indexer, pg, time.Second)
	resp, err := svc.Search(context.Background(), Filter{Query: "orders", Sort: SortName})
	if err != nil {
		t.Fatal(err)
	}
	if !called || resp.Facets.Owners == nil {
		t.Fatal("expected the indexer to answer with an empty owner facet")
	}
}

func oneDocument(t *testing.T, repo *PostgresRepository, id string) *SearchDocument {
	t.Helper()
	docs, err := repo.searchDocuments(t.Context(), ` WHERE si.type = 'asset' AND si.entity_id = $1`, id)
	require.NoError(t, err)
	require.Len(t, docs, 1)
	return &docs[0]
}

func TestExternalIndexGetsWhatIsSaidOfAnAsset(t *testing.T) {
	db := pgtest.TempDB(t)
	commented(t, db, "s1", "inv_hdr", "", `{"comment": "Invoices, one row each"}`, "columns", `[{"column_name":"st","comment":"2 is overdue"}]`)
	_, err := db.Exec(t.Context(), `INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ('s1', 'st', 'Three means lapsed')`)
	require.NoError(t, err)

	doc := oneDocument(t, NewPostgresRepository(db, quietRecorder{}), "s1")
	assert.Equal(t, "Invoices, one row each", doc.Metadata["comment"])
	assert.Equal(t, []string{"st", "2", "is", "overdue", "Three", "means", "lapsed"}, strings.Fields(doc.Columns))
}

// The columns, the pages and the column a result was found by come from Postgres, whichever backend answers.
func TestExternalIndexGetsColumnsAndResultsNameThem(t *testing.T) {
	db := pgtest.TempDB(t)
	wide := []string{}
	for i := range 101 {
		wide = append(wide, fmt.Sprintf(`{"name": "col-%d"}`, i))
	}
	_, err := db.Exec(t.Context(), `
		INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at) VALUES
			('a1', 'suppliers', 'mrn://asset/table/pg/suppliers', 'table', '{postgresql}', '{}', '{}', jsonb_build_object('columns', '[{"name": "iban"}, {"name": "shipTo"}]'), 'test', now()),
			('a2', 'wide', 'mrn://asset/table/pg/wide', 'table', '{postgresql}', '{}', '{}', jsonb_build_object('columns', $1::text), 'test', now())`, "["+strings.Join(wide, ",")+"]")
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO doc_pages (entity_type, entity_id, title, content, position) VALUES ('asset', 'mrn://asset/table/pg/suppliers', 'Runbook', 'Who to call', 0)`)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})

	scanned, err := repo.ScanSearchDocuments(t.Context(), "", "", 10)
	require.NoError(t, err)
	require.Len(t, scanned, 2)
	one := oneDocument(t, repo, "a1")
	assert.Greater(t, one.Version, scanned[0].Version, "a later read is a later version")
	one.Version = scanned[0].Version
	assert.Equal(t, scanned[0], *one)
	assert.Equal(t, []string{"iban", "shipTo", "iban", "ship", "To"}, strings.Fields(one.Columns))
	require.NotNil(t, one.Documentation)
	assert.Contains(t, *one.Documentation, "Who to call")
	assert.Contains(t, scanned[1].Columns, "col-100")
	assert.NotContains(t, scanned[1].Columns, "qzq", "the joined names are for Postgres alone")
	next, err := repo.ScanSearchDocuments(t.Context(), "asset", "a1", 10)
	require.NoError(t, err)
	assert.Len(t, next, 1)

	indexer := &mockIndexer{searchFunc: func(context.Context, Filter) ([]*Result, int, *Facets, error) {
		return []*Result{{Type: ResultTypeAsset, ID: "a1", Name: "suppliers"}}, 1, &Facets{}, nil
	}}
	svc := NewExternalSearchService(indexer, NewService(repo), time.Second)
	for query, column := range map[string]string{"iban": "iban", "ship": "shipTo", "supplier": ""} {
		resp, err := svc.Search(t.Context(), Filter{Query: query})
		require.NoError(t, err)
		assert.Equal(t, column, resp.Results[0].MatchedColumn, query)
	}
}
