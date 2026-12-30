package asset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgtype"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/query"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/rs/zerolog/log"
)

var (
	ErrNotFound     = errors.New("asset not found")
	ErrConflict     = errors.New("asset already exists")
	ErrInvalidQuery = errors.New("invalid search query")
)

const (
	// baseSelectAsset is the base query for fetching assets.
	// Note: has_run_history is computed separately via HasRunHistory() to avoid
	// expensive correlated subqueries on every asset fetch.
	baseSelectAsset = `
   	SELECT
   		id, name, mrn, type, providers, environments, external_links,
   		description, user_description, metadata, schema, sources, tags,
   		created_at, created_by, updated_at, last_sync_at,
   		query, query_language, is_stub
   	FROM assets`
)

type Repository interface {
	Create(ctx context.Context, asset *Asset) error
	Get(ctx context.Context, id string) (*Asset, error)
	GetByMRN(ctx context.Context, qualifiedName string) (*Asset, error)
	Search(ctx context.Context, filter SearchFilter, calculateCounts bool) ([]*Asset, int, AvailableFilters, error)
	GetMyAssets(ctx context.Context, userID string, teamIDs []string, limit, offset int) ([]*Asset, int, error)
	Summary(ctx context.Context) (*AssetSummary, error)
	Update(ctx context.Context, asset *Asset) error
	UpdateKeepingWords(ctx context.Context, asset *Asset, sql bool) error
	UpdateWords(ctx context.Context, asset *Asset) error
	Hold(ctx context.Context, id string, do func(Repository) error) error
	Delete(ctx context.Context, id string) error
	DeleteByMRN(ctx context.Context, mrn string) error
	ListByPattern(ctx context.Context, pattern string, assetType string) ([]*Asset, error)
	GetByMRNs(ctx context.Context, mrns []string) ([]*Asset, error)
	GetByTypeAndName(ctx context.Context, assetType, name string) (*Asset, error)
	GetMetadataFieldsWithContext(ctx context.Context, queryContext *MetadataContext) ([]MetadataFieldSuggestion, error)
	GetMetadataValuesWithContext(ctx context.Context, field string, prefix string, limit int, queryContext *MetadataContext) ([]MetadataValueSuggestion, error)
	GetMetadataFields(ctx context.Context) ([]MetadataFieldSuggestion, error)
	GetMetadataValues(ctx context.Context, field string, prefix string, limit int) ([]MetadataValueSuggestion, error)
	GetTagSuggestions(ctx context.Context, prefix string, limit int) ([]string, error)
	GetRunHistory(ctx context.Context, assetID string, limit, offset int) ([]*RunHistory, int, error)
	GetRunHistoryHistogram(ctx context.Context, assetID string, days int) ([]HistogramBucket, error)

	AddTerms(ctx context.Context, assetID string, termIDs []string, source string, createdBy string) error
	RemoveTerm(ctx context.Context, assetID string, termID string) error
	GetTerms(ctx context.Context, assetID string) ([]AssetTerm, error)
	GetTermsOf(ctx context.Context, assetIDs []string) (map[string][]AssetTerm, error)
	GetAssetsByTerm(ctx context.Context, termID string, limit, offset int) ([]*Asset, int, error)
	GetAssetsByTermLink(ctx context.Context, termID, link string, limit, offset int) ([]*Asset, int, error)
	GetTermLinks(ctx context.Context, termID string, assetIDs []string) ([]TermLink, error)
	GetTermLinkGroups(ctx context.Context, termID string) ([]TermLinkGroup, error)
	GetByIDs(ctx context.Context, ids []string) ([]*Asset, error)

	ResolveMRNs(ctx context.Context, mrns []string) ([]string, error)
	MoveMRN(ctx context.Context, assetID, newMRN, reason string) error
	AddAlias(ctx context.Context, assetID, alias, reason string) error
	HasRunHistory(ctx context.Context, assetID string) (bool, error)
	AnyUnconfirmed(ctx context.Context, ids ...string) (bool, error)
	MergeAssets(ctx context.Context, loserID, winnerID string) error
	Aliases(ctx context.Context, assetID string) ([]string, error)
	ListContributions(ctx context.Context, assetID string) ([]Contribution, error)
	UnownedWriters(ctx context.Context, assetID string) ([]string, error)
	DropContributedFields(ctx context.Context, assetID string, writers, fields []string) error
	TakeLinksOff(ctx context.Context, assetID string, urls ...string) error
	PutLinksBack(ctx context.Context, assetID string, urls []string) error
	UpsertContribution(ctx context.Context, c Contribution) error
	ContributeTag(ctx context.Context, assetID, tag string) error
	WithdrawTag(ctx context.Context, assetID, tag string) error
	Unprotect(ctx context.Context, assetID string) error
	ProtectedByEarlier(ctx context.Context, ids []string) ([]string, error)
	TouchContribution(ctx context.Context, assetID, writer string) (bool, error)
	StoreSQL(ctx context.Context, assetID, writer string, query, language *string) (bool, error)
	SQLOnRecord(ctx context.Context, assetIDs []string, writer string) (map[string]string, error)
	SettleSQL(ctx context.Context, assetID string) error
	Withdraw(ctx context.Context, assetID, writer string, remove Removal) (Withdrawal, error)
	ListRemoved(ctx context.Context, mrns []string) ([]Removed, error)
	ListPutAway(ctx context.Context, mrns, writers []string) ([]Removed, error)
	NoteWriter(ctx context.Context, assetID, writer string) error
	CreateAgain(ctx context.Context, a *Asset, was Removed, writer, role string, then func(Repository) error) error
	GiveBack(ctx context.Context, ids []string, writers ...string) ([]string, error)
	GiveTo(ctx context.Context, from, to string) error
	WrittenByPeople(ctx context.Context, assetID string) (bool, error)
	KeptByPeople(ctx context.Context, assetID string) (bool, error)
	AssetIDsByWriter(ctx context.Context, writer string) ([]string, error)
	UpsertZoneBindings(ctx context.Context, bindings []ZoneBinding, origin string) error
	UpsertOwnedZoneBindings(ctx context.Context, bindings []ZoneBinding, boundBy string) ([]ZoneBinding, error)
	ListZoneBindings(ctx context.Context) ([]ZoneBinding, error)
	DeleteZoneBinding(ctx context.Context, provider, host string) error
}

type AvailableFilters struct {
	Types     map[string]int `json:"types"`
	Providers map[string]int `json:"providers"`
	Tags      map[string]int `json:"tags"`
} // @name AvailableFilters

type AssetTypeSummary struct {
	Count   int    `json:"count"`
	Service string `json:"service"`
} // @name AssetTypeSummary

type AssetSummary struct {
	Types     map[string]AssetTypeSummary `json:"types"`
	Providers map[string]int              `json:"providers"`
	Tags      map[string]int              `json:"tags"`
}

// querier is what a repository reads and writes through: the pool, or one transaction while an asset is held.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	Begin(ctx context.Context) (pgx.Tx, error)
}

type PostgresRepository struct {
	db       querier
	recorder metrics.Recorder
	protects Protects
}

// RepositoryOption changes how a repository works.
type RepositoryOption func(*PostgresRepository)

func NewPostgresRepository(db *pgxpool.Pool, recorder metrics.Recorder, options ...RepositoryOption) *PostgresRepository {
	r := &PostgresRepository{
		db:       db,
		recorder: recorder,
	}
	for _, o := range options {
		o(r)
	}
	return r
}

// within is the repository inside a transaction.
func (r *PostgresRepository) within(tx pgx.Tx) *PostgresRepository {
	return &PostgresRepository{db: tx, recorder: r.recorder, protects: r.protects}
}

func marshalAssetFields(asset *Asset) ([]byte, []byte, []byte, []byte, error) {
	metadataJSON, err := json.Marshal(asset.Metadata)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("marshaling metadata: %w", err)
	}

	sourcesJSON, err := json.Marshal(asset.Sources)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("marshaling sources: %w", err)
	}

	environmentsJSON, err := json.Marshal(asset.Environments)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("marshaling environments: %w", err)
	}

	externalLinksJSON, err := json.Marshal(asset.ExternalLinks)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("marshaling external links: %w", err)
	}

	return metadataJSON, sourcesJSON, environmentsJSON, externalLinksJSON, nil
}

// Create stores an asset together with what protected one that had its MRN and is put away.
func (r *PostgresRepository) Create(ctx context.Context, asset *Asset) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		in := r.within(tx)
		if err := in.insert(ctx, asset); err != nil {
			return err
		}
		return in.protect(ctx, asset)
	})
}

func (r *PostgresRepository) insert(ctx context.Context, asset *Asset) error {
	start := time.Now()

	metadataJSON, sourcesJSON, environmentsJSON, externalLinksJSON, err := marshalAssetFields(asset)
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "asset_create", time.Since(start), false)
		return err
	}

	query := `
   	INSERT INTO assets (
   		id, name, mrn, type, providers, environments, description, user_description,
   		metadata, schema, sources, tags, external_links,
   		created_by, created_at, updated_at, last_sync_at,
   		query, query_language, is_stub
   	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`

	_, err = r.db.Exec(ctx, query,
		asset.ID, asset.Name, asset.MRN, asset.Type, asset.Providers,
		environmentsJSON, asset.Description, asset.UserDescription, metadataJSON, asset.Schema,
		sourcesJSON, asset.Tags, externalLinksJSON,
		asset.CreatedBy, asset.CreatedAt, asset.UpdatedAt, asset.LastSyncAt,
		asset.Query, asset.QueryLanguage, asset.IsStub)

	duration := time.Since(start)
	success := err == nil

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			r.recorder.RecordDBQuery(ctx, "asset_create", duration, true)
			return ErrConflict
		}
		r.recorder.RecordDBQuery(ctx, "asset_create", duration, false)
		return fmt.Errorf("inserting asset: %w", err)
	}

	r.recorder.RecordDBQuery(ctx, "asset_create", duration, success)
	return nil
}

func (r *PostgresRepository) Get(ctx context.Context, id string) (*Asset, error) {
	return r.scanSingleAsset(ctx, baseSelectAsset+" WHERE id = $1", id)
}

func (r *PostgresRepository) GetByMRN(ctx context.Context, qualifiedName string) (*Asset, error) {
	query := baseSelectAsset + " WHERE LOWER(mrn) = LOWER($1) AND is_stub = FALSE"
	return r.scanSingleAsset(ctx, query, qualifiedName)
}

func (r *PostgresRepository) GetByTypeAndName(ctx context.Context, assetType, name string) (*Asset, error) {
	return r.scanSingleAsset(ctx,
		baseSelectAsset+" WHERE LOWER(type) = LOWER($1) AND LOWER(name) = LOWER($2) AND is_stub = FALSE ORDER BY starts_with(mrn, $3) LIMIT 1",
		assetType, name, MarmotAgentMRN(""))
}

func (r *PostgresRepository) GetByMRNs(ctx context.Context, mrns []string) ([]*Asset, error) {
	return r.scanMultipleAssets(ctx, baseSelectAsset+" WHERE mrn = ANY($1)", mrns)
}

func (r *PostgresRepository) ListByPattern(ctx context.Context, pattern string, assetType string) ([]*Asset, error) {
	assets, err := r.scanMultipleAssets(ctx,
		baseSelectAsset+` WHERE type = $1 AND name ~ $2 AND is_stub = FALSE`,
		assetType, fmt.Sprintf("^%s$", pattern))

	if err != nil {
		return nil, fmt.Errorf("scanning assets: %w", err)
	}

	if len(assets) > 1 {
		return nil, fmt.Errorf("found %d matches for pattern %s, expected 1", len(assets), pattern)
	}

	return assets, nil
}

// notHeld leaves out the assets of knowledge entries that have to be looked at again or have a check that fails, as knowledge.ListFilter.NotHeld does.
const notHeld = `NOT EXISTS (SELECT 1 FROM knowledge_entries held WHERE held.asset_id = assets.id AND ` + isHeld + `)`

// isHeld says of a knowledge entry, by the name of held, that it is held back.
const isHeld = `(held.review_reason <> '' OR EXISTS (SELECT 1 FROM knowledge_checks failing WHERE failing.entry_id = held.asset_id AND failing.state = 'false'))`

// confirmedOnly leaves out the assets of knowledge entries nobody has confirmed, which are stubs, where other stubs are wanted.
const confirmedOnly = "NOT (is_stub AND EXISTS (SELECT 1 FROM knowledge_entries unconfirmed WHERE unconfirmed.asset_id = assets.id AND unconfirmed.confirm_by IS NOT NULL))"

// Hold runs do while nobody else can change the asset or what its writers say about it, so what do reads still stands when it writes. Do has to go through the repository it is given: another connection would wait for this one.
func (r *PostgresRepository) Hold(ctx context.Context, id string, do func(Repository) error) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		held, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, id)
		if err != nil {
			return fmt.Errorf("locking asset: %w", err)
		}
		if held.RowsAffected() == 0 {
			return ErrNotFound
		}
		return do(r.within(tx))
	})
}

// Update also reads back whether the asset is a stub, which one nobody has confirmed stays.
func (r *PostgresRepository) Update(ctx context.Context, asset *Asset) error {
	return r.update(ctx, asset, true, true)
}

// UpdateKeepingWords is Update without the description people wrote, which someone may have saved since the asset was read. It writes the SQL only when sql is set, as a run may have stored another meanwhile.
func (r *PostgresRepository) UpdateKeepingWords(ctx context.Context, asset *Asset, sql bool) error {
	return r.update(ctx, asset, false, sql)
}

// UpdateWords writes only the description people wrote, as a source may have sent the rest since the asset was read.
func (r *PostgresRepository) UpdateWords(ctx context.Context, asset *Asset) error {
	tag, err := r.db.Exec(ctx, `UPDATE assets SET user_description = $2, updated_at = $3 WHERE id = $1`, asset.ID, asset.UserDescription, asset.UpdatedAt)
	if err != nil {
		return fmt.Errorf("updating asset: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *PostgresRepository) update(ctx context.Context, asset *Asset, words, sql bool) error {
	metadataJSON, sourcesJSON, environmentsJSON, externalLinksJSON, err := marshalAssetFields(asset)
	if err != nil {
		return err
	}

	// The MRN is left out, as only MoveMRN changes it. An update that names it waits for everybody who refers to the asset, such as a new lineage edge, and with someone in line for the asset that is a deadlock.
	query := `
   	UPDATE assets
   	SET name = $1, description = $2, user_description = CASE WHEN $17 THEN $3 ELSE user_description END, metadata = $4, schema = $5,
   		tags = $6, updated_at = $7, sources = $8, environments = $9,
   		external_links = $10, providers = $11,
   		type = $12, query = CASE WHEN $18 THEN $13 ELSE query END, query_language = CASE WHEN $18 THEN $14 ELSE query_language END, is_stub = $15
   	WHERE id = $16
   	RETURNING is_stub, user_description`

	err = r.db.QueryRow(ctx, query,
		asset.Name, asset.Description, asset.UserDescription, metadataJSON, asset.Schema,
		asset.Tags, asset.UpdatedAt, sourcesJSON, environmentsJSON,
		externalLinksJSON, asset.Providers,
		asset.Type, asset.Query, asset.QueryLanguage, asset.IsStub, asset.ID, words, sql).Scan(&asset.IsStub, &asset.UserDescription)

	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("updating asset: %w", err)
	}

	return nil
}

func (r *PostgresRepository) DeleteByMRN(ctx context.Context, mrn string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, "SELECT 1 FROM assets WHERE mrn = $1 FOR UPDATE", mrn); err != nil {
		return fmt.Errorf("locking asset: %w", err)
	}
	// Delete lineage edges first (foreign key constraint)
	_, err = tx.Exec(ctx, `
		DELETE FROM lineage_edges 
		WHERE source_mrn = $1 OR target_mrn = $1`, mrn)
	if err != nil {
		return fmt.Errorf("deleting lineage edges: %w", err)
	}

	commandTag, err := tx.Exec(ctx, "DELETE FROM assets WHERE mrn = $1", mrn)
	if err != nil {
		return fmt.Errorf("deleting asset: %w", err)
	}

	if commandTag.RowsAffected() == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing transaction: %w", err)
	}

	return nil
}

func (r *PostgresRepository) Delete(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error { return deleteForGood(ctx, tx, id) })
}

// deleteForGood deletes an asset that nothing brings back, neither as it is now nor as a run removed it once. What people wrote on another that had its MRN stays put away.
func deleteForGood(ctx context.Context, tx pgx.Tx, id string) error {
	var mrn string
	// The lock comes before the edges go, or one that a run writes meanwhile fails the deletion.
	if err := tx.QueryRow(ctx, "SELECT mrn FROM assets WHERE id = $1 FOR UPDATE", id).Scan(&mrn); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("getting asset MRN: %w", err)
	}
	if _, err := tx.Exec(ctx, `WITH words AS (DELETE FROM removed_rows WHERE asset_id = $1), marks AS (DELETE FROM removed_marks WHERE asset_id = $1 OR of_id = $1 AND asset_id IS NULL),
		digests AS (`+noDigests+`),
		kept AS (DELETE FROM removed_assets r WHERE asset_id = $1 OR mrn = $2 AND NOT `+hasRecord("r.asset_id")+` RETURNING asset_id)
		DELETE FROM removed_lineage WHERE source_id = $1 OR target_id = $1 OR source_id IN (SELECT asset_id FROM kept) OR target_id IN (SELECT asset_id FROM kept)`, id, mrn); err != nil {
		return fmt.Errorf("forgetting the asset: %w", err)
	}
	return deleteAsset(ctx, tx, id, mrn)
}

// deleteAsset deletes an asset and the lineage edges at it, which name it by MRN.
func deleteAsset(ctx context.Context, tx pgx.Tx, id, mrn string) error {
	if _, err := tx.Exec(ctx, "DELETE FROM lineage_edges WHERE source_mrn = $1 OR target_mrn = $1", mrn); err != nil {
		return fmt.Errorf("deleting lineage edges: %w", err)
	}
	commandTag, err := tx.Exec(ctx, "DELETE FROM assets WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("deleting asset: %w", err)
	}
	if commandTag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *PostgresRepository) scanAsset(ctx context.Context, row pgx.Row) (*Asset, error) {
	start := time.Now()

	var asset Asset
	var metadataJSON, sourcesJSON, environmentsJSON, externalLinksJSON, schemaJSON []byte

	err := row.Scan(
		&asset.ID, &asset.Name, &asset.MRN, &asset.Type, &asset.Providers,
		&environmentsJSON, &externalLinksJSON, &asset.Description, &asset.UserDescription,
		&metadataJSON, &schemaJSON, &sourcesJSON,
		&asset.Tags, &asset.CreatedAt, &asset.CreatedBy, &asset.UpdatedAt,
		&asset.LastSyncAt, &asset.Query, &asset.QueryLanguage, &asset.IsStub,
	)

	if err != nil {
		duration := time.Since(start)
		if errors.Is(err, pgx.ErrNoRows) {
			r.recorder.RecordDBQuery(ctx, "asset_scan", duration, true)
			return nil, ErrNotFound
		}
		r.recorder.RecordDBQuery(ctx, "asset_scan", duration, false)
		return nil, fmt.Errorf("scanning asset: %w", err)
	}

	if asset.Metadata == nil {
		asset.Metadata = make(map[string]interface{})
	}
	if asset.Environments == nil {
		asset.Environments = make(map[string]Environment)
	}
	if asset.Sources == nil {
		asset.Sources = make([]AssetSource, 0)
	}
	if asset.ExternalLinks == nil {
		asset.ExternalLinks = make([]ExternalLink, 0)
	}
	if asset.Schema == nil {
		asset.Schema = make(map[string]string)
	}
	if asset.Tags == nil {
		asset.Tags = make([]string, 0)
	}
	if asset.Providers == nil {
		asset.Providers = make([]string, 0)
	}

	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &asset.Metadata); err != nil {
			r.recorder.RecordDBQuery(ctx, "asset_scan", time.Since(start), false)
			return nil, fmt.Errorf("unmarshaling metadata: %w", err)
		}
	}

	if len(schemaJSON) > 0 {
		if err := json.Unmarshal(schemaJSON, &asset.Schema); err != nil {
			r.recorder.RecordDBQuery(ctx, "asset_scan", time.Since(start), false)
			return nil, fmt.Errorf("unmarshaling schema: %w", err)
		}
	}

	if len(sourcesJSON) > 0 {
		if err := json.Unmarshal(sourcesJSON, &asset.Sources); err != nil {
			r.recorder.RecordDBQuery(ctx, "asset_scan", time.Since(start), false)
			return nil, fmt.Errorf("unmarshaling sources: %w", err)
		}
	}

	if len(environmentsJSON) > 0 {
		if err := json.Unmarshal(environmentsJSON, &asset.Environments); err != nil {
			r.recorder.RecordDBQuery(ctx, "asset_scan", time.Since(start), false)
			return nil, fmt.Errorf("unmarshaling environments: %w", err)
		}
	}

	if len(externalLinksJSON) > 0 {
		if err := json.Unmarshal(externalLinksJSON, &asset.ExternalLinks); err != nil {
			r.recorder.RecordDBQuery(ctx, "asset_scan", time.Since(start), false)
			return nil, fmt.Errorf("unmarshaling external links: %w", err)
		}
		// Links stored before writes were checked can use other schemes, so they are left out of what is read.
		asset.ExternalLinks, _ = WebLinksOnly(asset.ExternalLinks)
	}

	if asset.MRN != nil {
		asset.MRNParts = PartsOf(*asset.MRN)
	}

	r.recorder.RecordDBQuery(ctx, "asset_scan", time.Since(start), true)
	return &asset, nil
}

func (r *PostgresRepository) scanSingleAsset(ctx context.Context, query string, args ...interface{}) (*Asset, error) {
	return r.scanAsset(ctx, r.db.QueryRow(ctx, query, args...))
}

func (r *PostgresRepository) scanMultipleAssets(ctx context.Context, query string, args ...interface{}) ([]*Asset, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying assets: %w", err)
	}
	defer rows.Close()

	assets := []*Asset{}
	for rows.Next() {
		asset, err := r.scanAsset(ctx, rows)
		if err != nil {
			return nil, err
		}
		assets = append(assets, asset)
	}

	if rows.Err() != nil {
		return nil, fmt.Errorf("iterating asset rows: %w", rows.Err())
	}

	return assets, nil
}

func (r *PostgresRepository) GetMetadataFields(ctx context.Context) ([]MetadataFieldSuggestion, error) {
	query := `
	WITH metadata_keys AS (
		-- Get top-level keys from assets (sampled for performance at scale)
		-- Using 2000 samples is sufficient since results are cached for 30s
		SELECT
			key as field,
			jsonb_typeof(value) as type,
			value
		FROM (
			SELECT metadata FROM assets
			WHERE is_stub = FALSE
			AND metadata IS NOT NULL
			AND metadata != '{}'::jsonb
			AND jsonb_typeof(metadata) = 'object'
			LIMIT 2000
		) sampled,
		jsonb_each(sampled.metadata)

		UNION ALL

		-- Get top-level keys from glossary_terms
		SELECT
			key as field,
			jsonb_typeof(value) as type,
			value
		FROM glossary_terms,
			jsonb_each(metadata)
		WHERE metadata IS NOT NULL
			AND metadata != '{}'::jsonb
			AND jsonb_typeof(metadata) = 'object'
			AND deleted_at IS NULL

		UNION ALL

		-- Get top-level keys from teams
		SELECT
			key as field,
			jsonb_typeof(value) as type,
			value
		FROM teams,
			jsonb_each(metadata)
		WHERE metadata IS NOT NULL
			AND metadata != '{}'::jsonb
			AND jsonb_typeof(metadata) = 'object'
	)
	SELECT
		field,
		type,
		COUNT(*)::bigint as count,
		CASE WHEN type NOT IN ('object', 'array')
			THEN (array_agg(value::text ORDER BY value::text))[1]
			ELSE NULL
		END as example,
		ARRAY[field] as path_parts,
		ARRAY[type] as types
	FROM metadata_keys
	GROUP BY field, type
	ORDER BY count DESC, field ASC
	LIMIT 100;`

	return r.scanMetadataFields(ctx, query)
}

func (r *PostgresRepository) GetMetadataFieldsWithContext(ctx context.Context, queryContext *MetadataContext) ([]MetadataFieldSuggestion, error) {
	query := `
	WITH metadata_keys AS (
		-- Get metadata keys from matching assets (limited for performance)
		SELECT
			key as field,
			jsonb_typeof(value) as type,
			value
		FROM (
			SELECT metadata FROM assets
			WHERE search_text @@ websearch_to_tsquery('english', $1)
			AND is_stub = FALSE
			AND metadata IS NOT NULL
			AND metadata != '{}'::jsonb
			AND jsonb_typeof(metadata) = 'object'
			LIMIT 1000
		) matched,
		jsonb_each(matched.metadata)

		UNION ALL

		-- Get metadata keys from matching glossary terms
		SELECT
			key as field,
			jsonb_typeof(value) as type,
			value
		FROM glossary_terms,
			jsonb_each(metadata)
		WHERE search_text @@ websearch_to_tsquery('english', $1)
			AND metadata IS NOT NULL
			AND metadata != '{}'::jsonb
			AND jsonb_typeof(metadata) = 'object'
			AND deleted_at IS NULL

		UNION ALL

		-- Get metadata keys from matching teams
		SELECT
			key as field,
			jsonb_typeof(value) as type,
			value
		FROM teams,
			jsonb_each(metadata)
		WHERE search_text @@ websearch_to_tsquery('english', $1)
			AND metadata IS NOT NULL
			AND metadata != '{}'::jsonb
			AND jsonb_typeof(metadata) = 'object'
	)
	SELECT
		field,
		type,
		COUNT(*)::bigint as count,
		CASE WHEN type NOT IN ('object', 'array')
			THEN (array_agg(value::text ORDER BY value::text))[1]
			ELSE NULL
		END as example,
		ARRAY[field] as path_parts,
		ARRAY[type] as types
	FROM metadata_keys
	GROUP BY field, type
	ORDER BY count DESC, field ASC
	LIMIT 100;`

	return r.scanMetadataFields(ctx, query, queryContext.Query)
}

func (r *PostgresRepository) scanMetadataFields(ctx context.Context, query string, args ...interface{}) ([]MetadataFieldSuggestion, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		log.Error().Err(err).Msg("Error executing metadata fields query")
		return nil, fmt.Errorf("querying metadata fields: %w", err)
	}
	defer rows.Close()

	suggestions := make([]MetadataFieldSuggestion, 0)
	rowCount := 0
	for rows.Next() {
		rowCount++
		var s MetadataFieldSuggestion
		if err := rows.Scan(&s.Field, &s.Type, &s.Count, &s.Example, &s.PathParts, &s.Types); err != nil {
			log.Error().Err(err).Int("row", rowCount).Msg("Error scanning metadata field row")
			return nil, fmt.Errorf("scanning metadata field: %w", err)
		}
		log.Debug().Str("field", s.Field).Str("type", s.Type).Int("count", s.Count).Msg("Scanned metadata field")
		suggestions = append(suggestions, s)
	}

	if err := rows.Err(); err != nil {
		log.Error().Err(err).Msg("Error iterating metadata fields rows")
		return nil, fmt.Errorf("iterating rows: %w", err)
	}

	log.Info().Int("total", len(suggestions)).Int("rows_scanned", rowCount).Msg("Metadata fields query completed")
	return suggestions, nil
}

func (r *PostgresRepository) GetMetadataValues(ctx context.Context, field string, prefix string, limit int) ([]MetadataValueSuggestion, error) {
	// Handle special fields: kind, type, provider
	switch field {
	case "kind":
		// Kind represents result types: asset, glossary, team, user
		// Return hardcoded values filtered by prefix
		kinds := []string{"asset", "glossary", "team", "user"}
		suggestions := []MetadataValueSuggestion{}
		for _, kind := range kinds {
			if prefix == "" || strings.Contains(strings.ToLower(kind), strings.ToLower(prefix)) {
				suggestions = append(suggestions, MetadataValueSuggestion{
					Value: kind,
					Count: 1, // Count would need to query across multiple tables
				})
			}
		}
		return suggestions, nil

	case "type":
		// Type queries the asset type column
		query := `
			SELECT
				type as value,
				COUNT(DISTINCT id) as count
			FROM assets
			WHERE is_stub = FALSE
			AND ($1 = '' OR type ILIKE '%' || $1 || '%')
			GROUP BY type
			ORDER BY count DESC, value ASC
			LIMIT $2`
		return r.scanMetadataValues(ctx, query, prefix, limit)

	case "provider":
		// Provider queries the providers array
		query := `
			SELECT
				unnest(providers) as value,
				COUNT(DISTINCT id) as count
			FROM assets
			WHERE is_stub = FALSE
			AND ($1 = '' OR EXISTS (
				SELECT 1 FROM unnest(providers) AS p WHERE p ILIKE '%' || $1 || '%'
			))
			GROUP BY value
			ORDER BY count DESC, value ASC
			LIMIT $2`
		return r.scanMetadataValues(ctx, query, prefix, limit)

	case "name":
		// Name queries the name column
		query := `
			SELECT
				name as value,
				COUNT(DISTINCT id) as count
			FROM assets
			WHERE is_stub = FALSE
			AND ($1 = '' OR name ILIKE '%' || $1 || '%')
			GROUP BY name
			ORDER BY count DESC, value ASC
			LIMIT $2`
		return r.scanMetadataValues(ctx, query, prefix, limit)

	default:
		// Try materialized view first (fast, but only includes values with count >= 2)
		query := `
			SELECT value, SUM(count)::bigint as total_count
			FROM metadata_value_counts
			WHERE field_path = $1
			AND ($2 = '' OR lower(value) LIKE lower($2) || '%')
			GROUP BY value
			ORDER BY total_count DESC, value ASC
			LIMIT $3`

		results, err := r.scanMetadataValues(ctx, query, field, prefix, limit)
		if err != nil {
			return nil, err
		}
		if len(results) > 0 {
			return results, nil
		}

		// Check if field exists at all before expensive fallback query
		// Uses the GIN index on search_index.metadata for fast lookup
		var fieldExists bool
		err = r.db.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM search_index
				WHERE type = 'asset' AND metadata ? $1
				LIMIT 1
			)`, field).Scan(&fieldExists)
		if err != nil || !fieldExists {
			return []MetadataValueSuggestion{}, nil
		}

		// Fallback: query assets directly for values that may not be in materialized view
		fallbackQuery := `
			SELECT
				CASE
					WHEN jsonb_typeof(metadata->$1) = 'string' THEN trim('"' FROM (metadata->$1)::text)
					ELSE (metadata->$1)::text
				END as value,
				COUNT(*) as count
			FROM assets
			WHERE is_stub = FALSE
			AND metadata ? $1
			AND ($2 = '' OR (metadata->$1)::text ILIKE '%' || $2 || '%')
			GROUP BY value
			ORDER BY count DESC, value ASC
			LIMIT $3`

		return r.scanMetadataValues(ctx, fallbackQuery, field, prefix, limit)
	}
}

func (r *PostgresRepository) GetMetadataValuesWithContext(ctx context.Context, field string, prefix string, limit int, queryContext *MetadataContext) ([]MetadataValueSuggestion, error) {
	// Handle special fields: kind, type, provider
	switch field {
	case "kind":
		// Kind represents result types: asset, glossary, team, user
		// Return hardcoded values filtered by prefix (context doesn't affect these)
		kinds := []string{"asset", "glossary", "team", "user"}
		suggestions := []MetadataValueSuggestion{}
		for _, kind := range kinds {
			if prefix == "" || strings.Contains(strings.ToLower(kind), strings.ToLower(prefix)) {
				suggestions = append(suggestions, MetadataValueSuggestion{
					Value: kind,
					Count: 1, // Count would need to query across multiple tables
				})
			}
		}
		return suggestions, nil

	case "type":
		// Type queries the asset type column with context
		query := `
			WITH matching_assets AS (
				SELECT id FROM assets
				WHERE search_text @@ websearch_to_tsquery('english', $1) AND is_stub = FALSE
			)
			SELECT
				a.type as value,
				COUNT(DISTINCT a.id) as count
			FROM assets a
			JOIN matching_assets ma ON a.id = ma.id
			WHERE is_stub = FALSE
			AND ($2 = '' OR a.type ILIKE '%' || $2 || '%')
			GROUP BY a.type
			ORDER BY count DESC, value ASC
			LIMIT $3`
		return r.scanMetadataValues(ctx, query, queryContext.Query, prefix, limit)

	case "provider":
		// Provider queries the providers array
		query := `
			WITH matching_assets AS (
				SELECT id FROM assets
				WHERE search_text @@ websearch_to_tsquery('english', $1) AND is_stub = FALSE
			)
			SELECT
				unnest(a.providers) as value,
				COUNT(DISTINCT a.id) as count
			FROM assets a
			JOIN matching_assets ma ON a.id = ma.id
			WHERE is_stub = FALSE
			AND ($2 = '' OR EXISTS (
				SELECT 1 FROM unnest(a.providers) AS p WHERE p ILIKE '%' || $2 || '%'
			))
			GROUP BY value
			ORDER BY count DESC, value ASC
			LIMIT $3`
		return r.scanMetadataValues(ctx, query, queryContext.Query, prefix, limit)

	case "name":
		// Name queries the name column with context
		query := `
			WITH matching_assets AS (
				SELECT id FROM assets
				WHERE search_text @@ websearch_to_tsquery('english', $1) AND is_stub = FALSE
			)
			SELECT
				a.name as value,
				COUNT(DISTINCT a.id) as count
			FROM assets a
			JOIN matching_assets ma ON a.id = ma.id
			WHERE is_stub = FALSE
			AND ($2 = '' OR a.name ILIKE '%' || $2 || '%')
			GROUP BY a.name
			ORDER BY count DESC, value ASC
			LIMIT $3`
		return r.scanMetadataValues(ctx, query, queryContext.Query, prefix, limit)

	default:
		query := `
			WITH matching_assets AS (
				SELECT id FROM assets
				WHERE search_text @@ websearch_to_tsquery('english', $1) AND is_stub = FALSE
			),
			matching_glossary AS (
				SELECT id FROM glossary_terms
				WHERE search_text @@ websearch_to_tsquery('english', $1) AND deleted_at IS NULL
			),
			matching_teams AS (
				SELECT id FROM teams
				WHERE search_text @@ websearch_to_tsquery('english', $1)
			),
			MetadataValues AS (
				SELECT
					a.id::text,
					je.key,
					je.value
				FROM assets a
				JOIN matching_assets ma ON a.id = ma.id
				CROSS JOIN LATERAL jsonb_each(a.metadata) AS je
				WHERE a.metadata IS NOT NULL

				UNION ALL

				SELECT
					g.id::text,
					je.key,
					je.value
				FROM glossary_terms g
				JOIN matching_glossary mg ON g.id = mg.id
				CROSS JOIN LATERAL jsonb_each(g.metadata) AS je
				WHERE g.metadata IS NOT NULL

				UNION ALL

				SELECT
					t.id::text,
					je.key,
					je.value
				FROM teams t
				JOIN matching_teams mt ON t.id = mt.id
				CROSS JOIN LATERAL jsonb_each(t.metadata) AS je
				WHERE t.metadata IS NOT NULL
			)
			SELECT
				value::text,
				COUNT(DISTINCT id)
			FROM MetadataValues
			WHERE key = $2
			AND (
				$3 = '' OR
				CASE
					WHEN jsonb_typeof(value) = 'string' THEN value::text ILIKE $3 || '%'
					WHEN jsonb_typeof(value) IN ('number', 'boolean') THEN value::text ILIKE $3 || '%'
					ELSE FALSE
				END
			)
			GROUP BY value
			ORDER BY COUNT(DISTINCT id) DESC, value ASC
			LIMIT $4`

		return r.scanMetadataValues(ctx, query, queryContext.Query, field, prefix, limit)
	}
}

func (r *PostgresRepository) scanMetadataValues(ctx context.Context, query string, args ...interface{}) ([]MetadataValueSuggestion, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying metadata values: %w", err)
	}
	defer rows.Close()

	suggestions := make([]MetadataValueSuggestion, 0)
	for rows.Next() {
		var s MetadataValueSuggestion
		if err := rows.Scan(&s.Value, &s.Count); err != nil {
			return nil, fmt.Errorf("scanning metadata value: %w", err)
		}
		s.Value = strings.Trim(s.Value, "\"")
		suggestions = append(suggestions, s)
	}

	return suggestions, nil
}

func (r *PostgresRepository) Summary(ctx context.Context) (*AssetSummary, error) {
	summary := &AssetSummary{
		Types:     make(map[string]AssetTypeSummary),
		Providers: make(map[string]int),
		Tags:      make(map[string]int),
	}

	// As Discover counts, a partitioned table is one asset
	folded, err := r.foldedCounts(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.Query(ctx, `
		SELECT dimension, key, count
		FROM summary_counts
		WHERE count > 0
		ORDER BY
			CASE dimension
				WHEN 'type' THEN 1
				WHEN 'provider' THEN 2
				WHEN 'tag' THEN 3
			END,
			count DESC, key ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("querying summary counts: %w", err)
	}
	defer rows.Close()

	tagCount := 0
	for rows.Next() {
		var dimension, key string
		var count int
		if err := rows.Scan(&dimension, &key, &count); err != nil {
			return nil, fmt.Errorf("scanning summary row: %w", err)
		}
		if count -= folded[CountKey{dimension, key}]; count <= 0 {
			continue
		}

		switch dimension {
		case "type":
			summary.Types[key] = AssetTypeSummary{Count: count}
		case "provider":
			summary.Providers[key] = count
			for typeName, typeSummary := range summary.Types {
				if typeSummary.Service == "" {
					typeSummary.Service = key
					summary.Types[typeName] = typeSummary
					break
				}
			}
		case "tag":
			if tagCount < 100 {
				summary.Tags[key] = count
				tagCount++
			}
		}
	}

	return summary, nil
}

func (r *PostgresRepository) GetTagSuggestions(ctx context.Context, prefix string, limit int) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT tag, COUNT(*) as cnt
		FROM asset_tags
		WHERE $1 = '' OR tag LIKE $1 || '%'
		GROUP BY tag
		ORDER BY cnt DESC, tag ASC
		LIMIT $2`,
		prefix, limit)
	if err != nil {
		return nil, fmt.Errorf("querying tag suggestions: %w", err)
	}
	defer rows.Close()

	tags := []string{}
	for rows.Next() {
		var tag string
		var cnt int
		if err := rows.Scan(&tag, &cnt); err != nil {
			return nil, fmt.Errorf("scanning tag: %w", err)
		}
		tags = append(tags, tag)
	}

	return tags, nil
}

func (r *PostgresRepository) Search(ctx context.Context, filter SearchFilter, calculateCounts bool) ([]*Asset, int, AvailableFilters, error) {
	parser := query.NewParser()
	builder := query.NewBuilder()

	searchQuery, err := parser.Parse(filter.Query)
	if err != nil {
		return nil, 0, AvailableFilters{}, fmt.Errorf("%w: %v", ErrInvalidQuery, err)
	}

	// Without a text there is nothing to rank by, and the first page comes straight from the index on ids
	baseQuery, order := `SELECT *, $1::text AS asked FROM assets`, "id"
	if searchQuery.FreeText != "" {
		baseQuery = `SELECT *, ts_rank_cd(search_text, websearch_to_tsquery('english', $1), 32) as search_rank, word_similarity($1, name) as name_similarity FROM assets`
		// Any name that has the word asked for in it comes this far, so the ones that are exactly it go first
		order = `CASE WHEN name_similarity > 0.8 THEN name_similarity * 2 ELSE search_rank END DESC, lower(name) = lower($1) DESC, id`
	}
	query, params, err := builder.BuildSQL(searchQuery, baseQuery)
	if err != nil {
		return nil, 0, AvailableFilters{}, fmt.Errorf("building query: %w", err)
	}

	// BuildSQL reserves $1 for the ranking expressions in baseQuery and leaves it empty, so the free text is bound here.
	params[0] = searchQuery.FreeText

	query = strings.TrimPrefix(query, "WITH search_results AS (")
	query = strings.TrimSuffix(query, ") SELECT * FROM search_results ORDER BY search_rank DESC")

	stubs := "is_stub = FALSE"
	if filter.IncludeStubs {
		stubs = confirmedOnly
	}
	if filter.NotHeld {
		stubs += " AND " + notHeld
	}
	if strings.Contains(query, "WHERE") {
		query += " AND " + stubs
	} else {
		query += " WHERE " + stubs
	}

	if len(filter.Types) > 0 {
		if strings.Contains(query, "WHERE") {
			query += fmt.Sprintf(" AND type = ANY($%d)", len(params)+1)
		} else {
			query += fmt.Sprintf(" WHERE type = ANY($%d)", len(params)+1)
		}
		params = append(params, filter.Types)
	}

	if len(filter.Providers) > 0 {
		if strings.Contains(query, "WHERE") {
			query += fmt.Sprintf(" AND providers && $%d", len(params)+1)
		} else {
			query += fmt.Sprintf(" WHERE providers && $%d", len(params)+1)
		}
		params = append(params, filter.Providers)
	}

	if len(filter.Tags) > 0 {
		if strings.Contains(query, "WHERE") {
			query += fmt.Sprintf(" AND tags @> $%d", len(params)+1)
		} else {
			query += fmt.Sprintf(" WHERE tags @> $%d", len(params)+1)
		}
		params = append(params, filter.Tags)
	}

	if filter.OwnerType != nil && filter.OwnerID != nil {
		// join with asset_owners table and filter by owner
		ownerCondition := ""
		if *filter.OwnerType == "user" {
			ownerCondition = fmt.Sprintf(" AND id IN (SELECT asset_id FROM asset_owners WHERE user_id = $%d)", len(params)+1)
		} else if *filter.OwnerType == "team" {
			ownerCondition = fmt.Sprintf(" AND id IN (SELECT asset_id FROM asset_owners WHERE team_id = $%d)", len(params)+1)
		}

		if ownerCondition != "" {
			if strings.Contains(query, "WHERE") {
				query += ownerCondition
			} else {
				query += " WHERE" + strings.TrimPrefix(ownerCondition, " AND")
			}
			params = append(params, *filter.OwnerID)
		}
	}

	noPartitions := func(params []any) (string, []any) { return "", params }
	var partitioned Fold
	if filter.FoldPartitions {
		tables, err := r.partitionedAmong(ctx, query, params)
		if err != nil {
			return nil, 0, AvailableFilters{}, err
		}
		fold := NewFold(filter.AskedName, searchQuery.ExactNames(), tables)
		partitioned = fold
		noPartitions = func(params []any) (string, []any) {
			clause, params := fold.Clause("id", params)
			if clause != "" {
				clause = " AND " + clause
			}
			return clause, params
		}
	}
	fold, params := noPartitions(params)

	wrappedQuery := fmt.Sprintf("WITH search_results AS (%s)", query+fold)

	availableFilters := AvailableFilters{
		Types:     make(map[string]int),
		Providers: make(map[string]int),
		Tags:      make(map[string]int),
	}
	var total int
	if filter.Query == "" {
		total, availableFilters, err = r.countListed(ctx, filter, calculateCounts, partitioned)
	} else {
		err = r.db.QueryRow(ctx, wrappedQuery+" SELECT COUNT(*) FROM search_results", params...).Scan(&total)
	}
	if err != nil {
		return nil, 0, AvailableFilters{}, fmt.Errorf("counting results: %w", err)
	}

	wrappedQuery += `
      SELECT
          id, name, mrn, type, providers, environments, external_links,
          description, user_description, metadata, schema, sources, tags,
          created_at, created_by, updated_at, last_sync_at,
          query, query_language, is_stub
      FROM search_results
      ORDER BY ` + order + `
      LIMIT $%d OFFSET $%d
  `
	params = append(params, filter.Limit, filter.Offset)
	wrappedQuery = fmt.Sprintf(wrappedQuery, len(params)-1, len(params))

	assets, err := r.scanMultipleAssets(ctx, wrappedQuery, params...)
	if err != nil {
		return nil, 0, AvailableFilters{}, fmt.Errorf("executing search: %w", err)
	}

	if calculateCounts && filter.Query != "" {
		countQuery := `
       WITH filtered_results AS (
           SELECT *
           FROM assets
           WHERE 1=1
       `
		countParams := []interface{}{}

		countQuery += " AND " + stubs

		if !strings.HasPrefix(filter.Query, "@metadata") {
			countQuery += " AND search_text @@ websearch_to_tsquery('english', $1)"
			countParams = append(countParams, filter.Query)
		} else {
			searchQ, err := parser.Parse(filter.Query)
			if err == nil && searchQ.Bool != nil {
				conditions, qParams, _ := builder.BuildConditions(searchQ.Bool)
				if len(conditions) > 0 {
					countQuery += " AND " + strings.Join(conditions, " AND ")
					countParams = append(countParams, qParams...)
				}
			}
		}
		if len(filter.Types) > 0 {
			countQuery += fmt.Sprintf(" AND type = ANY($%d)", len(countParams)+1)
			countParams = append(countParams, filter.Types)
		}
		if len(filter.Providers) > 0 {
			countQuery += fmt.Sprintf(" AND providers && $%d", len(countParams)+1)
			countParams = append(countParams, filter.Providers)
		}
		if len(filter.Tags) > 0 {
			countQuery += fmt.Sprintf(" AND tags @> $%d", len(countParams)+1)
			countParams = append(countParams, filter.Tags)
		}

		if filter.OwnerType != nil && filter.OwnerID != nil {
			if *filter.OwnerType == "user" {
				countQuery += fmt.Sprintf(" AND id IN (SELECT asset_id FROM asset_owners WHERE user_id = $%d)", len(countParams)+1)
			} else if *filter.OwnerType == "team" {
				countQuery += fmt.Sprintf(" AND id IN (SELECT asset_id FROM asset_owners WHERE team_id = $%d)", len(countParams)+1)
			}
			countParams = append(countParams, *filter.OwnerID)
		}

		fold, countParams := noPartitions(countParams)
		countQuery += fold + `
       )
       SELECT 
           (
               SELECT COALESCE(jsonb_object_agg(type, count), '{}'::jsonb)
               FROM (
                   SELECT type, COUNT(*) as count 
                   FROM filtered_results
                   GROUP BY type
               ) type_counts
           ) as types,
           (
               SELECT COALESCE(jsonb_object_agg(service, count), '{}'::jsonb)
               FROM (
                   SELECT service, COUNT(*) as count 
                   FROM filtered_results,
                   unnest(providers) as service
                   WHERE array_length(providers, 1) > 0
                   GROUP BY service
               ) service_counts
           ) as providers,
           (
               SELECT COALESCE(jsonb_object_agg(tag, count), '{}'::jsonb)
               FROM (
                   SELECT tag, COUNT(*) as count 
                   FROM filtered_results,
                   LATERAL (SELECT DISTINCT t AS tag FROM unnest(tags) t WHERE t <> '') once
                   GROUP BY tag
               ) tag_counts
           ) as tags
       `

		var types, providers, tags pgtype.JSONB
		err = r.db.QueryRow(ctx, countQuery, countParams...).Scan(&types, &providers, &tags)
		if err != nil {
			return nil, 0, AvailableFilters{}, fmt.Errorf("getting counts: %w", err)
		}

		if err := json.Unmarshal(types.Bytes, &availableFilters.Types); err != nil {
			return nil, 0, availableFilters, fmt.Errorf("unmarshaling type counts: %w", err)
		}
		if err := json.Unmarshal(providers.Bytes, &availableFilters.Providers); err != nil {
			return nil, 0, availableFilters, fmt.Errorf("unmarshaling service counts: %w", err)
		}
		if err := json.Unmarshal(tags.Bytes, &availableFilters.Tags); err != nil {
			return nil, 0, availableFilters, fmt.Errorf("unmarshaling tag counts: %w", err)
		}
	}

	return assets, total, availableFilters, nil
}

func (r *PostgresRepository) GetRunHistory(ctx context.Context, assetID string, limit, offset int) ([]*RunHistory, int, error) {
	var total int
	err := r.db.QueryRow(ctx, `SELECT COUNT(DISTINCT run_id) FROM run_history WHERE asset_id = $1`, assetID).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("counting runs: %w", err)
	}

	query := `
   	WITH run_status AS (
   		SELECT
   			run_id,
   			job_namespace,
   			job_name,
   			-- A run that failed or was aborted stays failed even when the producer sends COMPLETE afterwards, as Spark does.
   			CASE
   				WHEN bool_or(event_type = 'FAIL') THEN 'FAIL'
   				WHEN bool_or(event_type = 'ABORT') THEN 'ABORT'
   				WHEN bool_or(event_type = 'COMPLETE') THEN 'COMPLETE'
   				ELSE 'RUNNING'
   			END as status,
   			MAX(event_time) as latest_event_time,
   			-- Events of one run are cumulative, so the run's facets are every event's facets, a later event winning a facet two of them carry.
   			COALESCE((SELECT jsonb_object_agg(f.key, f.value ORDER BY rh3.event_time, rh3.created_at)
   			 FROM run_history rh3, jsonb_each(CASE WHEN jsonb_typeof(rh3.run_facets) = 'object' THEN rh3.run_facets ELSE '{}'::jsonb END) f
   			 WHERE rh3.asset_id = $1 AND rh3.run_id = rh.run_id), '{}'::jsonb) as run_facets,
   			COALESCE((SELECT jsonb_object_agg(f.key, f.value ORDER BY rh4.event_time, rh4.created_at)
   			 FROM run_history rh4, jsonb_each(CASE WHEN jsonb_typeof(rh4.job_facets) = 'object' THEN rh4.job_facets ELSE '{}'::jsonb END) f
   			 WHERE rh4.asset_id = $1 AND rh4.run_id = rh.run_id), '{}'::jsonb) as job_facets,
   			MAX(created_at) as created_at
   		FROM run_history rh
   		WHERE asset_id = $1
   		GROUP BY run_id, job_namespace, job_name
   	),
   	start_events AS (
   		SELECT run_id, MIN(event_time) as start_time
   		FROM run_history 
   		WHERE asset_id = $1 AND event_type = 'START'
   		GROUP BY run_id
   	),
   	end_events AS (
   		SELECT run_id, MAX(event_time) as end_time
   		FROM run_history 
   		WHERE asset_id = $1 AND event_type IN ('COMPLETE', 'FAIL', 'ABORT')
   		GROUP BY run_id
   	)
   	SELECT 
   		rs.run_id, rs.job_namespace, rs.job_name, rs.status,
   		rs.latest_event_time, rs.run_facets, rs.job_facets, rs.created_at,
   		se.start_time, ee.end_time
   	FROM run_status rs
   	LEFT JOIN start_events se ON rs.run_id = se.run_id
   	LEFT JOIN end_events ee ON rs.run_id = ee.run_id
   	ORDER BY rs.latest_event_time DESC
   	LIMIT $2 OFFSET $3`

	rows, err := r.db.Query(ctx, query, assetID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("querying run history: %w", err)
	}
	defer rows.Close()

	processedRuns := []*RunHistory{}
	for rows.Next() {
		var runID, jobNamespace, jobName, status string
		var eventTime, createdAt time.Time
		var startTime, endTime *time.Time
		var runFacetsJSON, jobFacetsJSON []byte

		err := rows.Scan(&runID, &jobNamespace, &jobName, &status, &eventTime,
			&runFacetsJSON, &jobFacetsJSON, &createdAt, &startTime, &endTime)
		if err != nil {
			return nil, 0, fmt.Errorf("scanning run: %w", err)
		}

		jobType := "BATCH"
		if len(jobFacetsJSON) > 0 {
			var facets map[string]interface{}
			if json.Unmarshal(jobFacetsJSON, &facets) == nil {
				if jt, ok := facets["jobType"].(map[string]interface{}); ok {
					if pt, ok := jt["processingType"].(string); ok {
						jobType = pt
					}
				}
			}
		}

		run := &RunHistory{
			ID:           runID,
			RunID:        runID,
			JobName:      jobName,
			JobNamespace: jobNamespace,
			Status:       status,
			StartTime:    startTime,
			EndTime:      endTime,
			Type:         jobType,
			EventTime:    eventTime,
			ErrorMessage: RunError(runFacetsJSON),
		}

		if run.StartTime != nil && run.EndTime != nil {
			duration := run.EndTime.Sub(*run.StartTime)
			durationMs := duration.Milliseconds()
			run.DurationMs = &durationMs
		} else if run.StartTime != nil && status == "RUNNING" {
			duration := time.Since(*run.StartTime)
			durationMs := duration.Milliseconds()
			run.DurationMs = &durationMs
		}

		processedRuns = append(processedRuns, run)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("reading run history: %w", err)
	}

	return processedRuns, total, nil
}

func (r *PostgresRepository) GetRunHistoryHistogram(ctx context.Context, assetID string, days int) ([]HistogramBucket, error) {
	query := `
	WITH date_series AS (
		SELECT generate_series(
			CURRENT_DATE - INTERVAL '%d days' + INTERVAL '1 day',
			CURRENT_DATE,
			'1 day'::interval
		)::date as bucket_date
	),
	run_events AS (
		SELECT 
			DATE(event_time) as event_date,
			run_id,
			CASE
				WHEN bool_or(event_type = 'FAIL') THEN 'FAIL'
				WHEN bool_or(event_type = 'ABORT') THEN 'ABORT'
				WHEN bool_or(event_type = 'COMPLETE') THEN 'COMPLETE'
				ELSE 'RUNNING'
			END as final_status
		FROM run_history rh
		WHERE asset_id = $1 
		AND event_time >= CURRENT_DATE - INTERVAL '%d days'
		GROUP BY DATE(event_time), run_id
	),
	daily_counts AS (
		SELECT 
			event_date,
			COUNT(*) as total,
			COUNT(*) FILTER (WHERE final_status = 'COMPLETE') as complete,
			COUNT(*) FILTER (WHERE final_status = 'FAIL') as fail,
			COUNT(*) FILTER (WHERE final_status = 'RUNNING') as running,
			COUNT(*) FILTER (WHERE final_status = 'ABORT') as abort,
			COUNT(*) FILTER (WHERE final_status NOT IN ('COMPLETE', 'FAIL', 'RUNNING', 'ABORT')) as other
		FROM run_events
		GROUP BY event_date
	)
	SELECT 
		ds.bucket_date,
		COALESCE(dc.total, 0) as total,
		COALESCE(dc.complete, 0) as complete,
		COALESCE(dc.fail, 0) as fail,
		COALESCE(dc.running, 0) as running,
		COALESCE(dc.abort, 0) as abort,
		COALESCE(dc.other, 0) as other
	FROM date_series ds
	LEFT JOIN daily_counts dc ON ds.bucket_date = dc.event_date
	ORDER BY ds.bucket_date`

	formattedQuery := fmt.Sprintf(query, days, days)

	rows, err := r.db.Query(ctx, formattedQuery, assetID)
	if err != nil {
		return nil, fmt.Errorf("querying run history histogram: %w", err)
	}
	defer rows.Close()

	buckets := []HistogramBucket{}
	for rows.Next() {
		var bucket HistogramBucket
		var date time.Time

		err := rows.Scan(&date, &bucket.Total, &bucket.Complete, &bucket.Fail,
			&bucket.Running, &bucket.Abort, &bucket.Other)
		if err != nil {
			return nil, fmt.Errorf("scanning histogram bucket: %w", err)
		}

		bucket.Date = date.Format("2006-01-02")
		buckets = append(buckets, bucket)
	}

	if rows.Err() != nil {
		return nil, fmt.Errorf("iterating histogram rows: %w", rows.Err())
	}

	return buckets, nil
}

// AddTerms associates glossary terms with an asset
func (r *PostgresRepository) AddTerms(ctx context.Context, assetID string, termIDs []string, source string, createdBy string) error {
	if len(termIDs) == 0 {
		return nil
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// An ingestion has no person to attribute the link to, and the column
	// is a user reference, so an empty author has to reach the database
	// as NULL rather than as an unparseable id.
	var author *string
	if createdBy != "" {
		author = &createdBy
	}

	// Held, so a merge moves the links made here or lets them fail. Whoever asks for a link also changes what the sources' words note, one at a time.
	lock, asked := `FOR KEY SHARE`, source == "user" || source == "service_account"
	if asked {
		lock = `FOR NO KEY UPDATE`
	}
	held, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 `+lock, assetID)
	if err != nil {
		return fmt.Errorf("holding the asset: %w", err)
	}
	if held.RowsAffected() == 0 {
		return ErrNotFound
	}

	// A deleted term keeps its row, and a link to it would be saved and shown nowhere
	var gone bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM unnest($1::text[]) AS want(id) WHERE NOT EXISTS (SELECT 1 FROM glossary_terms t WHERE t.id::text = LOWER(want.id) AND t.deleted_at IS NULL))`, termIDs).Scan(&gone); err != nil {
		return fmt.Errorf("checking the glossary terms: %w", err)
	}
	if gone {
		return ErrTermNotFound
	}

	if asked {
		if _, err := tx.Exec(ctx, `
			WITH asked AS (SELECT ARRAY(SELECT LOWER(t) FROM unnest($2::text[]) t) AS ids)
			UPDATE asset_contributions SET fields = jsonb_set(fields, '{terms_off}', (fields->'terms_off') - ids) FROM asked WHERE asset_id = $1 AND fields->'terms_off' ?| ids`, assetID, termIDs); err != nil {
			return fmt.Errorf("linking terms again: %w", err)
		}
	}

	// A person's link takes over a rule's or a pipeline's, so it stays when that one goes. A term taken off stays off until somebody asks for it again.
	for _, termID := range termIDs {
		query := `
			INSERT INTO asset_terms (asset_id, glossary_term_id, source, created_by, created_at)
			SELECT $1::text, ($2::text)::uuid, $3::text, $4::uuid, NOW()
			WHERE NOT EXISTS (SELECT 1 FROM asset_contributions WHERE asset_id = $1::text AND fields->'terms_off' ? LOWER($2::text))
			ON CONFLICT (asset_id, glossary_term_id) DO UPDATE SET source = EXCLUDED.source, created_by = EXCLUDED.created_by
			WHERE EXCLUDED.source = 'user' AND asset_terms.source IS DISTINCT FROM 'user'`

		_, err := tx.Exec(ctx, query, assetID, termID, source, author)
		if err != nil {
			return fmt.Errorf("inserting asset term: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing transaction: %w", err)
	}

	return nil
}

// RemoveTerm removes a glossary term association from an asset and notes it in the sources' words, so that neither a run nor a rule links it again.
func (r *PostgresRepository) RemoveTerm(ctx context.Context, assetID string, termID string) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, assetID); err != nil {
			return fmt.Errorf("holding the asset: %w", err)
		}
		result, err := tx.Exec(ctx, `DELETE FROM asset_terms WHERE asset_id = $1 AND glossary_term_id = $2`, assetID, termID)
		if err != nil {
			return fmt.Errorf("removing asset term: %w", err)
		}
		if result.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `
			UPDATE asset_contributions c SET fields = fields || jsonb_build_object('terms_off', COALESCE(fields->'terms_off', '[]') || jsonb_build_array(LOWER($2::text)))
			WHERE asset_id = $1 AND NOT `+edits+` AND NOT COALESCE(fields->'terms_off', '[]') ? LOWER($2::text)`, assetID, termID); err != nil {
			return fmt.Errorf("noting the removed term: %w", err)
		}
		return nil
	})
}

// GetTerms retrieves all glossary terms associated with an asset
func (r *PostgresRepository) GetTerms(ctx context.Context, assetID string) ([]AssetTerm, error) {
	terms, err := r.GetTermsOf(ctx, []string{assetID})
	if err != nil {
		return nil, err
	}
	return append([]AssetTerm{}, terms[assetID]...), nil
}

// GetTermsOf reads the glossary terms of several assets in one query, by asset.
func (r *PostgresRepository) GetTermsOf(ctx context.Context, assetIDs []string) (map[string][]AssetTerm, error) {
	query := `
		SELECT
			at.asset_id, gt.id, gt.name, gt.definition,
			at.source, at.created_at, at.created_by, u.username
		FROM asset_terms at
		JOIN glossary_terms gt ON at.glossary_term_id = gt.id
		LEFT JOIN users u ON at.created_by = u.id
		WHERE at.asset_id = ANY($1) AND gt.deleted_at IS NULL
		ORDER BY gt.name ASC`

	rows, err := r.db.Query(ctx, query, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("querying asset terms: %w", err)
	}
	defer rows.Close()

	terms := map[string][]AssetTerm{}
	for rows.Next() {
		var id string
		var term AssetTerm
		err := rows.Scan(
			&id,
			&term.TermID,
			&term.TermName,
			&term.Definition,
			&term.Source,
			&term.CreatedAt,
			&term.CreatedBy,
			&term.CreatedByUsername,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning asset term: %w", err)
		}
		terms[id] = append(terms[id], term)
	}

	if rows.Err() != nil {
		return nil, fmt.Errorf("iterating asset terms: %w", rows.Err())
	}

	return terms, nil
}

// GetAssetsByTerm retrieves all assets associated with a glossary term
func (r *PostgresRepository) GetAssetsByTerm(ctx context.Context, termID string, limit, offset int) ([]*Asset, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	countQuery := `
		SELECT COUNT(DISTINCT a.id)
		FROM assets a
		JOIN asset_terms at ON a.id = at.asset_id
		WHERE at.glossary_term_id = $1`

	var total int
	err := r.db.QueryRow(ctx, countQuery, termID).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("counting assets by term: %w", err)
	}

	// A subquery rather than a join keeps the base select's unqualified columns unambiguous, since asset_terms has its own created_at.
	query := baseSelectAsset + `
		WHERE assets.id IN (SELECT asset_id FROM asset_terms WHERE glossary_term_id = $1)
		ORDER BY assets.name ASC
		LIMIT $2 OFFSET $3`

	rows, err := r.db.Query(ctx, query, termID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("querying assets by term: %w", err)
	}
	defer rows.Close()

	assets := []*Asset{}
	for rows.Next() {
		asset, err := r.scanAsset(ctx, rows)
		if err != nil {
			return nil, 0, err
		}
		assets = append(assets, asset)
	}

	if rows.Err() != nil {
		return nil, 0, fmt.Errorf("iterating assets: %w", rows.Err())
	}

	return assets, total, nil
}

// GetMyAssets retrieves assets owned by a user or their teams with a single optimized query
func (r *PostgresRepository) GetMyAssets(ctx context.Context, userID string, teamIDs []string, limit, offset int) ([]*Asset, int, error) {
	start := time.Now()

	// Build the query to find all assets where the user or any of their teams is an owner
	countQuery := `
		SELECT COUNT(DISTINCT a.id)
		FROM assets a
		JOIN asset_owners ao ON a.id = ao.asset_id
		WHERE (ao.user_id = $1 OR ao.team_id = ANY($2))
		AND a.is_stub = FALSE`

	var total int
	err := r.db.QueryRow(ctx, countQuery, userID, teamIDs).Scan(&total)
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "get_my_assets_count", time.Since(start), false)
		return nil, 0, fmt.Errorf("counting user assets: %w", err)
	}
	r.recorder.RecordDBQuery(ctx, "get_my_assets_count", time.Since(start), true)

	query := `
		SELECT DISTINCT
			a.id, a.name, a.mrn, a.type, a.providers, a.environments, a.external_links,
			a.description, a.user_description, a.metadata, a.schema, a.sources, a.tags,
			a.created_at, a.created_by, a.updated_at, a.last_sync_at,
			a.query, a.query_language, a.is_stub
		FROM assets a
		JOIN asset_owners ao ON a.id = ao.asset_id
		WHERE (ao.user_id = $1 OR ao.team_id = ANY($2))
		AND a.is_stub = FALSE
		ORDER BY a.updated_at DESC, a.name ASC
		LIMIT $3 OFFSET $4`

	queryStart := time.Now()
	rows, err := r.db.Query(ctx, query, userID, teamIDs, limit, offset)
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "get_my_assets", time.Since(queryStart), false)
		return nil, 0, fmt.Errorf("querying user assets: %w", err)
	}
	defer rows.Close()

	assets := []*Asset{}
	for rows.Next() {
		asset, err := r.scanAsset(ctx, rows)
		if err != nil {
			r.recorder.RecordDBQuery(ctx, "get_my_assets", time.Since(queryStart), false)
			return nil, 0, err
		}
		assets = append(assets, asset)
	}

	if rows.Err() != nil {
		r.recorder.RecordDBQuery(ctx, "get_my_assets", time.Since(queryStart), false)
		return nil, 0, fmt.Errorf("iterating user assets: %w", rows.Err())
	}

	r.recorder.RecordDBQuery(ctx, "get_my_assets", time.Since(queryStart), true)
	return assets, total, nil
}

// maxRunErrorLength keeps a run's error to a readable summary; the full facet stays in the run history.
const maxRunErrorLength = 2000

// RunError reads why a run failed from its run facets: the OpenLineage errorMessage facet, the spark.exception facet openlineage-spark sends instead or the error_message of a plugin.
func RunError(runFacetsJSON []byte) string {
	if len(runFacetsJSON) == 0 {
		return ""
	}
	var facets map[string]json.RawMessage
	if err := json.Unmarshal(runFacetsJSON, &facets); err != nil {
		return ""
	}
	for _, key := range []string{"errorMessage", "spark.exception"} {
		var f struct {
			Message    string `json:"message"`
			StackTrace string `json:"stackTrace"`
			Deleted    bool   `json:"_deleted"`
		}
		if raw, ok := facets[key]; !ok || json.Unmarshal(raw, &f) != nil || f.Deleted {
			continue
		}
		msg := strings.TrimSpace(f.Message)
		if msg == "" {
			msg, _, _ = strings.Cut(strings.TrimSpace(f.StackTrace), "\n")
		}
		if msg == "" {
			continue
		}
		if r := []rune(msg); len(r) > maxRunErrorLength {
			msg = string(r[:maxRunErrorLength]) + "…"
		}
		return msg
	}
	var words string
	if raw, ok := facets["error_message"]; ok && json.Unmarshal(raw, &words) == nil {
		return safetext.Truncate(strings.TrimSpace(words), maxRunErrorLength)
	}
	return ""
}

// HasRunHistory reports whether any run has been recorded against an asset, through the run_history asset_id index.
func (r *PostgresRepository) HasRunHistory(ctx context.Context, assetID string) (bool, error) {
	var has bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM run_history WHERE asset_id = $1)`, assetID).Scan(&has); err != nil {
		return false, fmt.Errorf("checking run history: %w", err)
	}
	return has, nil
}
