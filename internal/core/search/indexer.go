package search

import (
	"context"
	"errors"
	"time"
)

// SearchDocument mirrors search_index table rows for external indexing.
type SearchDocument struct {
	Type            string
	EntityID        string
	Name            string
	Description     *string
	URLPath         string
	AssetType       *string
	PrimaryProvider *string
	Providers       []string
	Tags            []string
	MRN             *string
	CreatedBy       *string
	CreatedAt       *time.Time
	UpdatedAt       time.Time
	Metadata        map[string]interface{}
	Documentation   *string
	// Columns holds the names of an asset's columns and fields, apart by spaces.
	Columns string
}

// ErrIndexUnavailable is a write that failed because the index was not there to take it, not because it refused the document. The change is missing from the index until a reindex.
var ErrIndexUnavailable = errors.New("search index unavailable")

// EntityRef names an entry of the search index.
type EntityRef struct {
	Type string
	ID   string
}

// SearchIndexer defines the interface for external search backends.
type SearchIndexer interface {
	Index(ctx context.Context, doc SearchDocument) error
	BulkIndex(ctx context.Context, docs []SearchDocument) error
	Delete(ctx context.Context, entityType, entityID string) error
	Search(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error)
	Healthy(ctx context.Context) bool
	CreateIndex(ctx context.Context) error
	// Entities lists what the index holds in order, after the given entry or from the start.
	Entities(ctx context.Context, after *EntityRef, limit int) ([]EntityRef, error)
	// Current reports whether a reindex by this release, or one that wrote the same fields, has filled the index. MarkCurrent says that one has.
	Current(ctx context.Context) (bool, error)
	MarkCurrent(ctx context.Context) error
	Close() error
}
