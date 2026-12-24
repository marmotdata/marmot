package dataproduct

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"time"

	validator "github.com/go-playground/validator/v10"
	"github.com/marmotdata/marmot/internal/core/imageproc"
	"github.com/marmotdata/marmot/internal/query"
	"github.com/marmotdata/marmot/internal/taglist"
	"github.com/rs/zerolog/log"
)

const (
	DefaultLimit         = 50
	MaxLimit             = 100
	MaxRules             = 10
	MaxReconcileProducts = 10000
)

type CreateInput struct {
	Name        string                 `json:"name" validate:"required,min=1,max=255"`
	Description *string                `json:"description,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Owners      []OwnerInput           `json:"owners" validate:"required,min=1,dive"`
	Rules       []RuleInput            `json:"rules,omitempty" validate:"omitempty,dive"`
}

type UpdateInput struct {
	Name        *string                `json:"name,omitempty" validate:"omitempty,min=1,max=255"`
	Description *string                `json:"description,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Owners      []OwnerInput           `json:"owners,omitempty" validate:"omitempty,min=1,dive"`
}

type Service interface {
	Create(ctx context.Context, input CreateInput) (*DataProduct, error)
	Get(ctx context.Context, id string) (*DataProduct, error)
	Update(ctx context.Context, id string, input UpdateInput) (*DataProduct, error)
	Delete(ctx context.Context, id string) error
	List(ctx context.Context, offset, limit int) (*ListResult, error)
	Search(ctx context.Context, filter SearchFilter) (*ListResult, error)

	AddAssets(ctx context.Context, dataProductID string, assetIDs []string, createdBy string) error
	RemoveAsset(ctx context.Context, dataProductID string, assetID string) error
	GetManualAssets(ctx context.Context, dataProductID string, limit, offset int) (*AssetsResult, error)

	CreateRule(ctx context.Context, dataProductID string, input RuleInput) (*Rule, error)
	UpdateRule(ctx context.Context, ruleID string, input RuleInput) (*Rule, error)
	DeleteRule(ctx context.Context, ruleID string) error
	GetRules(ctx context.Context, dataProductID string) ([]Rule, error)
	PreviewRule(ctx context.Context, input RuleInput, limit int) (*RulePreview, error)

	GetResolvedAssets(ctx context.Context, dataProductID string, limit, offset int) (*ResolvedAssets, error)
	GetDataProductsForAsset(ctx context.Context, assetID string) ([]*DataProduct, error)

	// ListFiltered searches, filters, sorts and pages products on the server.
	ListFiltered(ctx context.Context, filter ListFilter) (*ListResult, error)
	GetFacets(ctx context.Context) (*Facets, error)
	// GetMembers pages through a product's assets with how each got there.
	GetMembers(ctx context.Context, dataProductID string, filter MemberFilter) (*MembersResult, error)
	// ReorderRules sets the order of a product's rules; ruleIDs must name each rule once.
	ReorderRules(ctx context.Context, dataProductID string, ruleIDs []string) ([]Rule, error)

	// Image methods
	UploadImage(ctx context.Context, dataProductID string, purpose ImagePurpose, input UploadImageInput, createdBy *string) (*ProductImageMeta, error)
	GetImage(ctx context.Context, imageID string) (*ProductImage, error)
	GetImageByPurpose(ctx context.Context, dataProductID string, purpose ImagePurpose) (*ProductImage, error)
	GetImageMeta(ctx context.Context, dataProductID string, purpose ImagePurpose) (*ProductImageMeta, error)
	DeleteImage(ctx context.Context, dataProductID string, purpose ImagePurpose) error
	ListImages(ctx context.Context, dataProductID string) ([]*ProductImageMeta, error)

	SetRuleObserver(observer RuleObserver)
	SetSearchObserver(observer SearchObserver)
}

// RuleObserver is notified when rules are created, updated, or deleted.
type RuleObserver interface {
	OnRuleCreated(ctx context.Context, rule *Rule) error
	OnRuleUpdated(ctx context.Context, rule *Rule) error
	OnRuleDeleted(ctx context.Context, ruleID string) error
}

// SearchObserver is notified when data products change.
type SearchObserver interface {
	OnEntityChanged(ctx context.Context, entityType, entityID string)
	OnEntityDeleted(ctx context.Context, entityType, entityID string)
}

type service struct {
	repo           Repository
	validator      *validator.Validate
	ruleObserver   RuleObserver
	searchObserver SearchObserver
}

func NewService(repo Repository) Service {
	return &service{
		repo:      repo,
		validator: validator.New(),
	}
}

func (s *service) SetRuleObserver(observer RuleObserver) {
	s.ruleObserver = observer
}

func (s *service) SetSearchObserver(observer SearchObserver) {
	s.searchObserver = observer
}

func (s *service) Create(ctx context.Context, input CreateInput) (*DataProduct, error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	for _, rule := range input.Rules {
		if err := s.validateRule(rule); err != nil {
			return nil, err
		}
	}

	if len(input.Rules) > MaxRules {
		return nil, fmt.Errorf("%w: maximum %d rules allowed per data product", ErrInvalidInput, MaxRules)
	}

	now := time.Now().UTC()
	dp := &DataProduct{
		Name:        input.Name,
		Description: input.Description,
		Metadata:    input.Metadata,
		Tags:        taglist.Clean(input.Tags),
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := s.repo.Create(ctx, dp, input.Owners); err != nil {
		return nil, err
	}

	for _, ruleInput := range input.Rules {
		rule, err := s.repo.CreateRule(ctx, dp.ID, &ruleInput)
		if err != nil {
			return nil, fmt.Errorf("creating rule: %w", err)
		}
		if s.ruleObserver != nil {
			if err := s.ruleObserver.OnRuleCreated(ctx, rule); err != nil {
				log.Warn().Err(err).Str("rule_id", rule.ID).Msg("Failed to evaluate rule on create, will reconcile later")
			}
		}
	}

	if s.searchObserver != nil {
		s.searchObserver.OnEntityChanged(ctx, "data_product", dp.ID)
	}

	return s.Get(ctx, dp.ID)
}

func (s *service) Get(ctx context.Context, id string) (*DataProduct, error) {
	dp, err := s.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if dp.AssetTypes, err = s.repo.GetAssetTypes(ctx, id); err != nil {
		return nil, err
	}
	if err := s.repo.FillPopularity(ctx, []*DataProduct{dp}); err != nil {
		return nil, err
	}
	return dp, nil
}

func (s *service) Update(ctx context.Context, id string, input UpdateInput) (*DataProduct, error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	existing, err := s.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}

	if input.Name != nil {
		existing.Name = *input.Name
	}
	if input.Description != nil {
		existing.Description = input.Description
	}
	if input.Metadata != nil {
		existing.Metadata = input.Metadata
	}
	if input.Tags != nil {
		existing.Tags = taglist.Clean(input.Tags)
	}

	existing.UpdatedAt = time.Now().UTC()

	if err := s.repo.Update(ctx, existing, input.Owners); err != nil {
		return nil, err
	}

	if s.searchObserver != nil {
		s.searchObserver.OnEntityChanged(ctx, "data_product", id)
	}

	return s.Get(ctx, id)
}

func (s *service) Delete(ctx context.Context, id string) error {
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	if s.searchObserver != nil {
		s.searchObserver.OnEntityDeleted(ctx, "data_product", id)
	}
	return nil
}

func (s *service) List(ctx context.Context, offset, limit int) (*ListResult, error) {
	if limit <= 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}
	if offset < 0 {
		offset = 0
	}

	return s.repo.List(ctx, offset, limit)
}

func (s *service) Search(ctx context.Context, filter SearchFilter) (*ListResult, error) {
	if err := s.validator.Struct(filter); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	if filter.Limit <= 0 {
		filter.Limit = DefaultLimit
	} else if filter.Limit > MaxLimit {
		filter.Limit = MaxLimit
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}

	return s.repo.Search(ctx, filter)
}

func (s *service) AddAssets(ctx context.Context, dataProductID string, assetIDs []string, createdBy string) error {
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return err
	}

	if len(assetIDs) == 0 {
		return fmt.Errorf("%w: at least one asset ID required", ErrInvalidInput)
	}

	return s.repo.AddAssets(ctx, dataProductID, assetIDs, createdBy)
}

func (s *service) RemoveAsset(ctx context.Context, dataProductID string, assetID string) error {
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return err
	}

	return s.repo.RemoveAsset(ctx, dataProductID, assetID)
}

func (s *service) GetManualAssets(ctx context.Context, dataProductID string, limit, offset int) (*AssetsResult, error) {
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return nil, err
	}

	if limit <= 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}
	if offset < 0 {
		offset = 0
	}

	return s.repo.GetManualAssets(ctx, dataProductID, limit, offset)
}

func (s *service) CreateRule(ctx context.Context, dataProductID string, input RuleInput) (*Rule, error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	if err := s.validateRule(input); err != nil {
		return nil, err
	}

	dp, err := s.repo.Get(ctx, dataProductID)
	if err != nil {
		return nil, err
	}

	if len(dp.Rules) >= MaxRules {
		return nil, fmt.Errorf("%w: maximum %d rules allowed per data product", ErrInvalidInput, MaxRules)
	}

	rule, err := s.repo.CreateRule(ctx, dataProductID, &input)
	if err != nil {
		return nil, err
	}

	if s.ruleObserver != nil {
		if err := s.ruleObserver.OnRuleCreated(ctx, rule); err != nil {
			log.Warn().Err(err).Str("rule_id", rule.ID).Msg("Failed to evaluate rule on create, will reconcile later")
		}
	}

	return rule, nil
}

func (s *service) UpdateRule(ctx context.Context, ruleID string, input RuleInput) (*Rule, error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	if err := s.validateRule(input); err != nil {
		return nil, err
	}

	rule, err := s.repo.UpdateRule(ctx, ruleID, &input)
	if err != nil {
		return nil, err
	}

	if s.ruleObserver != nil {
		if err := s.ruleObserver.OnRuleUpdated(ctx, rule); err != nil {
			log.Warn().Err(err).Str("rule_id", rule.ID).Msg("Failed to evaluate rule on update, will reconcile later")
		}
	}

	return rule, nil
}

func (s *service) DeleteRule(ctx context.Context, ruleID string) error {
	if s.ruleObserver != nil {
		if err := s.ruleObserver.OnRuleDeleted(ctx, ruleID); err != nil {
			log.Warn().Err(err).Str("rule_id", ruleID).Msg("Failed to clean up rule memberships on delete")
		}
	}

	return s.repo.DeleteRule(ctx, ruleID)
}

func (s *service) GetRules(ctx context.Context, dataProductID string) ([]Rule, error) {
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return nil, err
	}

	return s.repo.GetRules(ctx, dataProductID)
}

func (s *service) PreviewRule(ctx context.Context, input RuleInput, limit int) (*RulePreview, error) {
	if err := s.validateRule(input); err != nil {
		return &RulePreview{
			AssetIDs:   []string{},
			AssetCount: 0,
			Errors:     []string{err.Error()},
		}, nil
	}

	if limit <= 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}

	return s.repo.PreviewRule(ctx, &input, limit)
}

func (s *service) GetResolvedAssets(ctx context.Context, dataProductID string, limit, offset int) (*ResolvedAssets, error) {
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return nil, err
	}

	if limit <= 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}
	if offset < 0 {
		offset = 0
	}

	return s.repo.ResolveAssets(ctx, dataProductID, limit, offset)
}

func (s *service) GetDataProductsForAsset(ctx context.Context, assetID string) ([]*DataProduct, error) {
	return s.repo.GetDataProductsForAsset(ctx, assetID)
}

// Image methods

func (s *service) UploadImage(ctx context.Context, dataProductID string, purpose ImagePurpose, input UploadImageInput, createdBy *string) (*ProductImageMeta, error) {
	// Validate image type
	if !ValidImageTypes[input.ContentType] {
		return nil, fmt.Errorf("%w: allowed types are JPEG, PNG, GIF, WebP", ErrInvalidImageType)
	}

	// Verify actual content matches declared type
	detectedType := http.DetectContentType(input.Data)
	if !ValidImageTypes[detectedType] {
		return nil, fmt.Errorf("%w: detected type %s", ErrInvalidImageType, detectedType)
	}

	// Validate image size
	if len(input.Data) > MaxImageSizeBytes {
		return nil, fmt.Errorf("%w: maximum size is 5MB", ErrImageTooLarge)
	}

	// Re-encode to strip non-image payloads and validate dimensions
	sanitized, err := imageproc.SanitizeImage(input.Data, input.ContentType)
	if err != nil {
		return nil, fmt.Errorf("image sanitization failed: %w", err)
	}
	input.Data = sanitized.Data
	input.ContentType = sanitized.ContentType

	// Validate purpose
	switch purpose {
	case ImagePurposeIcon, ImagePurposeHeader:
		// Valid
	default:
		return nil, fmt.Errorf("%w: invalid purpose %s", ErrInvalidInput, purpose)
	}

	// Verify data product exists
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return nil, err
	}

	image, err := s.repo.UploadProductImage(ctx, dataProductID, purpose, input, createdBy)
	if err != nil {
		return nil, err
	}

	return &ProductImageMeta{
		ID:            image.ID,
		DataProductID: image.DataProductID,
		Purpose:       image.Purpose,
		Filename:      image.Filename,
		ContentType:   image.ContentType,
		SizeBytes:     image.SizeBytes,
		URL:           fmt.Sprintf("/api/v1/products/images/%s/%s", image.DataProductID, image.Purpose),
		CreatedAt:     image.CreatedAt,
	}, nil
}

func (s *service) GetImage(ctx context.Context, imageID string) (*ProductImage, error) {
	return s.repo.GetProductImage(ctx, imageID)
}

func (s *service) GetImageByPurpose(ctx context.Context, dataProductID string, purpose ImagePurpose) (*ProductImage, error) {
	return s.repo.GetProductImageByPurpose(ctx, dataProductID, purpose)
}

func (s *service) GetImageMeta(ctx context.Context, dataProductID string, purpose ImagePurpose) (*ProductImageMeta, error) {
	return s.repo.GetProductImageMeta(ctx, dataProductID, purpose)
}

func (s *service) DeleteImage(ctx context.Context, dataProductID string, purpose ImagePurpose) error {
	// Verify data product exists
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return err
	}

	return s.repo.DeleteProductImage(ctx, dataProductID, purpose)
}

func (s *service) ListImages(ctx context.Context, dataProductID string) ([]*ProductImageMeta, error) {
	// Verify data product exists
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return nil, err
	}

	return s.repo.ListProductImages(ctx, dataProductID)
}

func (s *service) validateRule(input RuleInput) error {
	switch input.RuleType {
	case RuleTypeQuery:
		if input.QueryExpression == nil || *input.QueryExpression == "" {
			return fmt.Errorf("%w: query_expression required for query rule type", ErrInvalidInput)
		}

		parser := query.NewParser()
		if _, err := parser.Parse(*input.QueryExpression); err != nil {
			return fmt.Errorf("%w: invalid query syntax: %v", ErrInvalidInput, err)
		}
	case RuleTypeMetadataMatch:
		if input.MetadataField == nil || *input.MetadataField == "" {
			return fmt.Errorf("%w: metadata_field required for metadata_match rule type", ErrInvalidInput)
		}
		if input.PatternType == nil || *input.PatternType == "" {
			return fmt.Errorf("%w: pattern_type required for metadata_match rule type", ErrInvalidInput)
		}
		if input.PatternValue == nil || *input.PatternValue == "" {
			return fmt.Errorf("%w: pattern_value required for metadata_match rule type", ErrInvalidInput)
		}

		if *input.PatternType == PatternTypeRegex {
			if _, err := regexp.Compile(*input.PatternValue); err != nil {
				return fmt.Errorf("%w: invalid regex pattern: %v", ErrInvalidInput, err)
			}
		}
	default:
		return fmt.Errorf("%w: invalid rule_type", ErrInvalidInput)
	}

	return nil
}

func (s *service) ListFiltered(ctx context.Context, filter ListFilter) (*ListResult, error) {
	if filter.Limit <= 0 {
		filter.Limit = DefaultLimit
	} else if filter.Limit > MaxLimit {
		filter.Limit = MaxLimit
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	switch filter.Sort {
	case "", SortName, SortUpdated, SortPopular:
	default:
		return nil, fmt.Errorf("%w: sort must be name, updated or popular", ErrInvalidInput)
	}
	switch filter.Mine {
	case "", MineOnly, MineExclude:
	default:
		return nil, fmt.Errorf("%w: mine must be only or exclude", ErrInvalidInput)
	}
	return s.repo.ListFiltered(ctx, filter)
}

func (s *service) GetFacets(ctx context.Context) (*Facets, error) {
	return s.repo.GetFacets(ctx)
}

func (s *service) GetMembers(ctx context.Context, dataProductID string, filter MemberFilter) (*MembersResult, error) {
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return nil, err
	}
	if filter.Limit <= 0 {
		filter.Limit = DefaultLimit
	} else if filter.Limit > MaxLimit {
		filter.Limit = MaxLimit
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	switch filter.Source {
	case "", SourceManual, SourceRule:
	default:
		return nil, fmt.Errorf("%w: source must be manual or rule", ErrInvalidInput)
	}
	switch filter.Sort {
	case "", SortName, SortPopular:
	default:
		return nil, fmt.Errorf("%w: sort must be name or popular", ErrInvalidInput)
	}
	return s.repo.GetMembers(ctx, dataProductID, filter)
}

func (s *service) ReorderRules(ctx context.Context, dataProductID string, ruleIDs []string) ([]Rule, error) {
	if _, err := s.repo.Get(ctx, dataProductID); err != nil {
		return nil, err
	}
	if err := s.repo.ReorderRules(ctx, dataProductID, ruleIDs); err != nil {
		return nil, err
	}
	return s.repo.GetRules(ctx, dataProductID)
}
