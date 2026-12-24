package marmot

import (
	"context"
	"errors"

	apiclient "github.com/marmotdata/marmot/sdk/go/internal/gen/client"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/client/assets"
	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// Asset is a single catalog entry.
type Asset = models.Asset

// AssetSearchResults is the response from AssetsService.Search.
type AssetSearchResults = models.AssetSearchResponse

// AssetSummary is the response from AssetsService.Summary.
type AssetSummary = models.AssetSummaryResponse

// AssetSearchOptions filters AssetsService.Search.
type AssetSearchOptions struct {
	Query     string
	Types     []string
	Providers []string
	Tags      []string
	Limit     int64
	Offset    int64
}

// AssetExternalLink is a labeled URL attached to an asset.
type AssetExternalLink = models.AssetExternalLink

// AssetSource records where an asset's metadata originated, with a priority
// used to resolve conflicts when several sources describe the same asset.
type AssetSource = models.AssetSource

// AssetEnvironment describes an asset within a named environment (e.g. prod,
// staging), including an environment-specific path and metadata.
type AssetEnvironment = models.Environment

// CreateAssetInput is the input for AssetsService.Create. Only Name, Type, and
// Providers are required; empty optional fields are omitted from the request.
type CreateAssetInput struct {
	// MRN sets the asset's identity explicitly; Zone tells apart two systems of the same provider when the MRN is built from the name.
	MRN           string
	Zone          string
	Name          string
	Type          string
	Providers     []string
	Description   string
	Tags          []string
	Metadata      map[string]any
	Schema        map[string]string
	ExternalLinks []*AssetExternalLink
	Sources       []*AssetSource
	Environments  map[string]AssetEnvironment
}

// LookupInput identifies an asset by its natural key (type, service, name).
type LookupInput struct {
	Type    string
	Service string
	Name    string
}

// UpdateAssetInput is the input for AssetsService.Update. Empty text and maps are left as they are, while an empty list that is not nil clears it; AssetsService.Patch can clear either.
type UpdateAssetInput struct {
	Name            string
	Type            string
	Description     string
	UserDescription string
	Providers       []string
	Tags            []string
	Metadata        map[string]any
	Schema          map[string]string
	ExternalLinks   []*AssetExternalLink
	Sources         []*AssetSource
	Environments    map[string]AssetEnvironment
}

// AssetPatch is the input for AssetsService.Patch. A nil field is left as it is; anything else is written, empty values included: new("") clears a text and an empty slice or map clears a list. Clearing removes only what you wrote, so what a pipeline says about the asset shows again; clearing a Description, Schema or ExternalLinks that only a pipeline or another existing account wrote is refused. The server ignores Type and Providers, keeps the last Name when nobody else wrote one, and only ever adds to Environments and Sources.
type AssetPatch = models.UpdateAssetRequest

// AssetsService covers asset CRUD, search, summary, and tag management.
type AssetsService struct {
	gen *apiclient.Marmot
}

// Search returns assets matching opts.
func (s *AssetsService) Search(ctx context.Context, opts AssetSearchOptions) (*AssetSearchResults, error) {
	p := assets.NewGetAssetsSearchParams().WithContext(ctx)
	if opts.Query != "" {
		p = p.WithQ(&opts.Query)
	}
	if opts.Limit > 0 {
		p = p.WithLimit(&opts.Limit)
	}
	if opts.Offset > 0 {
		p = p.WithOffset(&opts.Offset)
	}
	if len(opts.Types) > 0 {
		p = p.WithTypes(opts.Types)
	}
	if len(opts.Providers) > 0 {
		p = p.WithServices(opts.Providers)
	}
	if len(opts.Tags) > 0 {
		p = p.WithTags(opts.Tags)
	}
	resp, err := s.gen.Assets.GetAssetsSearch(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Create creates a new asset.
func (s *AssetsService) Create(ctx context.Context, in CreateAssetInput) (*Asset, error) {
	body := &models.CreateAssetRequest{
		Name:          &in.Name,
		Type:          &in.Type,
		Providers:     in.Providers,
		Tags:          in.Tags,
		Description:   in.Description,
		Schema:        in.Schema,
		ExternalLinks: in.ExternalLinks,
		Sources:       in.Sources,
		Environments:  in.Environments,
		Mrn:           in.MRN,
		Zone:          in.Zone,
	}
	if len(in.Metadata) > 0 {
		body.Metadata = in.Metadata
	}
	p := assets.NewPostAssetsParams().WithContext(ctx).WithAsset(body)
	resp, err := s.gen.Assets.PostAssets(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// assetOf is the asset in the answer for a single one, which also says what the server works out about it.
func assetOf(r *models.AssetResponse) *Asset {
	if r == nil {
		return nil
	}
	return &Asset{
		AttachOnly:      r.AttachOnly,
		CreatedAt:       r.CreatedAt,
		CreatedBy:       r.CreatedBy,
		Description:     r.Description,
		Environments:    r.Environments,
		ExternalLinks:   r.ExternalLinks,
		HasRunHistory:   r.HasRunHistory,
		ID:              r.ID,
		IsStub:          r.IsStub,
		LastSyncAt:      r.LastSyncAt,
		Metadata:        r.Metadata,
		Mrn:             r.Mrn,
		MrnParts:        r.MrnParts,
		Name:            r.Name,
		ParentMrn:       r.ParentMrn,
		PreviousMrns:    r.PreviousMrns,
		Providers:       r.Providers,
		Query:           r.Query,
		QueryLanguage:   r.QueryLanguage,
		Schema:          r.Schema,
		Sources:         r.Sources,
		Tags:            r.Tags,
		Terms:           r.Terms,
		Type:            r.Type,
		UpdatedAt:       r.UpdatedAt,
		UserDescription: r.UserDescription,
	}
}

// Get fetches an asset by ID.
func (s *AssetsService) Get(ctx context.Context, id string) (*Asset, error) {
	p := assets.NewGetAssetsIDParams().WithContext(ctx).WithID(id)
	resp, err := s.gen.Assets.GetAssetsID(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return assetOf(resp.Payload), nil
}

// Lookup fetches an asset by its natural key. Returns *NotFoundError if
// no asset matches; see Find for a nil-on-miss variant.
func (s *AssetsService) Lookup(ctx context.Context, in LookupInput) (*Asset, error) {
	p := assets.NewGetAssetsLookupParams().
		WithContext(ctx).
		WithType(in.Type).
		WithService(in.Service).
		WithName(in.Name)
	resp, err := s.gen.Assets.GetAssetsLookup(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return assetOf(resp.Payload), nil
}

// Find is like Lookup but returns (nil, nil) on a 404 instead of an error.
func (s *AssetsService) Find(ctx context.Context, in LookupInput) (*Asset, error) {
	asset, err := s.Lookup(ctx, in)
	if err != nil {
		var nf *NotFoundError
		if errors.As(err, &nf) {
			return nil, nil
		}
		return nil, err
	}
	return asset, nil
}

// Update modifies an existing asset by ID. Empty text and maps on in are skipped; use Patch to clear them.
func (s *AssetsService) Update(ctx context.Context, id string, in UpdateAssetInput) (*Asset, error) {
	patch := AssetPatch{
		Name:            unlessEmpty(in.Name),
		Type:            unlessEmpty(in.Type),
		Description:     unlessEmpty(in.Description),
		UserDescription: unlessEmpty(in.UserDescription),
		Providers:       in.Providers,
		Tags:            in.Tags,
		ExternalLinks:   in.ExternalLinks,
		Sources:         in.Sources,
	}
	if len(in.Schema) > 0 {
		patch.Schema = in.Schema
	}
	if len(in.Environments) > 0 {
		patch.Environments = in.Environments
	}
	if len(in.Metadata) > 0 {
		patch.Metadata = in.Metadata
	}
	return s.Patch(ctx, id, patch)
}

// Patch changes the fields of an asset that in sets, and can clear them.
func (s *AssetsService) Patch(ctx context.Context, id string, in AssetPatch) (*Asset, error) {
	p := assets.NewPutAssetsIDParams().WithContext(ctx).WithID(id).WithAsset(&in)
	resp, err := s.gen.Assets.PutAssetsID(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// Delete removes an asset by ID.
func (s *AssetsService) Delete(ctx context.Context, id string) error {
	p := assets.NewDeleteAssetsIDParams().WithContext(ctx).WithID(id)
	_, err := s.gen.Assets.DeleteAssetsID(p, nil)
	return mapErr(err)
}

// Summary returns aggregate counts for the catalog.
func (s *AssetsService) Summary(ctx context.Context) (*AssetSummary, error) {
	p := assets.NewGetAssetsSummaryParams().WithContext(ctx)
	resp, err := s.gen.Assets.GetAssetsSummary(p, nil)
	if err != nil {
		return nil, mapErr(err)
	}
	return resp.Payload, nil
}

// AddTag adds a tag to an asset.
func (s *AssetsService) AddTag(ctx context.Context, id, tag string) error {
	p := assets.NewPostAssetsTagsIDParams().WithContext(ctx).WithID(id).WithTag(&models.TagRequest{Tag: &tag})
	_, err := s.gen.Assets.PostAssetsTagsID(p, nil)
	return mapErr(err)
}

// RemoveTag removes a tag from an asset.
func (s *AssetsService) RemoveTag(ctx context.Context, id, tag string) error {
	p := assets.NewDeleteAssetsTagsIDParams().WithContext(ctx).WithID(id).WithTag(&models.TagRequest{Tag: &tag})
	_, err := s.gen.Assets.DeleteAssetsTagsID(p, nil)
	return mapErr(err)
}
