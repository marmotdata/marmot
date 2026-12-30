package assets

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/query"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

type SearchFilter struct {
	Query     string   `json:"query" validate:"omitempty"`
	Types     []string `json:"types" validate:"omitempty"`
	Providers []string `json:"services" validate:"omitempty"`
	Tags      []string `json:"tags" validate:"omitempty"`
}

type SearchResponse struct {
	Assets  []*asset.Asset         `json:"assets"`
	Total   int                    `json:"total"`
	Limit   int                    `json:"limit"`
	Offset  int                    `json:"offset"`
	Filters asset.AvailableFilters `json:"filters"`
	// TotalAtLeast says that more may match than the total. A search with words counts its first 1,000 matches, or what it has found when it runs out of time.
	TotalAtLeast bool `json:"total_at_least,omitempty"`
	// Incomplete says that the search ran out of time, so an asset that matches may be missing.
	Incomplete bool `json:"incomplete,omitempty"`
} // @name AssetSearchResponse

// @Summary Search assets
// @Description Search for assets using query string and filters. A search with words is answered from the best matches, so its total stops at 1,000 and total_at_least then says that there may be more. Ask for calculateCounts to have every match counted.
// @Tags assets
// @Accept json
// @Produce json
// @Param q query string false "Search query"
// @Param types query []string false "Filter by asset types"
// @Param services query []string false "Filter by services"
// @Param tags query []string false "Filter by tags"
// @Param limit query int false "Number of items to return" default(50)
// @Param offset query int false "Number of items to skip" default(0)
// @Param calculateCounts query bool false "Calculate filter counts" default(false)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} SearchResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse "The search ran out of time"
// @ID getAssetsSearch
// @Router /api/v1/assets/search [get]
func (h *Handler) searchAssets(w http.ResponseWriter, r *http.Request) {
	queryValues := r.URL.Query()
	searchQuery := queryValues.Get("q")

	if len(searchQuery) > 256 {
		common.RespondError(w, http.StatusBadRequest, "Search query must be 256 characters or less")
		return
	}

	filter, err := parseFilter(r)
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid filter parameters")
		return
	}

	searchFilter := asset.SearchFilter{
		Query:     searchQuery,
		Types:     filter.Types,
		Providers: filter.Providers,
		Tags:      filter.Tags,
		Limit:     filter.Limit,
		Offset:    filter.Offset,
		OwnerType: filter.OwnerType,
		OwnerID:   filter.OwnerID,
	}

	calculateCounts := queryValues.Get("calculateCounts") == "true"

	response := SearchResponse{Limit: searchFilter.Limit, Offset: searchFilter.Offset}
	var results []*asset.Asset
	var total int
	var availableFilters asset.AvailableFilters
	if h.search != nil && !calculateCounts && len(filter.Tags) < 2 && plainWords(searchQuery) {
		results, err = h.searchWords(r.Context(), searchFilter, &response)
		total = response.Total
	} else {
		results, total, availableFilters, err = h.assetService.Search(r.Context(), searchFilter, calculateCounts)
	}
	if err != nil {
		switch {
		case errors.Is(err, asset.ErrInvalidInput), errors.Is(err, asset.ErrInvalidQuery):
			common.RespondError(w, http.StatusBadRequest, "Invalid search query")
		case errors.Is(err, search.ErrTooSlow):
			log.Warn().Err(err).Str("query", searchQuery).Msg("A search ran out of time")
			common.RespondError(w, http.StatusServiceUnavailable, "The search took too long, so something may match that was not found. Add a word or a filter, or try again.")
		default:
			log.Error().Err(err).Str("query", searchQuery).Msg("Search failed")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	// Searches that found nothing are recorded too, apart from the rest, for the zero-result list in Insights
	if searchQuery != "" {
		queryType := "full_text"
		if len(filter.Types) > 0 || len(filter.Providers) > 0 || len(filter.Tags) > 0 {
			queryType = "filtered"
		}
		h.metricsService.RecordSearch(queryType, searchQuery, int64(total))
	}

	response.Assets, response.Total, response.Filters = common.ForReader(r.Context(), h.measured, results...), total, availableFilters
	common.RespondJSON(w, http.StatusOK, response)
}

// plainWords reports whether a search asks for words alone, without conditions such as @type.
func plainWords(q string) bool {
	parsed, err := query.NewParser().Parse(q)
	return err == nil && parsed.FreeText != "" && !parsed.HasStructuredFilters()
}

// searchWords finds assets by words as the search of everything does, which looks at the best matches only instead of ranking the whole catalog. It says in the response how many there are and whether that is all.
func (h *Handler) searchWords(ctx context.Context, f asset.SearchFilter, response *SearchResponse) ([]*asset.Asset, error) {
	filter := search.Filter{Query: f.Query, Types: []search.ResultType{search.ResultTypeAsset}, AssetTypes: f.Types, Providers: f.Providers, Tags: f.Tags, EveryAsset: true}
	if f.OwnerID != nil && f.OwnerType != nil && (*f.OwnerType == "user" || *f.OwnerType == "team") {
		filter.Owners = []string{*f.OwnerID}
	}
	found, seen := []*asset.Asset{}, map[string]bool{}
	for read := 0; len(found) < f.Limit; {
		// As many as a search gives at once
		filter.Limit, filter.Offset = min(f.Limit-len(found), 100), f.Offset+read
		page, err := h.search.Search(ctx, filter)
		if err != nil {
			return nil, err
		}
		response.Total = max(response.Total, page.Total)
		response.TotalAtLeast = response.TotalAtLeast || page.TotalAtLeast
		response.Incomplete = response.Incomplete || page.Incomplete
		var ids []string
		for _, result := range page.Results {
			// A search that has no time to move documents up has the rows after them further up than the one before it had, so some come again
			if !seen[result.ID] {
				ids, seen[result.ID] = append(ids, result.ID), true
			}
		}
		assets, err := h.assetService.GetByIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		found, read = append(found, assets...), read+len(page.Results)
		if len(page.Results) < filter.Limit {
			break
		}
	}
	return found, nil
}

// @Summary Match asset pattern
// @Description Find assets matching a pattern
// @Tags assets
// @Produce json
// @Param pattern query string true "Asset pattern to match"
// @Param type query string true "Asset type"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {array} asset.Asset
// @Failure 400 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsMatchPattern
// @Router /api/v1/assets/match-pattern/ [get]
func (h *Handler) matchAssetPattern(w http.ResponseWriter, r *http.Request) {
	pattern := r.URL.Query().Get("pattern")
	if pattern == "" {
		common.RespondError(w, http.StatusBadRequest, "pattern parameter is required")
		return
	}

	assetType := r.URL.Query().Get("type")
	if assetType == "" {
		common.RespondError(w, http.StatusBadRequest, "type parameter is required")
		return
	}

	result, err := h.assetService.ListByPattern(r.Context(), pattern, assetType)
	if err != nil {
		log.Error().Err(err).
			Str("pattern", pattern).
			Str("type", assetType).
			Msg("Failed to match pattern")
		common.RespondError(w, http.StatusInternalServerError, "Failed to match pattern")
		return
	}

	common.RespondJSON(w, http.StatusOK, common.ForReader(r.Context(), h.measured, result...))
}

func parseFilter(r *http.Request) (asset.Filter, error) {
	query := r.URL.Query()

	limit := common.ParseLimit(query.Get("limit"), 50, 1000)
	offset := common.ParseOffset(query.Get("offset"))

	var types, providers, tags []string
	if typesStr := query.Get("types"); typesStr != "" {
		types = strings.Split(typesStr, ",")
	}
	// The documented name of this filter is services, which is what the
	// generated clients send. The UI has always sent providers. Both name
	// the same thing, so both are read.
	providersStr := query.Get("services")
	if providersStr == "" {
		providersStr = query.Get("providers")
	}
	if providersStr != "" {
		providers = strings.Split(providersStr, ",")
	}
	if tagsStr := query.Get("tags"); tagsStr != "" {
		tags = strings.Split(tagsStr, ",")
	}

	var updatedAfter *time.Time
	if updatedAfterStr := query.Get("updatedAfter"); updatedAfterStr != "" {
		parsedTime, err := time.Parse(time.RFC3339, updatedAfterStr)
		if err != nil {
			return asset.Filter{}, err
		}
		updatedAfter = &parsedTime
	}

	var ownerType, ownerID *string
	if ownerTypeStr := query.Get("owner_type"); ownerTypeStr != "" {
		ownerType = &ownerTypeStr
	}
	if ownerIDStr := query.Get("owner_id"); ownerIDStr != "" {
		ownerID = &ownerIDStr
	}

	return asset.Filter{
		Limit:        limit,
		Offset:       offset,
		Types:        types,
		Providers:    providers,
		Tags:         tags,
		UpdatedAfter: updatedAfter,
		OwnerType:    ownerType,
		OwnerID:      ownerID,
	}, nil
}

// @Summary Lookup asset by type, service, and name
// @Description Get an asset by its type, service (provider), and name. Deprecated: use GET /api/v1/assets/lookup?type=&service=&name= instead, which survives proxies that decode %2F or merge slashes in the path.
// @Tags assets
// @Produce json
// @Param type path string true "Asset type"
// @Param service path string true "Service/Provider name"
// @Param name path string true "Asset name"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} AssetResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsLookupTypeServiceName
// @Deprecated
// @Router /api/v1/assets/lookup/{type}/{service}/{name} [get]
func (h *Handler) lookupAsset(w http.ResponseWriter, r *http.Request) {
	param := func(key string) string {
		if v := r.PathValue(key); v != "" {
			return v
		}
		return r.URL.Query().Get(key)
	}
	mrnStr, err := lookupMRN(param("type"), param("service"), param("name"))
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := h.assetService.GetByMRN(r.Context(), mrnStr)
	if err != nil {
		switch err {
		case asset.ErrAssetNotFound:
			common.RespondError(w, http.StatusNotFound, "asset not found")
		default:
			log.Error().
				Err(err).
				Str("endpoint", r.URL.Path).
				Str("method", r.Method).
				Str("mrn", mrnStr).
				Msg("Failed to lookup asset")

			common.RespondError(w, http.StatusInternalServerError, "Failed to lookup asset")
		}
		return
	}

	h.metricsService.GetRecorder().RecordAssetView(r.Context(), result.ID, result.Type, *result.Name, result.Providers[0])
	h.lookups.Record(r.Context(), lookups.CategoryAssetDetail)

	common.RespondJSON(w, http.StatusOK, h.enrichAssetResponse(r, result))
}

// lookupMRN builds the MRN a lookup names with the constructor MRN creation uses, so a raw name such as marmotdata/marmot and its slugged form marmotdata-marmot reach the same asset. The service segment carries the zone, provider@zone, exactly as it appears in the MRN and so in the asset's URL; a URL from before kinded MRNs has no zone and resolves the same way.
func lookupMRN(assetType, service, name string) (string, error) {
	provider, zone, _ := strings.Cut(service, "@")
	return asset.CanonicalMRN(mrn.Asset(assetType, provider, name).WithZone(zone).String())
}

// @Summary Lookup asset by type, service, and name (query)
// @Description Same as GET /api/v1/assets/lookup/{type}/{service}/{name}. Takes the identifier as a query parameter, so it survives proxies that decode %2F or merge slashes in the path.
// @Tags assets
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param type query string true "Asset type"
// @Param service query string true "Service/Provider name, with @zone when the MRN has one"
// @Param name query string true "Asset name"
// @Success 200 {object} AssetResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsLookup
// @Router /api/v1/assets/lookup [get]
func (h *Handler) lookupAssetQuery(w http.ResponseWriter, r *http.Request) {
	h.lookupAsset(w, r)
}
