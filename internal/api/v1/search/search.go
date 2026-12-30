package search

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/rs/zerolog/log"
)

// @Summary Unified search
// @Description Search across assets, glossary terms, teams, data products and agents. Agents are returned only to those who may view them.
// @Tags search
// @Produce json
// @Param q query string true "Search query"
// @Param types query []string false "Filter by result types (asset, glossary, team, data_product, agent)"
// @Param asset_types query string false "Comma-separated asset types to filter assets by"
// @Param providers query string false "Comma-separated providers to filter assets by"
// @Param tags query string false "Comma-separated tags to filter by"
// @Param owner query string false "Comma-separated user or team IDs; matches assets, glossary terms and data products they own"
// @Param sort query string false "Result order" Enums(relevance, popular, updated, name) default(relevance)
// @Param limit query int false "Limit" default(20)
// @Param offset query int false "Offset" default(0)
// @Param part query string false "Answer in two requests: results leaves out the total and the facets, counts leaves out the results. A search with words gives its results with the counts too" Enums(results, counts)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} search.Response
// @Failure 400 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse "The search ran out of time"
// @ID getSearch
// @Router /api/v1/search [get]
func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	queryValues := r.URL.Query()
	query := strings.TrimSpace(queryValues.Get("q"))

	if len(query) > 256 {
		common.RespondError(w, http.StatusBadRequest, "Search query must be 256 characters or less")
		return
	}

	// Parse type filters
	var types []search.ResultType
	if typeParams := queryValues["types[]"]; len(typeParams) > 0 {
		for _, t := range typeParams {
			types = append(types, search.ResultType(t))
		}
	} else if typeParam := queryValues.Get("types"); typeParam != "" {
		for _, t := range strings.Split(typeParam, ",") {
			types = append(types, search.ResultType(strings.TrimSpace(t)))
		}
	}

	// Parse limit and offset
	limit := 20
	offset := 0

	if l := queryValues.Get("limit"); l != "" {
		if val, err := strconv.Atoi(l); err == nil && val > 0 {
			limit = val
		}
	}

	if o := queryValues.Get("offset"); o != "" {
		if val, err := strconv.Atoi(o); err == nil && val >= 0 {
			offset = val
		}
	}

	// Parse asset-specific filters
	var assetTypes []string
	if assetTypesParam := queryValues.Get("asset_types"); assetTypesParam != "" {
		for _, t := range strings.Split(assetTypesParam, ",") {
			assetTypes = append(assetTypes, strings.TrimSpace(t))
		}
	}

	var providers []string
	if providersParam := queryValues.Get("providers"); providersParam != "" {
		for _, p := range strings.Split(providersParam, ",") {
			providers = append(providers, strings.TrimSpace(p))
		}
	}

	var tags []string
	if tagsParam := queryValues.Get("tags"); tagsParam != "" {
		for _, tag := range strings.Split(tagsParam, ",") {
			tags = append(tags, strings.TrimSpace(tag))
		}
	}

	var owners []string
	for _, param := range append(queryValues["owner"], queryValues["owners"]...) {
		for _, o := range strings.Split(param, ",") {
			if o = strings.TrimSpace(o); o != "" {
				owners = append(owners, o)
			}
		}
	}

	sort, ok := search.ParseSort(strings.TrimSpace(queryValues.Get("sort")))
	if !ok {
		common.RespondError(w, http.StatusBadRequest, "sort must be one of relevance, popular, updated or name")
		return
	}

	part := search.Part(queryValues.Get("part"))
	if part != "" && part != search.PartResults && part != search.PartCounts {
		common.RespondError(w, http.StatusBadRequest, "part must be results or counts")
		return
	}

	filter := search.Filter{
		Part:       part,
		Query:      query,
		Types:      types,
		AssetTypes: assetTypes,
		Providers:  providers,
		Tags:       tags,
		Owners:     owners,
		Sort:       sort,
		Limit:      limit,
		Offset:     offset,
	}
	// Without a person the search still answers, leaving out every kind that needs a permission
	if viewer, ok := common.PrincipalFromContext(r.Context()); ok {
		filter.Viewer = viewer
	}

	response, err := h.searchService.Search(r.Context(), filter)
	if errors.Is(err, search.ErrTooSlow) {
		log.Warn().Err(err).Str("query", query).Msg("A search ran out of time")
		common.RespondError(w, http.StatusServiceUnavailable, "The search took too long, so something may match that was not found. Add a word or a filter, or try again.")
		return
	}
	if err != nil {
		log.Error().Err(err).Str("query", query).Msg("Failed to execute search")
		common.RespondError(w, http.StatusInternalServerError, "Failed to execute search")
		return
	}

	// Searches that found nothing are recorded too, apart from the rest, for the zero-result list in Insights
	if query != "" {
		queryType := "full_text"
		if len(filter.Types) > 0 || len(filter.AssetTypes) > 0 || len(filter.Providers) > 0 || len(filter.Tags) > 0 || len(filter.Owners) > 0 {
			queryType = "filtered"
		}
		h.metricsService.RecordSearch(queryType, query, int64(matchedCount(response)))
	}

	if common.IsVisitor(filter.Viewer) {
		for _, found := range response.Results {
			delete(found.Metadata, "created_by")
		}
	} else {
		h.addSpans(r.Context(), response.Results)
	}
	common.RespondJSON(w, http.StatusOK, response)
}

// matchedCount is how many results a search found for its metrics: a total never covers more than the rows a search considers, so a page of results past it still counts and a page past the end of a matching search is not counted as empty.
func matchedCount(response *search.Response) int {
	return max(response.Total, response.Offset+len(response.Results))
}

// addSpans says of the tables found which period their rows are about, where Marmot read it. A search is no worse for going without.
func (h *Handler) addSpans(ctx context.Context, results []*search.Result) {
	var ids []string
	for _, found := range results {
		if found.Type == search.ResultTypeAsset {
			ids = append(ids, found.ID)
		}
	}
	spans, err := h.measured.Spans(ctx, ids)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to read which periods the tables found are about")
		return
	}
	for _, found := range results {
		if span, ok := spans[found.ID]; ok && found.Type == search.ResultTypeAsset {
			found.Span = &search.ResultSpan{Column: span.Column, First: span.First, Last: span.Last}
		}
	}
}
