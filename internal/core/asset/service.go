package asset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	validator "github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/taglist"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

type AssetSource struct {
	Name       string                 `json:"name"`
	LastSyncAt time.Time              `json:"last_sync_at"`
	Properties map[string]interface{} `json:"properties"`
	Priority   int                    `json:"priority"`
} // @name AssetSource

type ExternalLink struct {
	Name string `json:"name"`
	Icon string `json:"icon"`
	URL  string `json:"url"`
} // @name AssetExternalLink

type Asset struct {
	ID              string                 `json:"id,omitempty"`
	ParentMRN       *string                `json:"parent_mrn,omitempty"`
	Name            *string                `json:"name,omitempty"`
	Description     *string                `json:"description,omitempty"`
	UserDescription *string                `json:"user_description,omitempty"`
	Type            string                 `json:"type"`
	Providers       []string               `json:"providers"`
	MRN             *string                `json:"mrn,omitempty"`
	Schema          map[string]string      `json:"schema,omitempty"`
	Metadata        map[string]interface{} `json:"metadata,omitempty"`
	Sources         []AssetSource          `json:"sources,omitempty"`
	Tags            []string               `json:"tags,omitempty"`
	Environments    map[string]Environment `json:"environments,omitempty"`
	Query           *string                `json:"query,omitempty"`
	QueryLanguage   *string                `json:"query_language,omitempty"`
	IsStub          bool                   `json:"is_stub"`
	ExternalLinks   []ExternalLink         `json:"external_links,omitempty"`
	// MRNParts is the MRN split into kind, type, provider, zone and name, so clients never split the string themselves.
	MRNParts *MRNParts `json:"mrn_parts,omitempty"`
	// Terms carries glossary term names a discovery assigned to this
	// asset. It is input only: the links live in asset_terms, so reading
	// an asset back from the database never fills this in.
	Terms []string `json:"terms,omitempty"`
	// PreviousMRNs carries the MRNs a plugin gave this asset before; input only, like Terms.
	PreviousMRNs []string `json:"previous_mrns,omitempty"`
	// AttachOnly marks a discovered asset that only adds to an asset the catalog already holds and is never created; input only, like Terms.
	AttachOnly bool `json:"attach_only,omitempty"`
	// AnswersTo and PointsAt carry what a discovered asset is reached by and what it names. They are read only on what a pipeline's run found.
	AnswersTo     []pluginsdk.Identifier `json:"answers_to,omitempty" swaggerignore:"true"`
	PointsAt      []pluginsdk.Pointer    `json:"points_at,omitempty" swaggerignore:"true"`
	HasRunHistory bool                   `json:"has_run_history"`
	CreatedAt     time.Time              `json:"created_at,omitempty"`
	UpdatedAt     time.Time              `json:"updated_at,omitempty"`
	LastSyncAt    time.Time              `json:"last_sync_at,omitempty"`
	CreatedBy     string                 `json:"created_by,omitempty"`
} // @name Asset

type Environment struct {
	Name     string                 `json:"name"`
	Path     string                 `json:"path"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
} // @name Environment

type CreateInput struct {
	Name          *string                `json:"name" validate:"required"`
	MRN           *string                `json:"mrn" validate:"required"`
	Type          string                 `json:"type" validate:"required"`
	Providers     []string               `json:"providers" validate:"required"`
	Description   *string                `json:"description"`
	Metadata      map[string]interface{} `json:"metadata"`
	Schema        map[string]string      `json:"schema"`
	Tags          []string               `json:"tags"`
	CreatedBy     string                 `json:"created_by" validate:"required"`
	Sources       []AssetSource          `json:"sources"`
	Environments  map[string]Environment `json:"environments"`
	ExternalLinks []ExternalLink         `json:"external_links"`
	Query         *string                `json:"query,omitempty"`
	QueryLanguage *string                `json:"query_language,omitempty"`
	IsStub        bool                   `json:"is_stub"`
	// Writer and Role record who is creating the asset as its first contribution; empty means a person through Marmot.
	Writer string `json:"-"`
	Role   string `json:"-"`
	// Was is the asset a run removed that this one is, which comes back with its id. GiveBack then gives it what people had added.
	Was *Removed `json:"-"`
	// PreviousMRNs are those the source says the asset had before, whose protection it gets too.
	PreviousMRNs []string `json:"-"`
}

type UpdateInput struct {
	// IsStub, when set, marks the asset a stub or a real asset. Only the contribution merge sets it.
	IsStub           *bool                  `json:"-"`
	Name             *string                `json:"name"`
	Description      *string                `json:"description"`
	UserDescription  *string                `json:"user_description"`
	Metadata         map[string]interface{} `json:"metadata"`
	Type             string                 `json:"type"`
	Providers        []string               `json:"providers"`
	Schema           map[string]string      `json:"schema"`
	Tags             []string               `json:"tags"`
	Sources          []AssetSource          `json:"sources"`
	Environments     map[string]Environment `json:"environments"`
	ExternalLinks    []ExternalLink         `json:"external_links"`
	Query            *string                `json:"query,omitempty"`
	QueryLanguage    *string                `json:"query_language,omitempty"`
	SkipNotification bool                   `json:"-"`
	// contributed marks an update worked out from the asset's contributions, which ChangeObserver hears of even when nobody is notified.
	contributed bool
	// described is the description the asset's writers gave before the change this update comes from.
	described *string
}

type Filter struct {
	Types        []string   `json:"types,omitempty"`
	Providers    []string   `json:"providers,omitempty"`
	Tags         []string   `json:"tags,omitempty"`
	ParentMRN    *string    `json:"parent_mrn,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
	UpdatedAfter *time.Time `json:"updated_after,omitempty"`
	Limit        int        `json:"limit,omitempty"`
	Offset       int        `json:"offset,omitempty"`
	Environment  *string    `json:"environment,omitempty"`
	IncludeStubs bool       `json:"include_stubs,omitempty"`
	OwnerType    *string    `json:"owner_type,omitempty"`
	OwnerID      *string    `json:"owner_id,omitempty"`
}

type SearchFilter struct {
	Query        string   `json:"query" validate:"omitempty"`
	Types        []string `json:"types" validate:"omitempty"`
	Providers    []string `json:"providers" validate:"omitempty"`
	Tags         []string `json:"tags" validate:"omitempty"`
	Limit        int      `json:"limit" validate:"omitempty,gte=0"`
	Offset       int      `json:"offset" validate:"omitempty,gte=0"`
	IncludeStubs bool     `json:"include_stubs,omitempty"`
	// NotHeld leaves out the knowledge entries held back from models.
	NotHeld bool `json:"-"`
	// FoldPartitions leaves out the partitions of the tables found, see Fold. AskedName is the name that the query asks for.
	FoldPartitions bool    `json:"-"`
	AskedName      string  `json:"-"`
	// SkipTagCounts leaves the tags out of the counts, which take a reading of their own.
	SkipTagCounts bool `json:"-"`
	OwnerType      *string `json:"owner_type,omitempty"`
	OwnerID        *string `json:"owner_id,omitempty"`
}

type MetadataContext struct {
	Query   string            `json:"query"`
	Filters map[string]string `json:"filters"`
}

type MetadataFieldSuggestion struct {
	Field     string      `json:"field"`
	Type      string      `json:"type"`
	Count     int         `json:"count"`
	Example   interface{} `json:"example"`
	PathParts []string    `json:"path_parts"`
	Types     []string    `json:"types"`
} // @name MetadataFieldSuggestion

type MetadataValueSuggestion struct {
	Value   string `json:"value"`
	Count   int    `json:"count"`
	Example *Asset `json:"example,omitempty"`
} // @name MetadataValueSuggestion

type RunHistory struct {
	ID           string     `json:"id"`
	RunID        string     `json:"run_id"`
	JobName      string     `json:"job_name"`
	JobNamespace string     `json:"job_namespace"`
	Status       string     `json:"status"`
	StartTime    *time.Time `json:"start_time,omitempty"`
	EndTime      *time.Time `json:"end_time,omitempty"`
	DurationMs   *int64     `json:"duration_ms,omitempty"`
	Type         string     `json:"type"`
	EventTime    time.Time  `json:"event_time"`
	// ErrorMessage is why a run failed, from the OpenLineage errorMessage facet or a producer's own exception facet; empty when no event said.
	ErrorMessage string `json:"error_message,omitempty"`
} // @name RunHistory

type HistogramBucket struct {
	Date     string `json:"date"`
	Total    int    `json:"total"`
	Complete int    `json:"complete"`
	Fail     int    `json:"fail"`
	Running  int    `json:"running"`
	Abort    int    `json:"abort"`
	Other    int    `json:"other"`
} // @name HistogramBucket

type AssetTerm struct {
	TermID            string    `json:"term_id"`
	TermName          string    `json:"term_name"`
	Definition        string    `json:"definition"`
	Source            string    `json:"source"` // "user" or "plugin:name"
	CreatedAt         time.Time `json:"created_at"`
	CreatedBy         *string   `json:"created_by,omitempty"`
	CreatedByUsername *string   `json:"created_by_username,omitempty"`
} // @name AssetTerm

var (
	ErrInvalidInput  = errors.New("invalid input")
	ErrTermNotFound  = errors.New("glossary term not found")
	ErrAssetNotFound = errors.New("asset not found")
	ErrAlreadyExists = errors.New("asset already exists")
)

type Service interface {
	Create(ctx context.Context, input CreateInput) (*Asset, error)
	Get(ctx context.Context, id string) (*Asset, error)
	GetByMRN(ctx context.Context, qualifiedName string) (*Asset, error)
	Search(ctx context.Context, filter SearchFilter, calculateCounts bool) ([]*Asset, int, AvailableFilters, error)
	GetMyAssets(ctx context.Context, userID string, teamIDs []string, limit, offset int) ([]*Asset, int, error)
	Summary(ctx context.Context) (*AssetSummary, error)
	Update(ctx context.Context, id string, input UpdateInput) (*Asset, error)
	Delete(ctx context.Context, id string) error
	DeleteByMRN(ctx context.Context, mrn string) error
	AddTag(ctx context.Context, id string, tag string) (*Asset, error)
	RemoveTag(ctx context.Context, id string, tag string) (*Asset, error)
	// TakeTagOff is RemoveTag for a person who may edit the asset. A tag Marmot put on for what somebody wrote on an earlier item then doesn't come back for that.
	TakeTagOff(ctx context.Context, id string, tag string) (*Asset, error)
	// ProtectedByEarlier lists those of the assets that Marmot tagged as sensitive for what people wrote on an earlier one.
	ProtectedByEarlier(ctx context.Context, ids ...string) ([]string, error)
	ListByPattern(ctx context.Context, pattern string, assetType string) ([]*Asset, error)
	GetByMRNs(ctx context.Context, mrns []string) (map[string]*Asset, error)
	GetByTypeAndName(ctx context.Context, assetType, name string) (*Asset, error)
	GetMetadataFields(ctx context.Context, queryContext *MetadataContext) ([]MetadataFieldSuggestion, error)
	GetMetadataValues(ctx context.Context, field string, prefix string, limit int, queryContext *MetadataContext) ([]MetadataValueSuggestion, error)
	GetTagSuggestions(ctx context.Context, prefix string, limit int) ([]string, error)
	GetRunHistory(ctx context.Context, assetID string, limit, offset int) ([]*RunHistory, int, error)
	// HasRunHistory reports whether any run has been recorded against an asset; Asset.HasRunHistory is left unset by list queries to keep them fast.
	HasRunHistory(ctx context.Context, assetID string) (bool, error)
	GetRunHistoryHistogram(ctx context.Context, assetID string, days int) ([]HistogramBucket, error)

	AddTerms(ctx context.Context, assetID string, termIDs []string, source string, createdBy string) error
	RemoveTerm(ctx context.Context, assetID string, termID string) error
	GetTerms(ctx context.Context, assetID string) ([]AssetTerm, error)
	// GetTermsOf reads the terms of several assets at once, by asset.
	GetTermsOf(ctx context.Context, assetIDs []string) (map[string][]AssetTerm, error)
	GetAssetsByTerm(ctx context.Context, termID string, limit, offset int) ([]*Asset, int, error)
	// GetAssetsByTermLink pages through a term's assets linked one way: "" for all, "manual" or "rule:<id>".
	GetAssetsByTermLink(ctx context.Context, termID, link string, limit, offset int) ([]*Asset, int, error)
	GetTermLinks(ctx context.Context, termID string, assetIDs []string) ([]TermLink, error)
	GetTermLinkGroups(ctx context.Context, termID string) ([]TermLinkGroup, error)
	// GetByIDs reads up to MaxBatchIDs assets at once, in the order asked for, skipping ids that match nothing.
	GetByIDs(ctx context.Context, ids []string) ([]*Asset, error)

	ResolveMRN(ctx context.Context, m string) (string, error)
	GetByExactMRNs(ctx context.Context, mrns []string) (map[string]*Asset, error)
	ResolveMRNs(ctx context.Context, mrns []string) ([]string, error)
	MoveMRN(ctx context.Context, assetID, newMRN, reason string) error
	// AddAlias makes an asset answer to another MRN as well as its own, as when an OpenLineage symlinks facet names the same dataset two ways. It returns ErrAlreadyExists when another asset has that MRN.
	AddAlias(ctx context.Context, assetID, alias, reason string) error
	Merge(ctx context.Context, loserID, winnerID string) (*Asset, error)
	Aliases(ctx context.Context, assetID string) ([]string, error)
	Contributions(ctx context.Context, assetID string) ([]Contribution, error)
	UnownedWriters(ctx context.Context, assetID string) ([]string, error)
	DropContributedFields(ctx context.Context, assetID string, writers, fields []string) error
	TakeLinksOff(ctx context.Context, assetID string, urls ...string) error
	PutLinksBack(ctx context.Context, assetID string, urls []string) error
	Contribute(ctx context.Context, assetID, writer, role string, fields ContributionFields, skipNotification bool) (*Asset, error)
	TouchContribution(ctx context.Context, assetID, writer string) (bool, error)
	StoreSQL(ctx context.Context, assetID, writer string, query, language *string) (bool, error)
	SQLOnRecord(ctx context.Context, assetIDs []string, writer string) (map[string]string, error)
	Withdraw(ctx context.Context, assetID, writer string) (Withdrawal, error)
	WithdrawPipeline(ctx context.Context, assetID, writer string) (Withdrawal, error)
	WithdrawByRun(ctx context.Context, assetID, writer string) (Withdrawal, error)
	Removed(ctx context.Context, mrns []string) ([]Removed, error)
	PutAway(ctx context.Context, mrns []string, writers ...string) ([]Removed, error)
	GiveBack(ctx context.Context, ids []string, writers ...string)
	GiveTo(ctx context.Context, from, to string) error
	WrittenByPeople(ctx context.Context, assetID string) (bool, error)
	KeptByPeople(ctx context.Context, assetID string) (bool, error)
	AssetIDsByWriter(ctx context.Context, writer string) ([]string, error)
	UpsertZoneBindings(ctx context.Context, bindings []ZoneBinding, origin string) error
	UpsertOwnedZoneBindings(ctx context.Context, bindings []ZoneBinding, boundBy string) ([]ZoneBinding, error)
	ListZoneBindings(ctx context.Context) ([]ZoneBinding, error)
	DeleteZoneBinding(ctx context.Context, provider, host string) error

	// SetMembershipObserver registers an observer for asset create/delete events.
	SetMembershipObserver(observer MembershipObserver)
	// AddMembershipObserver registers an additional observer for asset create/delete events.
	AddMembershipObserver(observer MembershipObserver)
	// SetNotificationObserver registers an observer for asset update notifications.
	SetNotificationObserver(observer NotificationObserver)
	// AddChangeObserver registers one more that hears of every change once it is saved. Call it before anything can change an asset.
	AddChangeObserver(observer ChangeObserver)
	// SetSearchObserver registers what keeps an external search index in step with the assets.
	SetSearchObserver(observer SearchObserver)
}

// SearchObserver hears of every saved change that a search could find, also of the quiet ones that ChangeObserver leaves out, such as a pipeline's new metadata.
type SearchObserver interface {
	OnEntityChanged(ctx context.Context, entityType, entityID string)
	OnEntityDeleted(ctx context.Context, entityType, entityID string)
}

// MembershipObserver is notified when assets are created or deleted.
// This allows the data product membership service to update memberships.
type MembershipObserver interface {
	OnAssetCreated(ctx context.Context, asset *Asset)
	OnAssetDeleted(ctx context.Context, assetID string) error
}

// NotificationObserver is notified when assets are modified.
type NotificationObserver interface {
	OnAssetUpdated(ctx context.Context, asset *Asset, changeType string, changedFields []string)
	OnAssetDeleted(ctx context.Context, asset *Asset)
}

// ChangeObserver hears of every change to the catalog's assets once it is saved, also of those nobody is notified of, such as what a pipeline or OpenLineage finds. It is called from inside the write, so it must return at once. An asset counts as created when it stops being a stub and as deleted when it becomes one, since a stub is only a mention of an asset that search does not show.
type ChangeObserver interface {
	AssetCreated(ctx context.Context, asset *Asset)
	AssetUpdated(ctx context.Context, asset *Asset, changedFields []string)
	AssetDeleted(ctx context.Context, asset *Asset)
}

// telling runs what an observer does on a change to an asset. The change is saved by then, so nothing that goes wrong there may undo or stop what made it.
func telling(assetID string, tell func()) {
	defer fault.Caught(fault.About{"asset_id": assetID}, "Telling of a changed asset failed")
	tell()
}

// changeObservers tells each of its observers in turn.
type changeObservers []ChangeObserver

func (o changeObservers) AssetCreated(ctx context.Context, asset *Asset) {
	for _, observer := range o {
		telling(asset.ID, func() { observer.AssetCreated(ctx, asset) })
	}
}

func (o changeObservers) AssetUpdated(ctx context.Context, asset *Asset, changedFields []string) {
	for _, observer := range o {
		telling(asset.ID, func() { observer.AssetUpdated(ctx, asset, changedFields) })
	}
}

func (o changeObservers) AssetDeleted(ctx context.Context, asset *Asset) {
	for _, observer := range o {
		telling(asset.ID, func() { observer.AssetDeleted(ctx, asset) })
	}
}

// summaryCache holds cached summary data with TTL
type summaryCache struct {
	sync.RWMutex
	data      *AssetSummary
	expiresAt time.Time
}

// metadataFieldsCache holds cached metadata field suggestions with TTL
type metadataFieldsCache struct {
	sync.RWMutex
	data      []MetadataFieldSuggestion
	expiresAt time.Time
}

const summaryCacheTTL = 5 * time.Second
const metadataFieldsCacheTTL = 30 * time.Second

type service struct {
	repo                 Repository
	validator            *validator.Validate
	metrics              MetricsClient
	guard                limits.Guard
	membershipObserver   MembershipObserver
	membershipObservers  []MembershipObserver
	notificationObserver NotificationObserver
	changeObservers      changeObservers
	searchObserver       SearchObserver
	summaryCache         summaryCache
	metadataFieldsCache  metadataFieldsCache
}

type Logger interface {
	Info(msg string, fields ...interface{})
	Error(msg string, err error, fields ...interface{})
}

type MetricsClient interface {
	Count(name string, value int64, tags ...string)
	Timing(name string, value time.Duration, tags ...string)
}

type ServiceOption func(*service)

func NewService(repo Repository, opts ...ServiceOption) Service {
	s := &service{
		repo:      repo,
		validator: validator.New(),
		guard:     limits.NoopGuard{},
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

func WithMetrics(metrics MetricsClient) ServiceOption {
	return func(s *service) {
		s.metrics = metrics
	}
}

// WithGuard installs a resource-count Guard consulted before each Create.
// Passing NoopGuard (the default) disables enforcement.
func WithGuard(g limits.Guard) ServiceOption {
	return func(s *service) {
		if g != nil {
			s.guard = g
		}
	}
}

func (s *service) SetMembershipObserver(observer MembershipObserver) {
	s.membershipObserver = observer
}

func (s *service) AddMembershipObserver(observer MembershipObserver) {
	s.membershipObservers = append(s.membershipObservers, observer)
}

func (s *service) SetNotificationObserver(observer NotificationObserver) {
	s.notificationObserver = observer
}

func (s *service) AddChangeObserver(observer ChangeObserver) {
	s.changeObservers = append(s.changeObservers, observer)
}

func (s *service) SetSearchObserver(observer SearchObserver) {
	s.searchObserver = observer
}

// searchedEntity is the kind an asset has in the search index.
const searchedEntity = "asset"

func (s *service) searchChanged(ctx context.Context, assetID string) {
	if s.searchObserver != nil {
		telling(assetID, func() { s.searchObserver.OnEntityChanged(ctx, searchedEntity, assetID) })
	}
}

func (s *service) searchDeleted(ctx context.Context, assetID string) {
	if s.searchObserver != nil {
		telling(assetID, func() { s.searchObserver.OnEntityDeleted(ctx, searchedEntity, assetID) })
	}
}

// isSearched reports whether a search looks at a field. Sources say when a pipeline last looked, which changes on every run.
func isSearched(field string) bool {
	return slices.Contains([]string{FieldName, FieldType, FieldDescription, FieldUserDescription, FieldTags, FieldSchema, FieldMetadata}, field)
}

func (s *service) GetRunHistoryHistogram(ctx context.Context, assetID string, days int) ([]HistogramBucket, error) {
	if days <= 0 || days > 365 {
		return nil, fmt.Errorf("invalid days parameter: must be between 1 and 365")
	}

	return s.repo.GetRunHistoryHistogram(ctx, assetID, days)
}

func (s *service) HasRunHistory(ctx context.Context, assetID string) (bool, error) {
	return s.repo.HasRunHistory(ctx, assetID)
}

func (s *service) GetRunHistory(ctx context.Context, assetID string, limit, offset int) ([]*RunHistory, int, error) {
	if limit <= 0 {
		limit = 10
	} else if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	return s.repo.GetRunHistory(ctx, assetID, limit, offset)
}

func (s *service) GetMetadataFields(ctx context.Context, queryContext *MetadataContext) ([]MetadataFieldSuggestion, error) {
	if queryContext != nil && queryContext.Query != "" {
		fields, err := s.repo.GetMetadataFieldsWithContext(ctx, queryContext)
		if err != nil {
			return nil, fmt.Errorf("getting metadata fields with context: %w", err)
		}
		return fields, nil
	}

	s.metadataFieldsCache.RLock()
	if s.metadataFieldsCache.data != nil && time.Now().Before(s.metadataFieldsCache.expiresAt) {
		cached := s.metadataFieldsCache.data
		s.metadataFieldsCache.RUnlock()
		return cached, nil
	}
	s.metadataFieldsCache.RUnlock()

	fields, err := s.repo.GetMetadataFields(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting metadata fields: %w", err)
	}

	s.metadataFieldsCache.Lock()
	s.metadataFieldsCache.data = fields
	s.metadataFieldsCache.expiresAt = time.Now().Add(metadataFieldsCacheTTL)
	s.metadataFieldsCache.Unlock()

	return fields, nil
}

func (s *service) GetMetadataValues(ctx context.Context, field string, prefix string, limit int, queryContext *MetadataContext) ([]MetadataValueSuggestion, error) {
	if queryContext == nil || queryContext.Query == "" {
		return s.repo.GetMetadataValues(ctx, field, prefix, limit)
	}

	values, err := s.repo.GetMetadataValuesWithContext(ctx, field, prefix, limit, queryContext)
	if err != nil {
		return nil, fmt.Errorf("getting metadata values with context: %w", err)
	}

	return values, nil
}

func (s *service) GetTagSuggestions(ctx context.Context, prefix string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 10
	} else if limit > 100 {
		limit = 100
	}

	tags, err := s.repo.GetTagSuggestions(ctx, prefix, limit)
	if err != nil {
		return nil, fmt.Errorf("getting tag suggestions: %w", err)
	}

	validTags := make([]string, 0, len(tags))
	for _, tag := range tags {
		if tag = strings.TrimSpace(tag); tag != "" {
			validTags = append(validTags, tag)
		}
	}

	return validTags, nil
}

// GetByMRNs looks assets up by MRN in either form, following aliases. The result is keyed by each input exactly as given, so a caller holding a legacy MRN finds its asset under that same string.
func (s *service) GetByMRNs(ctx context.Context, mrns []string) (map[string]*Asset, error) {
	resolved, err := s.repo.ResolveMRNs(ctx, mrns)
	if err != nil {
		return nil, err
	}
	assets, err := s.repo.GetByMRNs(ctx, resolved)
	if err != nil {
		return nil, err
	}

	byMRN := make(map[string]*Asset, len(assets))
	for _, ast := range assets {
		if ast.MRN != nil {
			byMRN[*ast.MRN] = ast
		}
	}
	result := make(map[string]*Asset, len(mrns))
	for i, in := range mrns {
		if ast, ok := byMRN[resolved[i]]; ok {
			result[in] = ast
		}
	}
	return result, nil
}

func (s *service) ListByPattern(ctx context.Context, pattern string, assetType string) ([]*Asset, error) {
	assets, err := s.repo.ListByPattern(ctx, pattern, assetType)
	if err != nil {
		return nil, fmt.Errorf("listing assets by pattern: %w", err)
	}
	return assets, nil
}

func (s *service) Create(ctx context.Context, input CreateInput) (*Asset, error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	if err := s.guard.CheckCreate(ctx, limits.ResourceAssets); err != nil {
		return nil, err
	}

	canonical, err := CanonicalMRN(*input.MRN)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	resolved, err := s.repo.ResolveMRNs(ctx, []string{canonical})
	if err != nil {
		return nil, fmt.Errorf("checking existing asset: %w", err)
	}
	if existing, err := s.repo.GetByMRNs(ctx, resolved); err != nil {
		return nil, fmt.Errorf("checking existing asset: %w", err)
	} else if len(existing) > 0 {
		return nil, &ExistsError{Asset: existing[0]}
	}
	input.MRN = &canonical
	input.Tags = taglist.Clean(input.Tags)
	writer, role := input.Writer, input.Role
	if writer == "" {
		writer, role = "marmot", RoleManual
	}
	if role == "" {
		role = RoleManual
	}
	if input.ExternalLinks, err = checkWriterLinks(input.ExternalLinks, role, writer, canonical); err != nil {
		return nil, err
	}

	if input.Schema == nil {
		input.Schema = make(map[string]string)
	}

	fields := ContributionFields{
		Name: input.Name, Type: input.Type, Providers: input.Providers, Description: input.Description, Metadata: input.Metadata,
		Schema: input.Schema, Tags: input.Tags, ExternalLinks: input.ExternalLinks, Query: input.Query, QueryLanguage: input.QueryLanguage,
	}
	description := input.Description
	if said, _ := describes(role, fields); said != nil {
		description = said
	}
	now := time.Now()
	asset := &Asset{
		ID:            uuid.New().String(),
		Name:          input.Name,
		MRN:           input.MRN,
		Type:          input.Type,
		Providers:     input.Providers,
		Description:   description,
		Metadata:      input.Metadata,
		Schema:        input.Schema,
		Sources:       input.Sources,
		Environments:  input.Environments,
		Tags:          input.Tags,
		ExternalLinks: input.ExternalLinks,
		CreatedBy:     input.CreatedBy,
		CreatedAt:     now,
		UpdatedAt:     now,
		LastSyncAt:    now,
		Query:         input.Query,
		QueryLanguage: input.QueryLanguage,
		IsStub:        input.IsStub,
		PreviousMRNs:  input.PreviousMRNs,
	}
	if asset.Tags == nil {
		asset.Tags = []string{}
	}

	if input.Was != nil {
		var again *Asset
		if again, err = s.createAgain(ctx, asset, *input.Was, writer, role, fields); again != nil {
			asset = again
		}
	} else {
		err = s.repo.Create(ctx, asset)
	}
	if err != nil {
		if errors.Is(err, ErrConflict) {
			if existing, getErr := s.repo.GetByMRNs(ctx, []string{canonical}); getErr == nil && len(existing) > 0 {
				return nil, &ExistsError{Asset: existing[0]}
			}
			return nil, ErrAlreadyExists
		}
		// A limit the storage enforces is returned as the limit error itself, so callers show its message and not the storage detail.
		if le, ok := limits.AsLimitExceeded(err); ok {
			return nil, le
		}
		return nil, fmt.Errorf("failed to create asset: %w", err)
	}
	asset.MRNParts = PartsOf(canonical)

	if err := s.repo.UpsertContribution(ctx, Contribution{AssetID: asset.ID, Writer: writer, Role: role, Fields: fields}); err != nil {
		log.Warn().Err(err).Str("asset_id", asset.ID).Msg("Failed to record the creating writer's contribution")
	}

	// Notify membership observers asynchronously
	if s.membershipObserver != nil {
		telling(asset.ID, func() { s.membershipObserver.OnAssetCreated(ctx, asset) })
	}
	for _, observer := range s.membershipObservers {
		telling(asset.ID, func() { observer.OnAssetCreated(ctx, asset) })
	}
	if !asset.IsStub {
		s.changeObservers.AssetCreated(ctx, asset)
		s.searchChanged(ctx, asset.ID)
	}

	return asset, nil
}

func (s *service) GetByTypeAndName(ctx context.Context, assetType, name string) (*Asset, error) {
	asset, err := s.repo.GetByTypeAndName(ctx, assetType, name)
	if err != nil {
		return nil, errors.New("asset not found")
	}
	return asset, nil
}

func (s *service) Get(ctx context.Context, id string) (*Asset, error) {
	asset, err := s.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrAssetNotFound
		}
		return nil, fmt.Errorf("failed to get asset: %w", err)
	}
	return asset, nil
}

// GetByMRN looks an asset up by MRN in either form, following aliases to an asset that has since moved.
func (s *service) GetByMRN(ctx context.Context, qualifiedName string) (*Asset, error) {
	if resolved, err := s.repo.ResolveMRNs(ctx, []string{qualifiedName}); err == nil && resolved[0] != "" {
		qualifiedName = resolved[0]
	}
	asset, err := s.repo.GetByMRN(ctx, qualifiedName)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrAssetNotFound
		}
		return nil, fmt.Errorf("failed to get asset by MRN: %w", err)
	}
	return asset, nil
}

func (s *service) Search(ctx context.Context, filter SearchFilter, calculateCounts bool) ([]*Asset, int, AvailableFilters, error) {
	if err := s.validator.Struct(filter); err != nil {
		return nil, 0, AvailableFilters{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	assets, total, availableFilters, err := s.repo.Search(ctx, filter, calculateCounts)
	if err != nil {
		return nil, 0, AvailableFilters{}, fmt.Errorf("failed to search assets: %w", err)
	}

	return assets, total, availableFilters, nil
}

func (s *service) Summary(ctx context.Context) (*AssetSummary, error) {
	s.summaryCache.RLock()
	if s.summaryCache.data != nil && time.Now().Before(s.summaryCache.expiresAt) {
		cached := s.summaryCache.data
		s.summaryCache.RUnlock()
		return cached, nil
	}
	s.summaryCache.RUnlock()

	summary, err := s.repo.Summary(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get summary: %w", err)
	}

	s.summaryCache.Lock()
	s.summaryCache.data = summary
	s.summaryCache.expiresAt = time.Now().Add(summaryCacheTTL)
	s.summaryCache.Unlock()

	return summary, nil
}

func (s *service) Update(ctx context.Context, id string, input UpdateInput) (*Asset, error) {
	return s.updateHeld(ctx, id, func(Repository, *Asset) (UpdateInput, error) { return input, nil })
}

// updateHeld updates an asset with what input makes of it, while nobody else can change it, and tells who listens once it is stored.
func (s *service) updateHeld(ctx context.Context, id string, input func(Repository, *Asset) (UpdateInput, error)) (*Asset, error) {
	var updated *Asset
	tell := func() {}
	err := s.repo.Hold(ctx, id, func(repo Repository) error {
		asset, err := repo.Get(ctx, id)
		if err != nil {
			return fmt.Errorf("getting asset: %w", err)
		}
		in, err := input(repo, asset)
		if err != nil {
			return err
		}
		updated, tell, err = s.update(ctx, repo, asset, in)
		return err
	})
	if errors.Is(err, ErrNotFound) {
		return nil, ErrAssetNotFound
	}
	if err != nil {
		return nil, err
	}
	tell()
	return updated, nil
}

// update stores an update of an asset that is held, and returns what tells who listens about it.
func (s *service) update(ctx context.Context, repo Repository, asset *Asset, input UpdateInput) (*Asset, func(), error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	input.Tags = taglist.Clean(input.Tags)

	oldAsset := *asset
	fillerGone, copyGone := droppedDescription(asset, &input)
	// Detect which fields are being changed before updating
	changedFields := detectChangedFields(&oldAsset, &input)

	updated := fillerGone || copyGone
	schemaUpdated := false

	if input.Name != nil {
		asset.Name = input.Name
		updated = true
	}
	if input.contributed && isNowOfType(asset, input.Type) {
		asset.Type = input.Type
		updated = true
	}
	if input.Description != nil {
		asset.Description = input.Description
		if *input.Description == "" {
			asset.Description = nil
		}
		updated = true
	}
	if input.UserDescription != nil {
		if *input.UserDescription == "" {
			asset.UserDescription = nil
		} else {
			asset.UserDescription = input.UserDescription
		}
		updated = true
	}
	if input.Metadata != nil {
		asset.Metadata = input.Metadata
		updated = true
	}
	if input.Schema != nil {
		asset.Schema = input.Schema
		updated = true
		schemaUpdated = true
	}
	if input.Tags != nil {
		asset.Tags = input.Tags
		updated = true
	}
	if input.Sources != nil {
		asset.Sources = UpdateSources(asset.Sources, input.Sources)
		updated = true
	}
	if input.IsStub != nil && asset.IsStub != *input.IsStub {
		asset.IsStub = *input.IsStub
		updated = true
	}
	if input.Environments != nil {
		if asset.Environments == nil {
			asset.Environments = make(map[string]Environment)
		}
		for k, v := range input.Environments {
			asset.Environments[k] = v
		}
		updated = true
	}
	if input.ExternalLinks != nil {
		// Contributions written before links were checked can still hold other schemes, so the merged links are checked again here.
		asset.ExternalLinks, _ = WebLinksOnly(input.ExternalLinks)
		updated = true
	}
	if input.Query != nil {
		asset.Query = input.Query
		updated = true
	}
	if input.QueryLanguage != nil {
		asset.QueryLanguage = input.QueryLanguage
		updated = true
	}

	if !updated {
		return asset, func() {}, nil
	}

	// The day a test last passed is stored, but an asset that only gets a new one hasn't changed.
	if !input.contributed || len(changedFields) > 0 || oldAsset.IsStub != asset.IsStub || !onlyNewDays(oldAsset.Metadata, input.Metadata) {
		asset.UpdatedAt = time.Now()
	}

	write := repo.Update
	switch {
	case input.UserDescription == nil && !copyGone:
		write = func(ctx context.Context, asset *Asset) error {
			return repo.UpdateKeepingWords(ctx, asset, input.Query != nil || input.QueryLanguage != nil)
		}
	case input.onlyWords():
		write = repo.UpdateWords
	}
	if err := write(ctx, asset); err != nil {
		return nil, nil, fmt.Errorf("failed to update asset: %w", err)
	}

	return asset, func() {
		if s.notificationObserver != nil && !input.SkipNotification && len(changedFields) > 0 {
			changeType := "asset_change"
			if schemaUpdated {
				changeType = "schema_change"
			}
			telling(asset.ID, func() { s.notificationObserver.OnAssetUpdated(ctx, asset, changeType, changedFields) })
		}
		s.observeUpdate(ctx, &oldAsset, asset, &input, changedFields)
		if fillerGone || copyGone || oldAsset.IsStub != asset.IsStub || slices.ContainsFunc(changedFields, isSearched) {
			s.searchChanged(ctx, asset.ID)
		}
	}, nil
}

// droppedDescription takes the description off an asset when none of its writers gives one any more: the one they gave until now, or a sentence a plugin made up. Of such a sentence nobody is told, as nothing about the asset changed, which fillerGone says. copyGone says that a copy of one that an old release put in the place of people's words goes. Other words there stay also when they are the same as the source's, as a person may have typed them.
func droppedDescription(a *Asset, input *UpdateInput) (fillerGone, copyGone bool) {
	if !input.contributed {
		return false, false
	}
	if copyGone = HoldsCopy(a); copyGone {
		a.UserDescription = nil
	}
	switch shown := a.Description; {
	case input.Description != nil || shown == nil || *shown == "":
	case ShowsMadeUp(a):
		a.Description, fillerGone = nil, true
	case input.described != nil && *input.described == *shown:
		input.Description = new("")
	}
	return fillerGone, copyGone
}

// onlyWords reports whether an update sets the description people wrote and nothing else.
func (in UpdateInput) onlyWords() bool {
	words := in.UserDescription != nil
	in.UserDescription, in.SkipNotification, in.contributed = nil, false, false
	return words && reflect.ValueOf(in).IsZero()
}

// observeUpdate tells the change observer what an update came to.
func (s *service) observeUpdate(ctx context.Context, was, now *Asset, input *UpdateInput, changedFields []string) {
	switch {
	case was.IsStub && !now.IsStub:
		s.changeObservers.AssetCreated(ctx, now)
	case !was.IsStub && now.IsStub:
		s.changeObservers.AssetDeleted(ctx, was)
	case now.IsStub:
	case !input.SkipNotification:
		if len(changedFields) > 0 {
			s.changeObservers.AssetUpdated(ctx, now, changedFields)
		}
	case input.contributed:
		// A source reports new values, such as a row count, each time it looks, so metadata alone is no edit. Any other quiet update is part of a write that is observed already.
		if fields := slices.DeleteFunc(slices.Clone(changedFields), func(f string) bool { return f == FieldMetadata }); len(fields) > 0 {
			s.changeObservers.AssetUpdated(ctx, now, fields)
		}
	}
}

// sameTags reports whether two lists hold the same tags. Their order says nothing: merging contributions puts the latest writer's first.
func sameTags(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func UpdateSources(existing, new []AssetSource) []AssetSource {
	sourceMap := make(map[string]AssetSource)

	for _, src := range existing {
		if src.Name != "" {
			sourceMap[src.Name] = src
		}
	}

	for _, src := range new {
		if src.Name == "" {
			continue
		}

		existingSource := sourceMap[src.Name]

		if src.Properties != nil {
			existingSource.Properties = src.Properties
		}
		if !src.LastSyncAt.IsZero() {
			existingSource.LastSyncAt = src.LastSyncAt
		}
		if src.Priority != 0 {
			existingSource.Priority = src.Priority
		}

		existingSource.Name = src.Name
		sourceMap[src.Name] = existingSource
	}

	result := make([]AssetSource, 0, len(sourceMap))
	for _, src := range sourceMap {
		result = append(result, src)
	}

	return result
}

// sameSchema reports whether two schemas are the same to those told of a change. A plugin that lists allowed values for the first time changed the table no more than an update of Marmot did, or every table would be told of at once.
func sameSchema(old, now map[string]string) bool {
	const allowed = "allowed_values"
	return maps.EqualFunc(old, now, func(a, b string) bool {
		if a == b || strings.Contains(a, allowed) || !strings.Contains(b, allowed) {
			return a == b
		}
		var was, is []map[string]any
		if json.Unmarshal([]byte(a), &was) != nil || json.Unmarshal([]byte(b), &is) != nil {
			return false
		}
		for _, column := range is {
			delete(column, allowed)
		}
		return reflect.DeepEqual(was, is)
	})
}

// detectChangedFields compares old and new asset states to determine which fields changed.
func detectChangedFields(old *Asset, input *UpdateInput) []string {
	var changedFields []string

	// Simple pointer string fields
	if input.Name != nil && (old.Name == nil || *old.Name != *input.Name) {
		changedFields = append(changedFields, FieldName)
	}
	if input.contributed && isNowOfType(old, input.Type) {
		changedFields = append(changedFields, FieldType)
	}
	if input.Description != nil && (old.Description == nil || *old.Description != *input.Description) {
		changedFields = append(changedFields, FieldDescription)
	}
	if input.UserDescription != nil && (old.UserDescription == nil || *old.UserDescription != *input.UserDescription) {
		changedFields = append(changedFields, FieldUserDescription)
	}
	if input.Query != nil && (old.Query == nil || *old.Query != *input.Query) {
		changedFields = append(changedFields, FieldQuery)
	}
	if input.QueryLanguage != nil && (old.QueryLanguage == nil || *old.QueryLanguage != *input.QueryLanguage) {
		changedFields = append(changedFields, FieldQueryLanguage)
	}

	// Complex fields using standard library comparisons
	if input.Tags != nil && !sameTags(old.Tags, input.Tags) {
		changedFields = append(changedFields, FieldTags)
	}
	if input.Schema != nil && !sameSchema(old.Schema, input.Schema) {
		changedFields = append(changedFields, FieldSchema)
	}
	if input.ExternalLinks != nil && !slices.Equal(old.ExternalLinks, input.ExternalLinks) {
		changedFields = append(changedFields, FieldExternalLinks)
	}
	// Fields with non-comparable types (contain maps/interfaces) require reflect.DeepEqual
	if input.Metadata != nil && !reflect.DeepEqual(old.Metadata, input.Metadata) && !(input.contributed && onlyNewDays(old.Metadata, input.Metadata)) {
		changedFields = append(changedFields, FieldMetadata)
	}
	if input.Sources != nil && !reflect.DeepEqual(old.Sources, UpdateSources(old.Sources, input.Sources)) {
		changedFields = append(changedFields, FieldSources)
	}
	if input.Environments != nil {
		merged := make(map[string]Environment)
		for k, v := range old.Environments {
			merged[k] = v
		}
		for k, v := range input.Environments {
			merged[k] = v
		}
		if !reflect.DeepEqual(old.Environments, merged) {
			changedFields = append(changedFields, FieldEnvironments)
		}
	}

	return changedFields
}

func (s *service) Delete(ctx context.Context, id string) error {
	asset, err := s.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return fmt.Errorf("fetching asset before deletion: %w", err)
	}

	if s.notificationObserver != nil {
		telling(asset.ID, func() { s.notificationObserver.OnAssetDeleted(ctx, asset) })
	}

	s.dropMemberships(ctx, id)

	if err := s.repo.Delete(ctx, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return fmt.Errorf("failed to delete asset: %w", err)
	}
	s.deleted(ctx, asset, false)

	return nil
}

// dropMemberships tells who keeps what an asset belongs to, such as data products, that it goes.
func (s *service) dropMemberships(ctx context.Context, id string) {
	if s.membershipObserver != nil {
		if err := fault.Try(fault.About{"asset_id": id}, "Telling of a deleted asset failed", func() error { return s.membershipObserver.OnAssetDeleted(ctx, id) }); err != nil {
			log.Warn().Err(err).Str("asset_id", id).Msg("Failed to notify membership observer of deletion")
		}
	}
	for _, observer := range s.membershipObservers {
		if err := fault.Try(fault.About{"asset_id": id}, "Telling of a deleted asset failed", func() error { return observer.OnAssetDeleted(ctx, id) }); err != nil {
			log.Warn().Err(err).Str("asset_id", id).Msg("Failed to notify membership observer of deletion")
		}
	}
}

// deleted tells the change observers, unless it went quietly, and the search index of an asset that is gone.
func (s *service) deleted(ctx context.Context, a *Asset, quietly bool) {
	if !a.IsStub && !quietly {
		s.changeObservers.AssetDeleted(ctx, a)
	}
	s.searchDeleted(ctx, a.ID)
	log.Info().Str("asset_id", a.ID).Msg("Asset deleted")
	if s.metrics != nil {
		s.metrics.Count("asset.deleted", 1)
	}
}

func (s *service) DeleteByMRN(ctx context.Context, mrn string) error {
	if resolved, err := s.repo.ResolveMRNs(ctx, []string{mrn}); err == nil && resolved[0] != "" {
		mrn = resolved[0]
	}
	asset, err := s.repo.GetByMRN(ctx, mrn)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return fmt.Errorf("fetching asset before deletion: %w", err)
	}

	if s.notificationObserver != nil {
		telling(asset.ID, func() { s.notificationObserver.OnAssetDeleted(ctx, asset) })
	}

	s.dropMemberships(ctx, asset.ID)

	if err := s.repo.DeleteByMRN(ctx, mrn); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return fmt.Errorf("failed to delete asset by MRN: %w", err)
	}
	if !asset.IsStub {
		s.changeObservers.AssetDeleted(ctx, asset)
	}
	s.searchDeleted(ctx, asset.ID)

	log.Info().
		Str("asset_mrn", mrn).
		Msg("Asset deleted by MRN")

	if s.metrics != nil {
		s.metrics.Count("asset.deleted", 1)
	}

	return nil
}

func (s *service) AddTag(ctx context.Context, id string, tag string) (*Asset, error) {
	asset, err := s.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrAssetNotFound
		}
		return nil, fmt.Errorf("getting asset: %w", err)
	}
	if tag == "" || slices.Contains(asset.Tags, tag) {
		return asset, nil
	}

	updated, err := s.recomputeAfter(ctx, id, true, func(repo Repository) (*string, error) { return nil, repo.ContributeTag(ctx, id, tag) })
	if errors.Is(err, ErrAssetNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("failed to add tag to asset: %w", err)
	}

	log.Debug().Str("asset_id", id).Str("tag", tag).Msg("Asset tag added")
	if s.metrics != nil {
		s.metrics.Count("asset.tag.added", 1)
	}
	return updated, nil
}

// RemoveTag takes a tag off an asset by withdrawing it from every writer's contribution. It stays off for as long as the same sources keep sending it, unless a person adds it again.
func (s *service) RemoveTag(ctx context.Context, assetId string, tag string) (*Asset, error) {
	return s.removeTag(ctx, assetId, tag, false)
}

func (s *service) TakeTagOff(ctx context.Context, assetID string, tag string) (*Asset, error) {
	return s.removeTag(ctx, assetID, tag, true)
}

func (s *service) removeTag(ctx context.Context, assetId, tag string, meant bool) (*Asset, error) {
	asset, err := s.repo.Get(ctx, assetId)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrAssetNotFound
		}
		return nil, fmt.Errorf("getting asset: %w", err)
	}
	if !slices.Contains(asset.Tags, tag) {
		return asset, nil
	}

	updated, err := s.recomputeAfter(ctx, assetId, true, func(repo Repository) (*string, error) {
		if tag == protectedTag && meant {
			if err := repo.Unprotect(ctx, assetId); err != nil {
				return nil, err
			}
		}
		return nil, repo.WithdrawTag(ctx, assetId, tag)
	}, tag)
	if err != nil {
		return nil, fmt.Errorf("failed to remove tag from asset: %w", err)
	}

	log.Debug().Str("asset_id", assetId).Str("tag", tag).Msg("Asset tag removed")
	if s.metrics != nil {
		s.metrics.Count("asset.tag.removed", 1)
	}
	return updated, nil
}

func (s *service) AddTerms(ctx context.Context, assetID string, termIDs []string, source string, createdBy string) error {
	_, err := s.repo.Get(ctx, assetID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return fmt.Errorf("verifying asset exists: %w", err)
	}

	if err := s.repo.AddTerms(ctx, assetID, termIDs, source, createdBy); errors.Is(err, ErrNotFound) {
		return ErrAssetNotFound
	} else if err != nil {
		return fmt.Errorf("adding terms to asset: %w", err)
	}

	log.Debug().
		Str("asset_id", assetID).
		Int("term_count", len(termIDs)).
		Msg("Terms added to asset")

	if s.metrics != nil {
		s.metrics.Count("asset.terms.added", int64(len(termIDs)))
	}

	return nil
}

func (s *service) RemoveTerm(ctx context.Context, assetID string, termID string) error {
	if err := s.repo.RemoveTerm(ctx, assetID, termID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return fmt.Errorf("removing term from asset: %w", err)
	}

	log.Debug().
		Str("asset_id", assetID).
		Str("term_id", termID).
		Msg("Term removed from asset")

	if s.metrics != nil {
		s.metrics.Count("asset.terms.removed", 1)
	}

	return nil
}

func (s *service) GetTerms(ctx context.Context, assetID string) ([]AssetTerm, error) {
	terms, err := s.repo.GetTerms(ctx, assetID)
	if err != nil {
		return nil, fmt.Errorf("getting asset terms: %w", err)
	}

	return terms, nil
}

func (s *service) GetTermsOf(ctx context.Context, assetIDs []string) (map[string][]AssetTerm, error) {
	terms, err := s.repo.GetTermsOf(ctx, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("getting the terms of assets: %w", err)
	}
	return terms, nil
}

func (s *service) GetAssetsByTerm(ctx context.Context, termID string, limit, offset int) ([]*Asset, int, error) {
	assets, total, err := s.repo.GetAssetsByTerm(ctx, termID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("getting assets by term: %w", err)
	}

	return assets, total, nil
}

func (s *service) GetMyAssets(ctx context.Context, userID string, teamIDs []string, limit, offset int) ([]*Asset, int, error) {
	if limit <= 0 {
		limit = 20
	} else if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	assets, total, err := s.repo.GetMyAssets(ctx, userID, teamIDs, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("getting user assets: %w", err)
	}

	return assets, total, nil
}
