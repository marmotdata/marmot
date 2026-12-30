package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

type StartRunRequest struct {
	PipelineName string                 `json:"pipeline_name" validate:"required"`
	SourceName   string                 `json:"source_name" validate:"required"`
	Config       plugin.RawPluginConfig `json:"config"`
} // @name StartRunRequest

type CompleteRunRequest struct {
	RunID   string             `json:"run_id" validate:"required"`
	Status  plugin.RunStatus   `json:"status" validate:"required"`
	Summary *plugin.RunSummary `json:"summary"`
	Error   string             `json:"error,omitempty"`
} // @name CompleteRunRequest

type RenewRunRequest struct {
	RunID string `json:"run_id" validate:"required"`
} // @name RenewRunRequest

// CreateRunHistoryRequest is one run event a plugin observed against an
// asset, for example an Airflow DAG run or an OpenMetadata pipeline
// execution.
type CreateRunHistoryRequest struct {
	AssetMRN     string                 `json:"asset_mrn"`
	RunID        string                 `json:"run_id"`
	JobNamespace string                 `json:"job_namespace"`
	JobName      string                 `json:"job_name"`
	EventType    string                 `json:"event_type"`
	EventTime    time.Time              `json:"event_time"`
	RunFacets    map[string]interface{} `json:"run_facets,omitempty"`
	JobFacets    map[string]interface{} `json:"job_facets,omitempty"`
} // @name CreateRunHistoryRequest

type BatchCreateRequest struct {
	// Assets may be empty or absent: a discovery that found only lineage, documentation or glossary terms sends those alone, and one that found nothing at all removes what the source sent before only with remove_all.
	Assets        []CreateAssetRequest        `json:"assets"`
	Lineage       []CreateLineageRequest      `json:"lineage"`
	Documentation []CreateDocRequest          `json:"documentation"`
	Statistics    []CreateStatRequest         `json:"statistics"`
	RunHistory    []CreateRunHistoryRequest   `json:"run_history"`
	GlossaryTerms []CreateGlossaryTermRequest `json:"glossary_terms,omitempty"`
	// ZoneBindings are the hosts the plugin connected to and the zone each belongs to.
	ZoneBindings []asset.ZoneBinding `json:"zone_bindings,omitempty"`
	// NotRead are the parts of the source the run could not read. What earlier runs of the pipeline sent of them is kept, and the run gets a warning for each.
	NotRead []plugin.NotRead `json:"not_read,omitempty"`
	// ReachedAt are the addresses the run reached its source at, which show where the source runs.
	ReachedAt []pluginsdk.Identifier `json:"reached_at,omitempty"`
	// ReadInFull says that whatever is missing from this batch, apart from the parts in not_read, is really gone from the source. Without it a container that is sent empty, such as a database, keeps what earlier runs found in it, since that may not have been readable. Either way a type that the batch has none of keeps its assets when there were two or more, and a batch with no assets removes none.
	ReadInFull bool `json:"read_in_full,omitempty"`
	// RemoveAll removes everything earlier runs of the pipeline sent that is missing from this batch, so an empty batch removes it all. Only whoever started the run may set it.
	RemoveAll    bool                   `json:"remove_all,omitempty"`
	Config       plugin.RawPluginConfig `json:"config"`
	PipelineName string                 `json:"pipeline_name" validate:"required"`
	SourceName   string                 `json:"source_name" validate:"required"`
	RunID        string                 `json:"run_id" validate:"required"`
} // @name BatchCreateRequest

// CreateGlossaryTermRequest is one business term the source system
// curates. Terms are identified by Name, so Parent carries the name of
// the term this one sits under rather than an id the plugin cannot know.
// A server that predates this field ignores it, as does a plugin that
// never sends one.
type CreateGlossaryTermRequest struct {
	Name        string                 `json:"name"`
	Definition  string                 `json:"definition"`
	Description string                 `json:"description,omitempty"`
	Parent      string                 `json:"parent,omitempty"`
	Synonyms    []string               `json:"synonyms,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	// RelatedTerms names terms that sit beside this one; each the glossary holds is linked both ways.
	RelatedTerms []string `json:"related_terms,omitempty"`
	// AssetMRNs are assets the term describes; each the catalog holds is linked to the term, and a missing one is skipped.
	AssetMRNs []string `json:"asset_mrns,omitempty"`
} // @name CreateGlossaryTermRequest

type DestroyRunResponse struct {
	AssetsDeleted        int      `json:"assets_deleted"`
	LineageDeleted       int      `json:"lineage_deleted"`
	DocumentationDeleted int      `json:"documentation_deleted"`
	GlossaryTermsDeleted int      `json:"glossary_terms_deleted"`
	DeletedEntityMRNs    []string `json:"deleted_entity_mrns"`
	// Warnings are what a person should know of it, such as assets kept because people wrote on them.
	Warnings []string `json:"warnings,omitempty"`
} // @name DestroyRunResponse

type CreateStatRequest struct {
	AssetMRN   string  `json:"asset_mrn" validate:"required"`
	MetricName string  `json:"metric_name" validate:"required"`
	Value      float64 `json:"value" validate:"required"`
} // @name CreateStatRequest

type CreateLineageRequest struct {
	Source        string               `json:"source"`
	Target        string               `json:"target"`
	Type          string               `json:"type"`
	JobMRN        string               `json:"job_mrn,omitempty"`
	ColumnLineage []lineage.ColumnEdge `json:"column_lineage,omitempty"`
} // @name CreateLineageRequest

type CreateDocRequest struct {
	AssetMRN string `json:"asset_mrn"`
	Content  string `json:"content"`
	Type     string `json:"type"`
} // @name CreateDocRequest

type LineageResult struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Type   string `json:"type"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
} // @name LineageResult

type DocumentationResult struct {
	AssetMRN string `json:"asset_mrn"`
	Type     string `json:"type"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
} // @name DocumentationResult

type CreateAssetRequest struct {
	Name string `json:"name"`
	// MRN is the plugin's own MRN for the asset. Without it the server builds one from type, provider and name, which cannot tell apart two tables of the same name in different schemas.
	MRN *string `json:"mrn,omitempty"`
	// PreviousMRNs are MRNs earlier versions of the plugin gave the asset.
	PreviousMRNs []string `json:"previous_mrns,omitempty"`
	// AttachOnly adds the asset's details only to an asset the catalog already holds from another source; one it does not hold is reported as skipped and never created.
	AttachOnly bool `json:"attach_only,omitempty"`
	// AnswersTo is what the asset is reached or named by, up to 200. Where exactly one asset answers to what another points at, Marmot links them. Only what whoever started the run sends is kept.
	AnswersTo []pluginsdk.Identifier `json:"answers_to,omitempty"`
	// PointsAt is what the asset names that another asset may answer to, up to 200.
	PointsAt      []pluginsdk.Pointer    `json:"points_at,omitempty"`
	Type          string                 `json:"type"`
	Providers     []string               `json:"providers"`
	Description   *string                `json:"description"`
	Metadata      map[string]interface{} `json:"metadata"`
	Schema        map[string]interface{} `json:"schema"`
	Tags          []string               `json:"tags"`
	Sources       AssetSources           `json:"sources"`
	ExternalLinks []map[string]string    `json:"external_links"`
	// Terms are the names of glossary terms assigned to this asset.
	Terms []string `json:"terms,omitempty"`
} // @name RunCreateAssetRequest

type BatchCreateResponse struct {
	Assets               []BatchAssetResult `json:"assets"`
	StaleEntitiesRemoved []string           `json:"stale_entities_removed,omitempty"`
	// StaleContributionsWithdrawn are assets the run no longer found that another writer still describes, so they were kept.
	StaleContributionsWithdrawn []string `json:"stale_contributions_withdrawn,omitempty"`
	// Warnings are the parts the run could not read and the identity problems it worked around.
	Warnings      []string              `json:"warnings,omitempty"`
	Lineage       []LineageResult       `json:"lineage,omitempty"`
	Documentation []DocumentationResult `json:"documentation,omitempty"`
} // @name BatchCreateResponse

type BatchAssetResult struct {
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Provider string      `json:"provider"`
	MRN      string      `json:"mrn"`
	Asset    interface{} `json:"asset"`
	Status   string      `json:"status"`
	Error    string      `json:"error,omitempty"`
	// MovedFrom is the MRN the asset had before this run gave it a new one.
	MovedFrom string `json:"moved_from,omitempty"`
} // @name BatchAssetResult

type RunEntitiesResponse struct {
	Entities []*runs.RunEntity `json:"entities"`
	Total    int               `json:"total"`
	Limit    int               `json:"limit"`
	Offset   int               `json:"offset"`
} // @name RunEntitiesResponse

// @Summary Start run
// @Description Start a new run for tracking
// @Tags runs
// @Accept json
// @Produce json
// @Param request body StartRunRequest true "Start run request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} plugin.Run
// @Failure 400 {object} common.ErrorResponse "The zone in config has a # in it"
// @ID postRunsStart
// @Router /api/v1/runs/start [post]
// startRun does not wait for Marmot's own plugins to load: a run started here belongs to a client running the plugin itself, such as the CLI, so nothing in it needs a plugin on the server.
func (h *Handler) startRun(w http.ResponseWriter, r *http.Request) {
	var req StartRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	principal, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	// The run belongs to whoever started it, so two people running the same pipeline file keep separate baselines and never delete each other's assets as stale.
	owner := runs.OwnerOf(principal)
	// One person running the same pipeline against two systems, such as the dev.duckdb on two laptops, has a baseline per system: the zone is part of who owns the run.
	if zone, _ := req.Config["zone"].(string); zone != "" {
		// What stands behind the last # of the run's writer key is who it belongs to, so a zone with one could name a schedule there.
		if strings.Contains(zone, "#") {
			common.RespondError(w, http.StatusBadRequest, "A zone cannot contain #. Change zone in the pipeline's config")
			return
		}
		owner += "/" + zone
	}
	run, err := h.runService.StartRunAs(r.Context(), req.PipelineName, req.SourceName, principal.DisplayName(), owner, req.Config)
	if err != nil {
		respondRunError(w, r, "Failed to start run", err)
		return
	}

	if h.scheduleSvc != nil {
		if _, err := h.scheduleSvc.CreateCLIJobRun(r.Context(), req.PipelineName, req.SourceName, run.ID, principal.DisplayName()); err != nil {
			log.Warn().Err(err).Msg("Failed to create job run for CLI ingestion")
		}
	}

	run.KeepsNotRead = true
	common.RespondJSON(w, http.StatusOK, run)
}

// @Summary Complete run
// @Description Complete a run with results. Only whoever started the run can complete it, with any key of the same account.
// @Tags runs
// @Accept json
// @Produce json
// @Param request body CompleteRunRequest true "Complete run request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} map[string]string
// @Failure 400 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse "Somebody else started the run"
// @Failure 404 {object} common.ErrorResponse
// @ID postRunsComplete
// @Router /api/v1/runs/complete [post]
func (h *Handler) completeRun(w http.ResponseWriter, r *http.Request) {
	var req CompleteRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	// Whoever sends this may be on its way out, and only half of the end would leave the run going.
	ctx := context.WithoutCancel(r.Context())
	if req.RunID != "" && h.ownRun(w, r.WithContext(ctx), req.RunID) == nil {
		return
	}
	err := h.runService.CompleteRun(ctx, req.RunID, req.Status, req.Summary, req.Error)
	if err != nil {
		respondRunError(w, r, "Failed to complete run", err)
		return
	}

	if h.scheduleSvc != nil {
		pluginRun, err := h.runService.GetByRunID(ctx, req.RunID)
		if err == nil {
			jobRun, err := h.scheduleSvc.GetJobRunByPluginRunID(ctx, pluginRun.ID)
			if err == nil {
				success := req.Status == plugin.StatusCompleted
				var errMsg *string
				if req.Error != "" {
					errMsg = &req.Error
				}
				ac, au, ad, lc, da := 0, 0, 0, 0, 0
				if req.Summary != nil {
					ac = req.Summary.AssetsCreated
					au = req.Summary.AssetsUpdated
					ad = req.Summary.AssetsDeleted
					lc = req.Summary.LineageCreated
					da = req.Summary.DocumentationAdded
				}
				if req.Status == plugin.StatusCancelled {
					err = h.scheduleSvc.CancelJobRun(ctx, jobRun.ID)
				} else {
					err = h.scheduleSvc.CompleteJobRun(ctx, jobRun.ID, success, errMsg, ac, au, ad, lc, da)
				}
				if err != nil {
					log.Warn().Err(err).Msg("Failed to complete job run for CLI ingestion")
				}
			}
		}
	}

	common.RespondJSON(w, http.StatusOK, map[string]string{"status": "completed"})
}

// @Summary Renew run
// @Description Say that a run is still going. Marmot fails a run that gave such a sign once 15 minutes pass without another, so send one every minute from the start on. Only whoever started the run can, with any key of the same account. A run that never gives one goes on until it is completed. Only a run that sends all it finds should give signs: once it is failed, the next run that gives signs removes what it sent and the next one doesn't.
// @Tags runs
// @Accept json
// @Produce json
// @Param request body RenewRunRequest true "Renew run request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} map[string]string
// @Failure 403 {object} common.ErrorResponse "Somebody else started the run"
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.CodedError "The run has ended. The code is cancelled when somebody cancelled it, silent when Marmot heard nothing more of it, otherwise ended"
// @ID postRunsRenew
// @Router /api/v1/runs/renew [post]
func (h *Handler) renewRun(w http.ResponseWriter, r *http.Request) {
	var req RenewRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !h.startedRun(w, r, req.RunID) {
		return
	}
	if h.scheduleSvc != nil {
		err := h.scheduleSvc.RenewIngest(r.Context(), req.RunID)
		switch {
		case errors.Is(err, runs.ErrJobRunNotFound):
			common.RespondError(w, http.StatusNotFound, "Run not found")
			return
		case errors.Is(err, runs.ErrJobRunNotActive):
			// It may have ended since it was looked at above, and that says why.
			if h.startedRun(w, r, req.RunID) {
				common.RespondCoded(w, http.StatusConflict, "ended", "This run has already ended. Run it again")
			}
			return
		case err != nil:
			respondRunError(w, r, "Failed to renew run", err)
			return
		}
	}
	common.RespondJSON(w, http.StatusOK, map[string]string{"status": string(plugin.StatusRunning)})
}

// @Summary Batch create assets
// @Description Create/update assets within a run. A batch with no assets is accepted: its lineage, documentation and glossary terms are processed as usual, and whatever the source sent in its previous run and no longer sends is removed, except from a container that is sent with nothing in it any more, unless read_in_full is set, and except every asset of a type that the source sent two or more of and now sends none of, which remove_all removes. A batch with no assets removes nothing, unless remove_all is set. Only whoever started the run can send its batches, with any key of the same account, for the pipeline and source it was started for, and only until the run has ended.
// @Tags runs
// @Accept json
// @Produce json
// @Param request body BatchCreateRequest true "Batch create request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} BatchCreateResponse
// @Failure 403 {object} common.ErrorResponse "Somebody else started the run"
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.CodedError "The run has ended. The code is cancelled when somebody cancelled it, silent when Marmot heard nothing more of it, otherwise ended"
// @Failure 503 {object} common.CodedError "The code is wait while what an earlier run did not find is being removed. Nothing was taken in, so send the same batch again after a moment"
// @ID postRunsAssetsBatch
// @Router /api/v1/runs/assets/batch [post]
func (h *Handler) batchCreateAssets(w http.ResponseWriter, r *http.Request) {
	var req BatchCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !h.startedRun(w, r, req.RunID) {
		return
	}
	assets := make([]runs.CreateAssetInput, len(req.Assets))
	for i, asset := range req.Assets {
		assets[i] = runs.CreateAssetInput{
			Name:          asset.Name,
			MRN:           asset.MRN,
			PreviousMRNs:  asset.PreviousMRNs,
			AttachOnly:    asset.AttachOnly,
			AnswersTo:     asset.AnswersTo,
			PointsAt:      asset.PointsAt,
			Type:          asset.Type,
			Providers:     asset.Providers,
			Description:   asset.Description,
			Metadata:      asset.Metadata,
			Schema:        asset.Schema,
			Tags:          asset.Tags,
			Sources:       asset.Sources,
			ExternalLinks: asset.ExternalLinks,
			Terms:         asset.Terms,
		}
	}
	lineageRequests := make([]runs.LineageInput, len(req.Lineage))
	for i, l := range req.Lineage {
		lineageRequests[i] = runs.LineageInput{
			Source:        l.Source,
			Target:        l.Target,
			Type:          l.Type,
			JobMRN:        l.JobMRN,
			ColumnLineage: l.ColumnLineage,
		}
	}
	docRequests := make([]runs.DocumentationInput, len(req.Documentation))
	for i, doc := range req.Documentation {
		docRequests[i] = runs.DocumentationInput{
			AssetMRN: doc.AssetMRN,
			Content:  doc.Content,
			Type:     doc.Type,
		}
	}
	statsRequests := make([]runs.StatisticInput, len(req.Statistics))
	for i, stat := range req.Statistics {
		statsRequests[i] = runs.StatisticInput{
			AssetMRN:   stat.AssetMRN,
			MetricName: stat.MetricName,
			Value:      stat.Value,
		}
	}
	termRequests := make([]runs.GlossaryTermInput, len(req.GlossaryTerms))
	for i, term := range req.GlossaryTerms {
		termRequests[i] = runs.GlossaryTermInput{
			Name:        term.Name,
			Definition:  term.Definition,
			Description: term.Description,
			Parent:      term.Parent,
			Synonyms:    term.Synonyms,
			Tags:        term.Tags,
			Metadata:    term.Metadata,

			RelatedTerms: term.RelatedTerms,
			AssetMRNs:    term.AssetMRNs,
		}
	}
	notRead := make([]runs.NotReadInput, len(req.NotRead))
	for i, part := range req.NotRead {
		notRead[i] = runs.NotReadInput{Under: part.Under, Type: part.Type, Reason: part.Reason}
	}
	// Bindings first, so this batch's own lineage can already resolve host hints to the zones they name.
	if err := h.runService.RecordZoneBindings(r.Context(), req.RunID, req.ZoneBindings); err != nil {
		log.Warn().Err(err).Msg("Failed to record zone bindings")
	}
	ctx := r.Context()
	if req.ReadInFull {
		ctx = runs.ReadInFull(ctx)
	}
	if req.RemoveAll {
		ctx = runs.RemoveAll(ctx)
	}
	if principal, ok := common.PrincipalFromContext(r.Context()); ok {
		ctx = runs.SentBy(ctx, runs.OwnerOf(principal), req.ReachedAt)
	}
	if h.scheduleSvc != nil {
		defer h.scheduleSvc.KeepIngest(r.Context(), req.RunID)()
	}
	if !h.waitedForRemoval(w, r, req.RunID) {
		return
	}
	response, err := h.runService.ProcessEntities(ctx, req.RunID, assets, lineageRequests, docRequests, statsRequests, termRequests, req.PipelineName, req.SourceName, notRead...)
	if err != nil {
		respondRunError(w, r, "Failed to process entities", err)
		return
	}

	// Run history is stored separately from the entities: it is an
	// append-only event stream keyed by asset, not something the run
	// creates, updates or removes.
	if len(req.RunHistory) > 0 {
		runHistory := make([]runs.RunHistoryInput, len(req.RunHistory))
		for i, event := range req.RunHistory {
			runHistory[i] = runs.RunHistoryInput{
				AssetMRN:     event.AssetMRN,
				RunID:        event.RunID,
				JobNamespace: event.JobNamespace,
				JobName:      event.JobName,
				EventType:    event.EventType,
				EventTime:    event.EventTime,
				RunFacets:    event.RunFacets,
				JobFacets:    event.JobFacets,
			}
		}
		if _, err := h.runService.ProcessRunHistory(r.Context(), req.RunID, runHistory); err != nil {
			log.Warn().Err(err).Msg("Failed to process some run history entries")
		}
	}

	common.RespondJSON(w, http.StatusOK, response)
}

// waitForRemovalAtMost is less than the time a client waits for its answer.
var waitForRemovalAtMost = 20 * time.Second

// waitedForRemoval reports whether nothing holds up the run any more, and otherwise answers the request itself. Nothing of the batch was taken in then, so the client can send it again.
func (h *Handler) waitedForRemoval(w http.ResponseWriter, r *http.Request, runID string) bool {
	ctx, cancel := context.WithTimeout(r.Context(), waitForRemovalAtMost)
	defer cancel()
	err := h.runService.WaitForRemoval(ctx, runID)
	switch {
	case err == nil:
		return true
	case errors.Is(err, runs.ErrInvalidStatus):
		// It ended since it was looked at, and that says why.
		if h.startedRun(w, r, runID) {
			respondRunError(w, r, "Failed to process entities", err)
		}
	case ctx.Err() != nil:
		w.Header().Set("Retry-After", "2")
		common.RespondCoded(w, http.StatusServiceUnavailable, "wait", "What an earlier run of this pipeline did not find is being removed. Send the same batch again in a moment")
	default:
		respondRunError(w, r, "Failed to process entities", err)
	}
	return false
}

// startedRun reports whether the caller started the run, in any zone, and it is still going, and answers the request itself when not.
func (h *Handler) startedRun(w http.ResponseWriter, r *http.Request, runID string) bool {
	run := h.ownRun(w, r, runID)
	if run == nil {
		return false
	}
	if run.Status == plugin.StatusCancelled {
		common.RespondCoded(w, http.StatusConflict, "cancelled", "This run was cancelled. Run it again if you still need it")
		return false
	}
	if runs.EndedBySilence(run) {
		common.RespondCoded(w, http.StatusConflict, "silent", "Marmot heard nothing more of this run and ended it. Run it again")
		return false
	}
	if run.Status != plugin.StatusRunning {
		common.RespondCoded(w, http.StatusConflict, "ended", "This run has already ended. Run it again")
		return false
	}
	return true
}

// ownRun returns the run if the caller started it, in any zone, and otherwise answers the request itself and returns nil. What the server does to a run of its own never comes through here.
func (h *Handler) ownRun(w http.ResponseWriter, r *http.Request, runID string) *plugin.Run {
	principal, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return nil
	}
	run, err := h.runService.GetByRunID(r.Context(), runID)
	if err != nil {
		respondRunError(w, r, "Failed to get run", err)
		return nil
	}
	if !runs.Owns(principal, run) {
		common.RespondError(w, http.StatusForbidden, "Only whoever started a run can send what it found, renew it or complete it. Start a run of your own, or use the account that started this one")
		return nil
	}
	return run
}

// @Summary Destroy pipeline
// @Description Delete all resources ever created by a pipeline (across all sources)
// @Tags pipelines
// @Produce json
// @Param pipelineName path string true "Pipeline Name"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} DestroyRunResponse
// @ID deletePipelinesPipelineName
// @Router /api/v1/pipelines/{pipelineName} [delete]
func (h *Handler) destroyPipeline(w http.ResponseWriter, r *http.Request) {
	pipelineName := r.PathValue("pipelineName")

	if pipelineName == "" {
		common.RespondError(w, http.StatusBadRequest, "Pipeline name is required")
		return
	}

	response, err := h.runService.DestroyPipeline(r.Context(), pipelineName)
	if err != nil {
		respondRunError(w, r, "Failed to destroy pipeline", err)
		return
	}

	common.RespondJSON(w, http.StatusOK, response)
}

// @Summary Get run entities
// @Description Get paginated list of entities for a specific run
// @Tags runs
// @Produce json
// @Param id path string true "Run ID"
// @Param entity_type query string false "Filter by entity type (asset, lineage, documentation)"
// @Param status query string false "Filter by status (created, updated, unchanged, kept, deleted, failed)"
// @Param limit query int false "Number of results per page" default(100)
// @Param offset query int false "Number of results to skip" default(0)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} RunEntitiesResponse
// @ID getRunsIDEntities
// @Router /api/v1/runs/{id}/entities [get]
func (h *Handler) getRunEntities(w http.ResponseWriter, r *http.Request) {
	runID, ok := runIDFromPath(w, r)
	if !ok {
		return
	}

	entityType := r.URL.Query().Get("entity_type")
	status := r.URL.Query().Get("status")

	limit := 100
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 1000 {
			limit = parsed
		}
	}

	offset := 0
	if o := r.URL.Query().Get("offset"); o != "" {
		if parsed, err := strconv.Atoi(o); err == nil && parsed >= 0 {
			offset = parsed
		}
	}

	entities, total, err := h.runService.ListRunEntities(r.Context(), runID, entityType, status, limit, offset)
	if err != nil {
		respondRunError(w, r, "Failed to list run entities", err)
		return
	}
	if !common.HasPermission(r.Context(), "ingestion", "manage") {
		if err := h.runService.HideRemoved(r.Context(), entities); err != nil {
			respondRunError(w, r, "Failed to list run entities", err)
			return
		}
	}

	response := RunEntitiesResponse{
		Entities: entities,
		Total:    total,
		Limit:    limit,
		Offset:   offset,
	}

	common.RespondJSON(w, http.StatusOK, response)
}

// maxTimeoutMinutes is a year.
const maxTimeoutMinutes = 365 * 24 * 60

// @Summary Cleanup stale runs
// @Description Mark your own runs as failed if they've been running too long. Runs somebody else or the server started are left alone: an administrator can cancel those one by one.
// @Tags runs
// @Param timeout_minutes query int false "How long a run may take, from 1 minute to a year (525600)" default(60)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} map[string]int
// @Failure 400 {object} common.ErrorResponse
// @ID postRunsCleanup
// @Router /api/v1/runs/cleanup [post]
func (h *Handler) cleanupStaleRuns(w http.ResponseWriter, r *http.Request) {
	principal, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	timeoutMinutes := 60
	if t := r.URL.Query().Get("timeout_minutes"); t != "" {
		parsed, err := strconv.Atoi(t)
		if err != nil || parsed < 1 || parsed > maxTimeoutMinutes {
			common.RespondError(w, http.StatusBadRequest, fmt.Sprintf("timeout_minutes must be a whole number from 1 to %d", maxTimeoutMinutes))
			return
		}
		timeoutMinutes = parsed
	}

	timeout := time.Duration(timeoutMinutes) * time.Minute
	count, err := h.runService.CleanupStaleRuns(r.Context(), runs.OwnerOf(principal), timeout)
	if err != nil {
		respondRunError(w, r, "Failed to clean up stale runs", err)
		return
	}

	common.RespondJSON(w, http.StatusOK, map[string]int{"cleaned_up": count})
}

// @Summary List runs
// @Description Get paginated list of runs with filtering
// @Tags runs
// @Produce json
// @Param pipelines query string false "Comma-separated list of pipeline names"
// @Param statuses query string false "Comma-separated list of statuses"
// @Param limit query int false "Number of results per page" default(50)
// @Param offset query int false "Number of results to skip" default(0)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} object{runs=[]plugin.Run,total=int,limit=int,offset=int,pipelines=[]string}
// @ID getRuns
// @Router /api/v1/runs [get]
func (h *Handler) listRuns(w http.ResponseWriter, r *http.Request) {
	var pipelines []string
	if pipelinesParam := r.URL.Query().Get("pipelines"); pipelinesParam != "" {
		pipelines = strings.Split(pipelinesParam, ",")
		for i := range pipelines {
			pipelines[i] = strings.TrimSpace(pipelines[i])
		}
	}

	var statuses []string
	if statusesParam := r.URL.Query().Get("statuses"); statusesParam != "" {
		validStatuses := map[string]bool{
			"running": true, "completed": true, "failed": true, "cancelled": true,
		}
		rawStatuses := strings.Split(statusesParam, ",")
		for _, status := range rawStatuses {
			status = strings.TrimSpace(status)
			if validStatuses[status] {
				statuses = append(statuses, status)
			}
		}
	}

	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 200 {
			limit = parsed
		}
	}

	offset := 0
	if o := r.URL.Query().Get("offset"); o != "" {
		if parsed, err := strconv.Atoi(o); err == nil && parsed >= 0 {
			offset = parsed
		}
	}

	runList, total, availablePipelines, err := h.runService.ListRunsWithFilters(r.Context(), pipelines, statuses, limit, offset)
	if err != nil {
		respondRunError(w, r, "Failed to list runs", err)
		return
	}
	if !common.CanManageIngestion(r) {
		for _, run := range runList {
			runs.RedactRunForViewer(run)
		}
	}

	response := struct {
		Runs      []*plugin.Run `json:"runs"`
		Total     int           `json:"total"`
		Limit     int           `json:"limit"`
		Offset    int           `json:"offset"`
		Pipelines []string      `json:"pipelines"`
	}{
		Runs:      runList,
		Total:     total,
		Limit:     limit,
		Offset:    offset,
		Pipelines: availablePipelines,
	}

	common.RespondJSON(w, http.StatusOK, response)
}

// @Summary Get run
// @Description Get a specific run by ID
// @Tags runs
// @Produce json
// @Param id path string true "Run ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} plugin.Run
// @ID getRunsID
// @Router /api/v1/runs/{id} [get]
func (h *Handler) getRun(w http.ResponseWriter, r *http.Request) {
	runID, ok := runIDFromPath(w, r)
	if !ok {
		return
	}

	run, err := h.runService.GetRun(r.Context(), runID)
	if err != nil {
		respondRunError(w, r, "Failed to get run", err)
		return
	}
	if !common.CanManageIngestion(r) {
		runs.RedactRunForViewer(run)
	}

	common.RespondJSON(w, http.StatusOK, run)
}

// @Summary Cancel run
// @Description Cancel a run that is still going, with its job run if it has one. You can cancel the runs you started and those a Marmot server does for a pipeline, and an administrator can cancel any, such as one whose client or account is gone. A run a server does stops and writes nothing; one that already began writing to the catalog finishes its write first. A client that is still running learns of it with the next thing it sends.
// @Tags runs
// @Produce json
// @Param id path string true "Run ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse "Somebody else started the run"
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse "The run has ended"
// @Failure 500 {object} common.ErrorResponse
// @ID postRunsIDCancel
// @Router /api/v1/runs/{id}/cancel [post]
func (h *Handler) cancelRun(w http.ResponseWriter, r *http.Request) {
	principal, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	runID, ok := runIDFromPath(w, r)
	if !ok {
		return
	}
	// Only half of the end would leave the run going.
	ctx := context.WithoutCancel(r.Context())
	run, err := h.runService.GetRun(ctx, runID)
	if err != nil {
		respondRunError(w, r, "Failed to get run", err)
		return
	}
	if !runs.MayCancel(principal, run) {
		common.RespondError(w, http.StatusForbidden, runs.CancelRefusal(principal, run))
		return
	}
	err = runs.CancelRun(ctx, h.runService, h.scheduleSvc, run)
	if errors.Is(err, runs.ErrInvalidStatus) {
		var missing *plugin.MissingAssets
		if run.Summary != nil {
			missing = run.Summary.Missing
		}
		common.RespondError(w, http.StatusConflict, runs.AlreadyEnded(missing))
		return
	}
	if err != nil {
		respondRunError(w, r, "Failed to cancel run", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// respondRunError answers an error from the run service: a missing run with 404, a request the service refused with 400 or 409 and its reason, which the service writes itself, and anything else with only what failed and the request id, logging the detail, so database error text never reaches the caller.
func respondRunError(w http.ResponseWriter, r *http.Request, what string, err error) {
	switch {
	case errors.Is(err, runs.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "Run not found")
	case errors.Is(err, runs.ErrConflict):
		common.RespondError(w, http.StatusConflict, what+": the run already exists")
	case errors.Is(err, runs.ErrInvalidInput), errors.Is(err, runs.ErrInvalidStatus):
		common.RespondError(w, http.StatusBadRequest, what+": "+serviceReason(err))
	default:
		log.Error().Err(err).Str("request_id", common.RequestIDFromContext(r.Context())).Str("path", r.URL.Path).Msg(what)
		common.RespondError(w, http.StatusInternalServerError, what)
	}
}

// serviceReason is the part of a refused request's error the service wrote itself, from its sentinel on, leaving out any context wrapped around it.
func serviceReason(err error) string {
	msg := err.Error()
	for _, sentinel := range []error{runs.ErrInvalidInput, runs.ErrInvalidStatus} {
		if i := strings.Index(msg, sentinel.Error()); i >= 0 {
			return msg[i:]
		}
	}
	return "invalid request"
}

// runIDFromPath reads the run id from the path and answers 400 itself when it is missing or not a UUID, so a malformed id never reaches the database and its error text never reaches the caller.
func runIDFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	runID := r.PathValue("id")
	if runID == "" {
		common.RespondError(w, http.StatusBadRequest, "Run ID is required")
		return "", false
	}
	if _, err := uuid.Parse(runID); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid run ID")
		return "", false
	}
	return runID, true
}

// AssetSources is the provenance a run reports for an asset: which source
// wrote it, when, and with what properties.
//
// It decodes two shapes. Current clients send an array of objects. Clients
// built before provenance carried more than a label send an array of bare
// strings, and those are read as a name with no other detail. Rejecting them
// would mean an upgraded server could not accept a batch from a plugin that
// had not been upgraded with it, which is the ordinary state of a deployment
// between releases.
type AssetSources []asset.AssetSource

func (a *AssetSources) UnmarshalJSON(data []byte) error {
	var objects []asset.AssetSource
	if err := json.Unmarshal(data, &objects); err == nil {
		*a = objects
		return nil
	}

	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		return fmt.Errorf("sources must be an array of names or of source objects: %w", err)
	}

	converted := make([]asset.AssetSource, 0, len(names))
	for _, name := range names {
		converted = append(converted, asset.AssetSource{Name: name})
	}
	*a = converted
	return nil
}
