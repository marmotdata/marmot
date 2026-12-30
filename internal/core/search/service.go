package search

import (
	"context"
	"errors"
	"fmt"
	"time"

	validator "github.com/go-playground/validator/v10"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// ResultType represents the type of search result
type ResultType string // @name ResultType

const (
	ResultTypeAsset       ResultType = "asset"
	ResultTypeGlossary    ResultType = "glossary"
	ResultTypeTeam        ResultType = "team"
	ResultTypeDataProduct ResultType = "data_product"
	// ResultTypeTask is an agent Marmot runs, which can also be asked for as "agent". It is gated: see RegisterGate.
	ResultTypeTask ResultType = "task"
)

// Result represents a unified search result
type Result struct {
	Type        ResultType             `json:"type"`
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Description *string                `json:"description,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	URL         string                 `json:"url"`
	Rank        float32                `json:"rank"`
	UpdatedAt   *time.Time             `json:"updated_at,omitempty"`

	// Owners are the people and teams that own an asset, glossary term or data product.
	Owners []ResultOwner `json:"owners,omitempty"`
	// Popularity is an asset's level from 0 to 4, from its views over the last 30 days.
	Popularity *int `json:"popularity,omitempty"`
	// RowCount is an asset's row count where its source reports one.
	RowCount *int64 `json:"row_count,omitempty"`
	// ColumnCount is how many columns or top-level fields an asset's schema has, where it can be read.
	ColumnCount *int `json:"column_count,omitempty"`
	// Partitions is how many partitions hold the rows of a partitioned table. A search that finds the table leaves them out, but for one it asks for by name.
	Partitions int `json:"partitions,omitempty"`
	// Span is what the column that says what period a table's rows are about runs from and to, where Marmot read it.
	Span *ResultSpan `json:"span,omitempty"`
	// Replaced is the table that somebody said replaces this one.
	Replaced *asset.Replaced `json:"replaced,omitempty"`
	// MatchedColumn is the column an asset was found by, when nothing else shown of it has the word searched for.
	MatchedColumn string `json:"matched_column,omitempty"`
	// MatchedComment is what an asset's source says of it, when the word searched for is there and in nothing else shown of it.
	MatchedComment string `json:"matched_comment,omitempty"`
	// MatchedPassage is where the text of an asset's document has the word searched for, when nothing else shown of the asset has it.
	MatchedPassage *MatchedPassage `json:"matched_passage,omitempty"`
	// Stale is set on assets: true when the pipeline that refreshes it has missed more than two runs' worth of time.
	Stale *bool `json:"stale,omitempty"`
	// LinkedAssetCount is how many assets a glossary term is linked to.
	LinkedAssetCount *int `json:"linked_asset_count,omitempty"`
	// AssetCount is how many assets a data product holds or a team owns.
	AssetCount *int `json:"asset_count,omitempty"`
	// MemberCount is how many people are in a team.
	MemberCount *int `json:"member_count,omitempty"`
} // @name Result

// MatchedPassage is a short piece of a document that a source holds, such as an issue or a README.
type MatchedPassage struct {
	Text string `json:"text"`
	// Source is what the document came from, such as GitHub.
	Source string `json:"source"`
	// UpdatedAt is when Marmot last read a change of the document.
	UpdatedAt time.Time `json:"updated_at"`
} // @name SearchMatchedPassage

// ResultOwner is a person or team that owns a search result.
type ResultOwner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"` // "user" or "team"
	// Closed is whether the person's account is closed.
	Closed bool `json:"-"`
} // @name SearchResultOwner

// ResultSpan is the lowest and the highest value of a column that names a period or a day.
type ResultSpan struct {
	Column string `json:"column"`
	First  string `json:"first"`
	Last   string `json:"last"`
} // @name SearchResultSpan

// Sort orders search results.
type Sort string

const (
	// SortRelevance ranks by match quality, or by most recently updated when there is no text to match.
	SortRelevance Sort = "relevance"
	// SortPopular ranks assets by views over the last 30 days; other kinds have none and follow.
	SortPopular Sort = "popular"
	// SortUpdated ranks by most recently updated.
	SortUpdated Sort = "updated"
	// SortName orders alphabetically by name.
	SortName Sort = "name"
)

// ParseSort reads a sort parameter, reporting false for values it does not know.
func ParseSort(v string) (Sort, bool) {
	switch Sort(v) {
	case "", SortRelevance:
		return SortRelevance, true
	case SortPopular, SortUpdated, SortName:
		return Sort(v), true
	}
	return "", false
}

// Part is what of its answer a search gives. The results come from an index where the counts read every match, so whoever shows them can ask for one and then the other.
type Part string

const (
	// PartResults leaves out the total and the facets.
	PartResults Part = "results"
	// PartCounts leaves out the results of a listing. Those of a search with words come from the same matches, so it gives them too.
	PartCounts Part = "counts"
)

// Filter represents search filter options
type Filter struct {
	Query      string       `json:"query" validate:"omitempty,max=256"` // Optional query for full-text search
	Types      []ResultType `json:"types,omitempty"`
	AssetTypes []string     `json:"asset_types,omitempty"` // Filter assets by type (TABLE, VIEW, etc.)
	Providers  []string     `json:"providers,omitempty"`   // Filter assets by provider
	Tags       []string     `json:"tags,omitempty"`        // Filter assets by tags
	Owners     []string     `json:"owners,omitempty"`      // Filter by owning user or team ID
	Sort       Sort         `json:"sort,omitempty"`
	Limit      int          `json:"limit" validate:"omitempty,gte=1,lte=100"`
	Offset     int          `json:"offset" validate:"omitempty,gte=0"`
	Part       Part         `json:"part,omitempty" validate:"omitempty,oneof=results counts"`

	// Viewer is who the search is for, set by the caller and never from the request. Without one, results leave out every type that needs a permission.
	Viewer auth.Principal `json:"-" validate:"-"`
	// EveryAsset keeps the partitions of the tables found and the assets that stand for agents, which a search of everything leaves out.
	EveryAsset bool `json:"-" validate:"-"`
	// HiddenAssets are the ids of assets to leave out, set by the search service.
	HiddenAssets []string `json:"-" validate:"-"`
	// Peek says that the last result asked for is only there to tell that another page exists, so it stays last.
	Peek  bool `json:"-" validate:"-"`
	fold  asset.Fold
	texts foundTexts
	// alike has names count that are only a little like the text.
	alike bool
}

type FacetValue struct {
	Value string `json:"value"`
	Count int    `json:"count"`
	// AtLeast says that more may match than the count, which is then of the first matches only. A count of 0 says that it is not known.
	AtLeast bool `json:"at_least,omitempty"`
} // @name FacetValue

// OwnerFacetValue is an owner in the owner facet, with the name and kind to show it by.
type OwnerFacetValue struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Kind  string `json:"kind"` // "user" or "team"
	Count int    `json:"count"`
	// AtLeast is as in FacetValue.
	AtLeast bool `json:"at_least,omitempty"`
} // @name OwnerFacetValue

type Facets struct {
	Types map[ResultType]int `json:"types"`
	// TypesAtLeast are the kinds of which more may match than types says, or some may when it leaves one out.
	TypesAtLeast []ResultType      `json:"types_at_least,omitempty"`
	AssetTypes   []FacetValue      `json:"asset_types"`
	Providers    []FacetValue      `json:"providers"`
	Tags         []FacetValue      `json:"tags"`
	Owners       []OwnerFacetValue `json:"owners"`
} // @name Facets

type Response struct {
	Results []*Result `json:"results"`
	Total   int       `json:"total"`
	Facets  *Facets   `json:"facets"`
	Limit   int       `json:"limit"`
	Offset  int       `json:"offset"`
	// DocumentsSearched is left out when the text of every document was looked at, as far as this search has a use for it. "some" and "none" say that a document with the words may be missing.
	DocumentsSearched DocumentsSearched `json:"documents_searched,omitempty" swaggertype:"string" enums:"some,none"`
	// TotalAtLeast says that more may match than the total: a search with words or conditions counts its first 1,000 matches, and one that runs out of time what it has found.
	TotalAtLeast bool `json:"total_at_least,omitempty"`
	// Incomplete says that the search ran out of time, so something that matches may be missing.
	Incomplete bool `json:"incomplete,omitempty"`
} // @name SearchResponse

// ErrTooSlow is a search that found nothing before its time was up, which says nothing of whether something matches.
var ErrTooSlow = errors.New("the search took too long")

// Searched says how much a search looked at.
type Searched struct {
	Documents DocumentsSearched
	// TotalAtLeast and Incomplete are those of the Response.
	TotalAtLeast, Incomplete bool
}

// DocumentsSearched says how much of the text of documents a search looked at.
type DocumentsSearched string

const (
	AllDocuments  DocumentsSearched = ""
	SomeDocuments DocumentsSearched = "some"
	NoDocuments   DocumentsSearched = "none"
)

type Service interface {
	Search(ctx context.Context, filter Filter) (*Response, error)
}

// resultEnricher adds the per-kind details (owners, counts and asset signals) to a page of results. Both search paths share it so results read the same whichever backend answered.
type resultEnricher interface {
	EnrichResults(ctx context.Context, results []*Result)
}

// columnNamer sets the column that each result was found by. Postgres does it for both search paths, as it holds the schemas.
type columnNamer interface {
	NameMatchedColumns(ctx context.Context, searchQuery string, results []*Result)
}

type service struct {
	repo      Repository
	validator *validator.Validate
	reads     ReadCounts
	replaced  ReplacedTables
	orderTime time.Duration
}

// Option sets what a search can do without.
type Option func(*service)

// WithReads has tables that nobody reads go after others of their name.
func WithReads(reads ReadCounts) Option {
	return func(s *service) { s.reads = reads }
}

// WithReplaced has what replaces another table go before it, and the other say so.
func WithReplaced(replaced ReplacedTables) Option {
	return func(s *service) { s.replaced = replaced }
}

// WithOrderTime sets how long a search waits for either, in place of a quarter of a second.
func WithOrderTime(d time.Duration) Option {
	return func(s *service) { s.orderTime = d }
}

func NewService(repo Repository, options ...Option) Service {
	s := &service{repo: repo, validator: validator.New(), orderTime: orderTime}
	for _, option := range options {
		option(s)
	}
	return s
}

func (s *service) Search(ctx context.Context, filter Filter) (*Response, error) {
	// Set defaults
	if filter.Limit <= 0 {
		filter.Limit = 20
	} else if filter.Limit > 100 {
		filter.Limit = 100
	}

	if filter.Offset < 0 {
		filter.Offset = 0
	}

	// Validate filter
	if err := s.validator.Struct(filter); err != nil {
		return nil, fmt.Errorf("invalid search filter: %w", err)
	}

	// Execute search
	results, total, facets, searched, err := s.repo.Search(ctx, filter)
	if ranOut(err) && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: %w", ErrTooSlow, err)
	}
	if err != nil {
		return nil, fmt.Errorf("searching: %w", err)
	}
	order, newFirst := s.lookAlikes(ctx, filter, results), s.newFirst(ctx, filter, results)
	s.EnrichResults(ctx, results)
	order()
	newFirst()

	return &Response{
		Results: results,
		Total:   total,
		Facets:  facets,
		Limit:   filter.Limit,
		Offset:  filter.Offset,

		DocumentsSearched: searched.Documents,
		TotalAtLeast:      searched.TotalAtLeast,
		Incomplete:        searched.Incomplete,
	}, nil
}

// EnrichResults fills in owners, counts and asset signals when the repository can.
func (s *service) EnrichResults(ctx context.Context, results []*Result) {
	if e, ok := s.repo.(resultEnricher); ok {
		e.EnrichResults(ctx, results)
	}
}

// NameMatchedColumns sets the column and the comment each result was found by when the repository can.
func (s *service) NameMatchedColumns(ctx context.Context, searchQuery string, results []*Result) {
	if n, ok := s.repo.(columnNamer); ok {
		n.NameMatchedColumns(ctx, searchQuery, results)
	}
}
