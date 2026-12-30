package search

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/query"
)

// ExternalSearchService routes text queries to an external search indexer
// and browse/empty queries to the PostgreSQL-backed service.
type ExternalSearchService struct {
	indexer SearchIndexer
	pgSvc   Service
	timeout time.Duration
	// missed gives the mark that the index misses changes, for a server that started while the index did not answer. nil means the index is used from the start.
	missed func(context.Context) (string, error)
	filled atomic.Bool
}

// NewExternalSearchService creates a new service that routes queries between
// an external indexer and the existing PG search service.
func NewExternalSearchService(indexer SearchIndexer, pgSvc Service, timeout time.Duration) Service {
	return &ExternalSearchService{
		indexer: indexer,
		pgSvc:   pgSvc,
		timeout: timeout,
	}
}

// NewExternalSearchServiceOnceFilled is for a server that starts while the index does not answer: PG answers every query until a reindex has cleared the mark that the index misses changes.
func NewExternalSearchServiceOnceFilled(indexer SearchIndexer, pgSvc Service, timeout time.Duration, repo IndexRepository) Service {
	return &ExternalSearchService{indexer: indexer, pgSvc: pgSvc, timeout: timeout, missed: repo.Missed}
}

// usable reports whether the index has been filled since this server started. Once it has, it is not asked again.
func (s *ExternalSearchService) usable(ctx context.Context) bool {
	if s.missed == nil || s.filled.Load() {
		return true
	}
	if mark, err := s.missed(ctx); err != nil || mark != "" {
		return false
	}
	if !s.filled.Swap(true) {
		log.Info().Msg("The search index is filled, searching with it from now on")
	}
	return true
}

// Search routes the query based on whether there is text to search for.
// Text queries go to the external indexer; browse/empty queries go to PG.
func (s *ExternalSearchService) Search(ctx context.Context, filter Filter) (*Response, error) {
	if filter.Limit <= 0 {
		filter.Limit = 20
	} else if filter.Limit > 100 {
		filter.Limit = 100
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}

	// Empty/browse queries stay on PG, as do queries the external index cannot answer: it holds no owners or views, and it matches text only, so @field conditions would be searched as words.
	// Postgres also refuses a text that is too long.
	if filter.Query == "" || len([]rune(filter.Query)) > maxQueryLength || filter.Sort == SortPopular || len(filter.Owners) > 0 || hasFieldConditions(filter.Query) {
		return s.pgSvc.Search(ctx, filter)
	}

	if !s.usable(ctx) {
		return s.pgSvc.Search(ctx, filter)
	}

	// The external index knows nothing of who may see what, so the filter carries it.
	filter = filter.withVisibleTypes()
	if len(filter.Types) == 0 {
		return &Response{Results: []*Result{}, Facets: emptyFacets(), Limit: filter.Limit, Offset: filter.Offset}, nil
	}
	if m, ok := s.pgSvc.(mirrorLister); ok {
		hidden, err := m.MirrorAssets(ctx)
		if err != nil {
			return nil, fmt.Errorf("external search: %w", err)
		}
		filter.HiddenAssets = hidden
	}

	// Text queries go to external indexer
	searchCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	results, total, facets, err := s.indexer.Search(searchCtx, filter)
	if err != nil {
		return nil, fmt.Errorf("external search: %w", err)
	}

	if e, ok := s.pgSvc.(resultEnricher); ok {
		e.EnrichResults(ctx, results)
	}
	if n, ok := s.pgSvc.(columnNamer); ok {
		n.NameMatchedColumns(ctx, filter.Query, results)
	}
	if p, ok := s.pgSvc.(*service); ok {
		p.newFirst(ctx, filter, results)()
	}
	if facets != nil && facets.Owners == nil {
		facets.Owners = []OwnerFacetValue{}
	}

	// The index does not hold the text of documents
	documents := AllDocuments
	if slices.Contains(filter.Types, ResultTypeAsset) {
		documents = NoDocuments
	}
	return &Response{
		Results: results,
		Total:   total,
		Facets:  facets,
		Limit:   filter.Limit,
		Offset:  filter.Offset,

		DocumentsSearched: documents,
	}, nil
}

// maxQueryLength is the limit that Filter sets on its query.
const maxQueryLength = 256

// hasFieldConditions reports whether a query uses the query language's @field conditions rather than plain text.
func hasFieldConditions(q string) bool {
	if !strings.Contains(q, "@") {
		return false
	}
	if len(extractKindFilters(q)) > 0 {
		return true
	}
	parsed, err := query.NewParser().Parse(q)
	return err == nil && parsed.HasStructuredFilters()
}
