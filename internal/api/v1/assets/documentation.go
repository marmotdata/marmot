package assets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/sourcetext"
	"github.com/rs/zerolog/log"
)

type DocumentationCreateRequest struct {
	MRN     string `json:"mrn" validate:"required"`
	Content string `json:"content" validate:"required"`
	Source  string `json:"source" validate:"required"`
} // @name DocumentationCreateRequest

type BatchDocumentationRequest struct {
	Documentation []assetdocs.Documentation `json:"documentation" validate:"required,min=1"`
} // @name BatchDocumentationRequest

type BatchDocumentationResponse struct {
	Results []BatchDocumentationResult `json:"results"`
} // @name BatchDocumentationResponse

type BatchDocumentationResult struct {
	Documentation assetdocs.Documentation `json:"documentation"`
	Status        string                  `json:"status"`
	Error         string                  `json:"error,omitempty"`
} // @name BatchDocumentationResult

// AssetDocumentation is a document of an asset with where it is from.
type AssetDocumentation struct {
	assetdocs.Documentation
	// Name is the provider that holds the document, or the name it was added under through the API.
	Name string `json:"name"`
	// URL is where the source shows it.
	URL string `json:"url,omitempty"`
	// ReadAt is when a run last read it at the source.
	ReadAt *time.Time `json:"read_at,omitempty"`
	// ChangedAt is when it last changed at the source, where the source says so.
	ChangedAt *time.Time `json:"changed_at,omitempty"`
	// Limited says that Marmot can't tell who may see the document at its source, so the console doesn't show it and no model reads it. Without permission to manage ingestion, its content is a notice that says so and links to the source.
	Limited bool `json:"limited,omitempty"`
	// LimitedReason is why the plugin can't tell who may see a limited document, in its own words.
	LimitedReason string `json:"limited_reason,omitempty"`
} // @name AssetDocumentation

// @Summary Create asset documentation
// @Description Create or update documentation for an asset
// @Tags assets
// @Accept json
// @Produce json
// @Param request body DocumentationCreateRequest true "Documentation creation request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} assetdocs.Documentation
// @Failure 400 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postAssetsDocumentation
// @Router /api/v1/assets/documentation/ [post]
func (h *Handler) createAssetDocumentation(w http.ResponseWriter, r *http.Request) {
	var req DocumentationCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if strings.HasPrefix(req.Source, runs.RunDocumentationSourcePrefix) {
		common.RespondError(w, http.StatusBadRequest, "Sources starting with \""+runs.RunDocumentationSourcePrefix+"\" are kept for documentation pipeline runs send")
		return
	}

	doc := assetdocs.Documentation{
		MRN:       req.MRN,
		Content:   req.Content,
		Source:    req.Source,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	if err := h.assetDocsService.Create(r.Context(), doc); err != nil {
		log.Error().Err(err).Str("mrn", req.MRN).Msg("Failed to create documentation")
		common.RespondError(w, http.StatusInternalServerError, "Failed to create documentation")
		return
	}

	common.RespondJSON(w, http.StatusOK, doc)
}

// @Summary Get plugin-sourced asset documentation
// @Description Documentation that plugins and `marmot ingest` attached to an asset, such as a dbt model's description, keyed by source. Pages people write on the asset's Docs tab are separate: list them with GET /api/v1/docs/entity/asset/pages?entity_id={mrn}. A document that may be limited at its source has a notice in place of its content for callers without permission to manage ingestion. Deprecated: use GET /api/v1/assets/documentation?mrn= instead, which survives proxies that decode %2F or merge slashes in the path.
// @Tags assets
// @Produce json
// @Param mrn path string true "Asset MRN" format(url)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {array} AssetDocumentation
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsDocumentationMrn
// @Deprecated
// @Router /api/v1/assets/documentation/{mrn} [get]
func (h *Handler) getAssetDocumentation(w http.ResponseWriter, r *http.Request) {
	mrn := r.URL.Query().Get("mrn")
	if r.PathValue("mrn") != "" {
		var err error
		mrn, err = url.QueryUnescape(strings.TrimPrefix(r.URL.Path, "/api/v1/assets/documentation/"))
		if err != nil {
			common.RespondError(w, http.StatusBadRequest, "Invalid MRN format")
			return
		}
	}
	if mrn == "" {
		common.RespondError(w, http.StatusBadRequest, "MRN required")
		return
	}

	docs, err := h.documentationOf(r, mrn)
	if err != nil {
		log.Error().Err(err).Str("mrn", mrn).Msg("Failed to get documentation")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get documentation")
		return
	}

	if len(docs) == 0 {
		common.RespondError(w, http.StatusNotFound, "Documentation not found")
		return
	}

	common.RespondJSON(w, http.StatusOK, docs)
}

// documentationOf is an asset's documentation with where each document is from. Ask Marmot, and an app that signs in as somebody, hears less than a person who looks for it: a document that isn't for a model says why in place of its content. So does one that may be limited at its source, for everybody who may not manage ingestion.
func (h *Handler) documentationOf(r *http.Request, mrn string) ([]AssetDocumentation, error) {
	ctx := r.Context()
	forModel := origin.IsAssistant(ctx) || apiauth.IssuedToApp(r, h.authService)
	managesIngestion := common.CanManageIngestion(r)
	stored, err := h.assetDocsService.Get(ctx, mrn)
	if err != nil || len(stored) == 0 {
		return nil, err
	}
	texts := map[string]sourcetext.Text{}
	a, err := h.assetService.GetByMRN(ctx, mrn)
	switch {
	case errors.Is(err, asset.ErrAssetNotFound) || errors.Is(err, asset.ErrNotFound):
	case err != nil:
		return nil, err
	default:
		found, err := sourcetext.New(documents(stored), h.assetService).Of(ctx, a)
		if err != nil {
			return nil, err
		}
		for _, t := range found {
			texts[t.Source] = t
		}
	}
	docs := make([]AssetDocumentation, 0, len(stored))
	for _, d := range stored {
		t, known := texts[d.Source]
		if forModel || !d.Open() && !managesIngestion {
			if !known {
				continue
			}
			if d.Content = t.Content; t.Withheld != "" {
				d.Content = t.NotShown()
			}
		}
		out := AssetDocumentation{Documentation: d, Name: t.Name, URL: t.URL, ReadAt: at(t.ReadAt), ChangedAt: at(t.ChangedAt), Limited: !d.Open(), LimitedReason: t.Reason}
		if out.Name == "" {
			out.Name = assetdocs.Name(d.Source)
		}
		docs = append(docs, out)
	}
	return docs, nil
}

// documents are stored documents that were read already.
type documents []assetdocs.Documentation

func (d documents) Get(context.Context, string) ([]assetdocs.Documentation, error) { return d, nil }

func at(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// @Summary Batch create documentation
// @Description Create or update documentation for multiple assets
// @Tags assets
// @Accept json
// @Produce json
// @Param request body BatchDocumentationRequest true "Batch documentation request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} BatchDocumentationResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postAssetsDocumentationBatch
// @Router /api/v1/assets/documentation/batch [post]
func (h *Handler) batchCreateDocumentation(w http.ResponseWriter, r *http.Request) {
	var req BatchDocumentationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if len(req.Documentation) == 0 {
		common.RespondError(w, http.StatusBadRequest, "At least one documentation entry is required")
		return
	}

	results := make([]BatchDocumentationResult, 0, len(req.Documentation))
	for _, doc := range req.Documentation {
		result := BatchDocumentationResult{Documentation: doc}
		if strings.HasPrefix(doc.Source, runs.RunDocumentationSourcePrefix) {
			result.Status = "failed"
			result.Error = "sources starting with \"" + runs.RunDocumentationSourcePrefix + "\" are kept for documentation pipeline runs send"
			results = append(results, result)
			continue
		}

		existing, _ := h.assetDocsService.Get(r.Context(), doc.MRN)
		doc.CreatedAt = time.Now()
		doc.UpdatedAt = time.Now()

		if err := h.assetDocsService.Create(r.Context(), doc); err != nil {
			result.Error = err.Error()
		} else {
			if len(existing) > 0 {
				result.Status = "updated"
			} else {
				result.Status = "created"
			}
		}

		results = append(results, result)
	}

	common.RespondJSON(w, http.StatusOK, BatchDocumentationResponse{Results: results})
}

// @Summary Get plugin-sourced asset documentation (query)
// @Description Same as GET /api/v1/assets/documentation/{mrn}. Takes the identifier as a query parameter, so it survives proxies that decode %2F or merge slashes in the path. A document that may be limited at its source has a notice in place of its content for callers without permission to manage ingestion.
// @Tags assets
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param mrn query string true "Asset MRN"
// @Success 200 {array} AssetDocumentation
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsDocumentation
// @Router /api/v1/assets/documentation [get]
func (h *Handler) getAssetDocumentationQuery(w http.ResponseWriter, r *http.Request) {
	h.getAssetDocumentation(w, r)
}
