package runs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	validator "github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/safetext"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	StatusCreated   = "created"
	StatusUpdated   = "updated"
	StatusUnchanged = "unchanged"
	StatusDeleted   = "deleted"
	StatusFailed    = "failed"
	// StatusSkipped is an attach-only asset the catalog does not hold, so nothing was written and nothing is checkpointed.
	StatusSkipped = "skipped"
	// StatusWaiting is an edge to an asset the catalog does not hold yet, so nothing was written; the pipeline's next run tries it again.
	StatusWaiting = "waiting"
)

var (
	ErrInvalidInput  = errors.New("invalid input")
	ErrInvalidStatus = errors.New("invalid status transition")
)

type CreateAssetInput struct {
	Name          string                 `json:"name"`
	MRN           *string                `json:"mrn,omitempty"`
	Type          string                 `json:"type"`
	Providers     []string               `json:"providers"`
	Description   *string                `json:"description"`
	Metadata      map[string]interface{} `json:"metadata"`
	Schema        map[string]interface{} `json:"schema"`
	Tags          []string               `json:"tags"`
	Sources       []asset.AssetSource    `json:"sources"`
	ExternalLinks []map[string]string    `json:"external_links"`
	Query         *string                `json:"query,omitempty"`
	QueryLanguage *string                `json:"query_language,omitempty"`
	// Terms are the names of glossary terms this asset was assigned.
	// Empty means the source has nothing to say about terms, which is
	// not the same as saying the asset has none.
	Terms []string `json:"terms,omitempty"`
	// PreviousMRNs are MRNs earlier versions of the plugin gave this asset; an existing asset under one of them moves to the new MRN instead of being replaced.
	PreviousMRNs []string `json:"previous_mrns,omitempty"`
	// AttachOnly adds this contribution only to an asset the catalog already holds from another source; an asset it does not hold is skipped, never created.
	AttachOnly bool `json:"attach_only,omitempty"`
	// AnswersTo and PointsAt are what the asset is reached by and what it names. They are no part of its details, so a change of them alone is no update.
	AnswersTo []pluginsdk.Identifier `json:"-"`
	PointsAt  []pluginsdk.Pointer    `json:"-"`
}

// GlossaryTermInput is one business term a run discovered. Identity is
// Name, so Parent names another term in the same batch or one an earlier
// run already stored.
type GlossaryTermInput struct {
	Name        string                 `json:"name"`
	Definition  string                 `json:"definition"`
	Description string                 `json:"description,omitempty"`
	Parent      string                 `json:"parent,omitempty"`
	Synonyms    []string               `json:"synonyms,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	// RelatedTerms names terms that sit beside this one; each is linked both ways when the glossary holds it.
	RelatedTerms []string `json:"related_terms,omitempty"`
	// AssetMRNs are assets the term describes. Each one the catalog holds is linked to the term; a missing one is skipped, never created.
	AssetMRNs []string `json:"asset_mrns,omitempty"`
}

// GlossaryResult reports what a run did to the glossary.
type GlossaryResult struct {
	TermsCreated   int `json:"terms_created"`
	TermsUpdated   int `json:"terms_updated"`
	TermsUnchanged int `json:"terms_unchanged"`
	AssetsLinked   int `json:"assets_linked"`
	TermsFailed    int `json:"terms_failed"`
	// TermsRemoved are terms this pipeline sent before, no longer sends and nobody else describes, so they were deleted.
	TermsRemoved int `json:"terms_removed"`
	// Failed are the terms the run could not create, such as those past the limit, each with the reason.
	Failed []GlossaryTermFailure `json:"failed,omitempty"`
}

// GlossaryTermFailure is a term a run could not create and why.
type GlossaryTermFailure struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

type ProcessAssetsResponse struct {
	Assets               []AssetResult         `json:"assets"`
	Lineage              []LineageResult       `json:"lineage"`
	Documentation        []DocumentationResult `json:"documentation"`
	StaleEntitiesRemoved []string              `json:"stale_entities_removed,omitempty"`
	// StaleContributionsWithdrawn are assets this run no longer found but another writer still describes, so they were kept.
	StaleContributionsWithdrawn []string        `json:"stale_contributions_withdrawn,omitempty"`
	Glossary                    *GlossaryResult `json:"glossary,omitempty"`
	// Warnings are what a person should know of a run that went through: the parts it could not read, and identity problems it worked around, such as an old asset several new ones could be.
	Warnings []string `json:"warnings,omitempty"`
	// LineageDeleted and DocumentationDeleted count the edges and documents this run removed because it no longer sent them; each is also a deleted run entity.
	LineageDeleted       int `json:"-"`
	DocumentationDeleted int `json:"-"`
}

type AssetResult struct {
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Provider string      `json:"provider"`
	MRN      string      `json:"mrn"`
	Asset    interface{} `json:"asset"`
	Status   string      `json:"status"`
	Error    string      `json:"error,omitempty"`
	// MovedFrom is the MRN the asset had before this run gave it a new one.
	MovedFrom string `json:"moved_from,omitempty"`
}

// isClosed reports whether the run named the asset only for the pipeline to let go of it. One with a name brought details for an asset no other source has.
func (r *AssetResult) isClosed() bool { return r.Status == StatusSkipped && r.Name == "" }

type LineageResult struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Type   string `json:"type"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type DocumentationResult struct {
	AssetMRN string `json:"asset_mrn"`
	Type     string `json:"type"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

type LineageInput struct {
	Source        string               `json:"source"`
	Target        string               `json:"target"`
	Type          string               `json:"type"`
	JobMRN        string               `json:"job_mrn,omitempty"`
	ColumnLineage []lineage.ColumnEdge `json:"column_lineage,omitempty"`
}

type DocumentationInput struct {
	AssetMRN string `json:"asset_mrn"`
	Content  string `json:"content"`
	Type     string `json:"type"`
}

type StatisticInput struct {
	AssetMRN   string  `json:"asset_mrn"`
	MetricName string  `json:"metric_name"`
	Value      float64 `json:"value"`
}

type RunHistoryInput struct {
	AssetMRN     string                 `json:"asset_mrn"`
	RunID        string                 `json:"run_id"`
	JobNamespace string                 `json:"job_namespace"`
	JobName      string                 `json:"job_name"`
	EventType    string                 `json:"event_type"`
	EventTime    time.Time              `json:"event_time"`
	RunFacets    map[string]interface{} `json:"run_facets,omitempty"`
	JobFacets    map[string]interface{} `json:"job_facets,omitempty"`
}

type DestroyRunResponse struct {
	AssetsDeleted        int      `json:"assets_deleted"`
	LineageDeleted       int      `json:"lineage_deleted"`
	DocumentationDeleted int      `json:"documentation_deleted"`
	GlossaryTermsDeleted int      `json:"glossary_terms_deleted"`
	DeletedEntityMRNs    []string `json:"deleted_entity_mrns"`
	// Warnings are what a person should know of it, such as assets kept because people wrote on them.
	Warnings []string `json:"warnings,omitempty"`
}

type Service interface {
	StartRun(ctx context.Context, pipelineName, sourceName, createdBy string, config plugin.RawPluginConfig) (*plugin.Run, error)
	// StartRunAs starts a run that belongs to owner: "schedule:<id>" for a scheduled run, "<principal type>:<id>" for a CLI or API run.
	StartRunAs(ctx context.Context, pipelineName, sourceName, createdBy, owner string, config plugin.RawPluginConfig) (*plugin.Run, error)
	RecordZoneBindings(ctx context.Context, runID string, bindings []asset.ZoneBinding) error
	CompleteRun(ctx context.Context, runID string, status plugin.RunStatus, summary *plugin.RunSummary, errorMessage string) error
	ProcessAssets(ctx context.Context, runID string, assets []CreateAssetInput, pipelineName, sourceName string) (*ProcessAssetsResponse, error)
	// ProcessEntities writes what a run sent and removes what its pipeline's last run sent and this one did not, except from the parts in notRead.
	ProcessEntities(ctx context.Context, runID string, assets []CreateAssetInput, lineage []LineageInput, docs []DocumentationInput, stats []StatisticInput, terms []GlossaryTermInput, pipelineName, sourceName string, notRead ...NotReadInput) (*ProcessAssetsResponse, error)
	ProcessRunHistory(ctx context.Context, runID string, runHistory []RunHistoryInput) (int, error)
	AddCheckpoint(ctx context.Context, runID, entityType, entityMRN, operation string, sourceFields []string) error
	GetLastRunCheckpoints(ctx context.Context, pipelineName, sourceName string) (map[string]*plugin.RunCheckpoint, error)
	GetStaleEntities(ctx context.Context, lastCheckpoints map[string]*plugin.RunCheckpoint, currentEntityMRNs []string) []string
	DestroyPipeline(ctx context.Context, pipelineName string) (*DestroyRunResponse, error)
	CleanupStaleRuns(ctx context.Context, owner string, timeout time.Duration) (int, error)
	ListRuns(ctx context.Context, pipelineName string, limit, offset int) ([]*plugin.Run, int, error)
	ListRunsWithFilters(ctx context.Context, pipelines, statuses []string, limit, offset int) ([]*plugin.Run, int, []string, error)
	GetRun(ctx context.Context, id string) (*plugin.Run, error)
	GetByRunID(ctx context.Context, runID string) (*plugin.Run, error)
	HideRemoved(ctx context.Context, entities []*RunEntity) error
	ListRunEntities(ctx context.Context, runID, entityType, status string, limit, offset int) ([]*RunEntity, int, error)
	// RemoveMissing removes the assets a run kept because it found none of their type, on the word of the person named. It takes the run's ID, not its run ID.
	// WaitForRemoval holds up a run while a person has removed what an earlier one of the same pipeline did not find. It returns ErrInvalidStatus once the run itself has ended, and the error of ctx when that ends first.
	WaitForRemoval(ctx context.Context, runID string) error
	RemoveMissing(ctx context.Context, id, by string) (*RemoveMissingResponse, error)
	SetCompletionObserver(observer RunCompletionObserver)
	// SetFinishObserver registers what hears of every run that ends. Call it before any run can.
	SetFinishObserver(observer FinishObserver)
	// SetCommunityApprovals sets where the approvals of community plugins are read from; without it every community plugin's run is refused.
	SetCommunityApprovals(approvals CommunityApprovals)
	// SetIdentifiers sets where what assets answer to and point at is kept; without it runs drop that.
	SetIdentifiers(identifiers Identifiers)
}

// RunCompletionObserver is notified when runs complete.
type RunCompletionObserver interface {
	OnRunCompleted(ctx context.Context, run *plugin.Run)
}

// FinishObserver hears of every pipeline run that ends once that is saved, also of one that is failed because it stopped reporting and of one that failed before it could start (see ScheduleService.SetFinishObserver). It is called by whoever ends the run, so it must return at once.
type FinishObserver interface {
	IngestionFinished(ctx context.Context, run *plugin.Run)
}

// GlossarySyncer upserts the terms a run discovered and reports where
// they landed. It is the glossary service narrowed to what a run needs.
type GlossarySyncer interface {
	SyncTerms(ctx context.Context, source string, inputs []glossary.TermInput) (*glossary.SyncResult, error)
	SyncOwnedTerms(ctx context.Context, source string, inputs []glossary.TermInput) (*glossary.SyncResult, error)
	RecordWriter(ctx context.Context, writer string, termIDs []string) error
	TermsByWriter(ctx context.Context, writer string) (map[string][]string, error)
	Withdraw(ctx context.Context, termID, writer string) (bool, error)
}

// DocumentationStore keeps the documents runs send, one per asset and source. It is the asset documentation service narrowed to what a run needs.
type DocumentationStore interface {
	Upsert(ctx context.Context, mrn, source, content string, open bool) error
	Confirm(ctx context.Context, mrn, source, content string, open bool) error
	Close(ctx context.Context, mrn, source string) error
	Delete(ctx context.Context, mrn, source string) (bool, error)
}

type service struct {
	repo               Repository
	assetService       asset.Service
	lineageService     lineage.Service
	glossaryService    GlossarySyncer
	docStore           DocumentationStore
	metricsRecorder    metrics.Recorder
	validator          *validator.Validate
	completionObserver RunCompletionObserver
	finishObserver     FinishObserver
	communityApprovals CommunityApprovals
	identifiers        Identifiers
}

func NewService(repo Repository, assetService asset.Service, lineageService lineage.Service, glossaryService GlossarySyncer, docStore DocumentationStore, metricsRecorder metrics.Recorder) Service {
	return &service{
		repo:            repo,
		assetService:    assetService,
		lineageService:  lineageService,
		glossaryService: glossaryService,
		docStore:        docStore,
		metricsRecorder: metricsRecorder,
		validator:       validator.New(),
	}
}

func (s *service) SetCompletionObserver(observer RunCompletionObserver) {
	s.completionObserver = observer
}

func (s *service) SetFinishObserver(observer FinishObserver) {
	s.finishObserver = observer
}

func (s *service) ListRunsWithFilters(ctx context.Context, pipelines, statuses []string, limit, offset int) ([]*plugin.Run, int, []string, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	if offset < 0 {
		offset = 0
	}

	return s.repo.ListWithFilters(ctx, pipelines, statuses, limit, offset)
}

func (s *service) StartRun(ctx context.Context, pipelineName, sourceName, createdBy string, config plugin.RawPluginConfig) (*plugin.Run, error) {
	return s.StartRunAs(ctx, pipelineName, sourceName, createdBy, "", config)
}

// maskedConfig is the config a run is stored and shown with. For a plugin that is not loaded there is no telling which of its settings are secret, so only the ones every plugin shares are left, the filter among them, which says what the run left out itself, and the fingerprint of the others.
func maskedConfig(sourceName string, config plugin.RawPluginConfig) plugin.RawPluginConfig {
	if masked := plugin.MaskConfigForPlugin(sourceName, config); masked != nil {
		return masked
	}
	shared := plugin.SharedConfigFields(config)
	// The fingerprint is a hash, so anything else sent in its place is not stored.
	if sum, _ := config[plugin.SettingsFingerprint].(string); fingerprint.MatchString(sum) {
		shared[plugin.SettingsFingerprint] = sum
	}
	if len(shared) > 0 {
		return shared
	}
	return nil
}

var fingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *service) StartRunAs(ctx context.Context, pipelineName, sourceName, createdBy, owner string, config plugin.RawPluginConfig) (*plugin.Run, error) {
	if pipelineName == "" || sourceName == "" || createdBy == "" {
		return nil, fmt.Errorf("%w: pipeline_name, source_name, and created_by are required", ErrInvalidInput)
	}

	runID := uuid.New().String()
	now := time.Now()

	run := &plugin.Run{
		ID:           uuid.New().String(),
		PipelineName: pipelineName,
		SourceName:   sourceName,
		RunID:        runID,
		Status:       plugin.StatusRunning,
		StartedAt:    now,
		Config:       maskedConfig(sourceName, config),
		CreatedBy:    createdBy,
		Owner:        owner,
	}

	if err := s.repo.Create(ctx, run); err != nil {
		return nil, fmt.Errorf("creating run: %w", err)
	}

	return run, nil
}

func (s *service) CompleteRun(ctx context.Context, runID string, status plugin.RunStatus, summary *plugin.RunSummary, errorMessage string) error {
	if runID == "" {
		return fmt.Errorf("%w: run_id is required", ErrInvalidInput)
	}

	if status != plugin.StatusCompleted && status != plugin.StatusFailed && status != plugin.StatusCancelled {
		return fmt.Errorf("%w: invalid completion status %s", ErrInvalidStatus, status)
	}

	run, err := s.repo.GetByRunID(ctx, runID)
	if err != nil {
		return fmt.Errorf("getting run: %w", err)
	}

	if run.Status != plugin.StatusRunning {
		return fmt.Errorf("%w: cannot complete run with status %s", ErrInvalidStatus, run.Status)
	}

	now := time.Now()
	run.Status = status
	run.CompletedAt = &now
	var noted *plugin.MissingAssets
	if run.Summary != nil {
		noted = run.Summary.Missing
	}
	run.Summary = summary
	run.ErrorMessage = errorMessage
	if err := s.noteMissing(ctx, run, noted); err != nil {
		log.Error().Err(err).Str("run_id", runID).Msg("Failed to count what a run kept, so it can't be removed from the run")
	}

	if err := s.repo.Update(ctx, run); err != nil {
		return fmt.Errorf("updating run: %w", err)
	}

	if s.completionObserver != nil {
		s.completionObserver.OnRunCompleted(ctx, run)
	}
	if s.finishObserver != nil {
		s.finishObserver.IngestionFinished(ctx, run)
	}

	return nil
}

func (s *service) ProcessEntities(ctx context.Context, runID string, assets []CreateAssetInput, lineage []LineageInput, docs []DocumentationInput, stats []StatisticInput, terms []GlossaryTermInput, pipelineName, sourceName string, notRead ...NotReadInput) (*ProcessAssetsResponse, error) {
	if err := s.WaitForRemoval(ctx, runID); err != nil {
		return nil, err
	}
	run, err := s.repo.GetByRunID(ctx, runID)
	if err != nil {
		return nil, fmt.Errorf("getting run: %w", err)
	}
	if run.Status != plugin.StatusRunning {
		// Another may have run since, and what this one read earlier would undo what that one found.
		return nil, fmt.Errorf("%w: this run has already ended. Run it again", ErrInvalidStatus)
	}
	if run.PipelineName != pipelineName || run.SourceName != sourceName {
		// Who sends an asset decides whether it gets back what people wrote on it.
		if !plugin.IsCommunityID(run.SourceName) && !plugin.IsCommunityID(sourceName) {
			return nil, fmt.Errorf("%w: the run was started for pipeline %s and plugin %s, not pipeline %s and plugin %s", ErrInvalidInput, run.PipelineName, run.SourceName, pipelineName, sourceName)
		}
	}
	community, err := s.communityPolicy(ctx, run, pipelineName, sourceName)
	if err != nil {
		return nil, err
	}
	if community != nil {
		for _, section := range []struct {
			capability pluginsdk.Capability
			count      int
		}{
			{pluginsdk.CapabilityDocumentation, len(docs)},
			{pluginsdk.CapabilityStatistics, len(stats)},
			{pluginsdk.CapabilityGlossary, len(terms)},
		} {
			if err := community.requireCapability(section.capability, section.count); err != nil {
				return nil, err
			}
		}
		cleanCommunityInputs(assets, lineage, docs, stats, terms)
	}
	stats, open := openTexts(stats)

	notRead, err = checkNotRead(notRead, len(assets)+len(lineage)+len(docs)+len(terms))
	if err != nil {
		return nil, err
	}

	// This error must not be dropped. An empty checkpoint map reads as
	// "this pipeline has never created anything", which switches off
	// stale-entity removal, so a transient database error that came back
	// as an empty map would quietly re-create the whole catalog alongside
	// the rows already in it.
	lastCheckpoints, baselineOwner, err := s.repo.GetLastRunCheckpoints(ctx, pipelineName, sourceName, run.Owner, run.ID)
	if err != nil {
		return nil, fmt.Errorf("getting last run checkpoints: %w", err)
	}
	writer := WriterKey(pipelineName, sourceName, run.Owner)
	role := writerRole(sourceName)
	// The first run of an owner takes over an earlier baseline: the same person's runs before they set a zone, or the runs from before runs had owners. That baseline may hold what someone else's run found, so this run adopts it without treating anything in it as stale.
	inheritedBaseline := baselineOwner != run.Owner && len(lastCheckpoints) > 0
	legacyWriter := WriterKey(pipelineName, sourceName, baselineOwner)

	response := &ProcessAssetsResponse{
		Assets:        make([]AssetResult, 0, len(assets)),
		Lineage:       make([]LineageResult, 0, len(lineage)),
		Documentation: make([]DocumentationResult, 0, len(docs)),
	}

	// The glossary is synced before the assets so that an asset can be
	// linked to its terms the moment it is written.
	// Written and recorded as this writer's together, so that the next run withdraws them should this one be cut short.
	termIDsByName, sentTermIDs, glossarySynced := s.syncGlossary(context.WithoutCancel(ctx), sourceName, terms, response, community != nil)
	if glossarySynced {
		if err := s.glossaryService.RecordWriter(context.WithoutCancel(ctx), writer, sentTermIDs); err != nil {
			// Without the record of what this run sent, withdrawing would remove terms it still sends.
			log.Error().Err(err).Str("writer", writer).Msg("Failed to record the run's glossary terms")
			glossarySynced = false
		}
	}

	var claimable func(*asset.Asset) bool
	if community != nil {
		claimable = func(a *asset.Asset) bool { return s.claimable(ctx, community, a) }
	}
	identities, unresolved, err := s.resolveAssetIdentities(ctx, assets, response, claimable, writer, legacyWriter)
	if err != nil {
		return nil, err
	}

	var mayTake func(asset.Removed) bool
	if community != nil {
		mayTake = func(r asset.Removed) bool { return r.Writer == writer || r.Writer == legacyWriter }
	}
	// Those that are the same source as this run to what people wrote.
	same := []string{writer, legacyWriter}
	if id, scheduled := strings.CutPrefix(run.Owner, "schedule:"); scheduled {
		same = append(same, asset.AsSchedule(writer, id)...)
	}
	s.findPutAway(ctx, assets, identities, same...)
	s.findRemoved(ctx, assets, identities, mayTake)

	// Checkpoints name assets by the MRN they had when written, which may be a legacy MRN or one the asset has since moved from, so they are compared by the asset's MRN today.
	assetCheckpoints, err := s.currentAssetCheckpoints(ctx, lastCheckpoints)
	if err != nil {
		return nil, err
	}

	unreadSQL, err := s.sqlNotRead(ctx, assets, identities, lineage)
	if err != nil {
		return nil, err
	}
	known := make([]string, 0, len(assets))
	for _, id := range identities {
		if id.existing != nil {
			known = append(known, id.existing.ID)
		}
	}
	onRecord, err := s.assetService.SQLOnRecord(ctx, known, writer)
	if err != nil {
		return nil, err
	}

	currentMRNs := make([]string, 0, len(assets))
	said, together := make([]assetlinks.Said, 0, len(assets)), saidTogether(assets, identities)
	silent := map[string]string{}
	found := make([]string, 0, len(assets))
	marked := 0
	// arrived are those that got their MRN in this run.
	var arrived []string
	for i, ast := range assets {
		// Each one is written with its checkpoint or not at all, so that the next run knows of everything a run that was cut short wrote.
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("writing to the catalog was cut short: %w", err)
		}
		ctx := context.WithoutCancel(ctx)
		id := identities[i]
		assetMRN := id.mrn
		if id.movedFrom != "" && id.existing != nil {
			arrived = append(arrived, id.existing.ID)
		}
		assetHash := s.hashAsset(ast)
		inBaseline := false
		assetError := id.err
		status, newDays := StatusCreated, false
		existingAsset := id.existing

		if assetError != "" {
			status = StatusFailed
		} else if checkpoint, exists := assetCheckpoints[assetMRN]; exists && checkpoint.Operation != StatusDeleted && existingAsset != nil {
			inBaseline = true
			status = StatusUpdated
			if len(checkpoint.SourceFields) > 0 {
				before, _, _ := strings.Cut(checkpoint.SourceFields[0], daysAfter)
				now, _, _ := strings.Cut(assetHash, daysAfter)
				if before == now {
					status, newDays = StatusUnchanged, checkpoint.SourceFields[0] != assetHash
				}
			}
		} else if existingAsset != nil {
			status = StatusUpdated
		}

		// refused is set for an asset a community plugin may not write, unlike one that could not be written.
		refused := false
		if community != nil && existingAsset != nil && assetError == "" {
			if refusal := s.communityRefusal(ctx, community, existingAsset.ID); refusal != "" {
				assetError, status, refused = refusal, StatusFailed, true
			}
		}

		if ast.AttachOnly && ast.Name == "" && status != StatusFailed {
			// Named by its MRN alone it is closed, so this pipeline lets go of it whoever else has it.
			status = StatusSkipped
		} else if ast.AttachOnly && status != StatusFailed {
			held, err := s.heldElsewhere(ctx, existingAsset, writer, legacyWriter)
			switch {
			case err != nil:
				log.Error().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to check whether another source holds an attach-only asset")
				assetError, status = "failed to check whether the catalog holds the asset", StatusFailed
			case !held:
				status = StatusSkipped
			}
		}

		// The asset's own id, needed to attach glossary terms. Each
		// branch below already knows it, so nothing is looked up twice.
		assetID := ""
		if existingAsset != nil {
			assetID = existingAsset.ID
		}
		fields := contributionFields(ast)
		if inheritedBaseline {
			fields.Replaces = legacyWriter
		} else if owner := heldFor(assetCheckpoints[assetMRN]); owner != "" {
			fields.Replaces = WriterKey(pipelineName, sourceName, owner)
		}
		sql, err := s.placeSQL(ctx, sqlOfRun{
			asset: existingAsset, writer: writer, fields: &fields, status: &status,
			unread: unreadSQL[i], inBaseline: inBaseline, noted: notedSQL(assetCheckpoints[assetMRN]), onRecord: onRecord,
		})
		if err != nil {
			log.Error().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to store the asset's SQL")
			assetError, status = "failed to store the asset's SQL", StatusFailed
		}

		// recorded is false when what the run says of the asset could not be put on record. The earlier owner then keeps it, or nobody would.
		recorded := true
		switch status {
		case StatusUnchanged:
			// Nothing new to say, but a writer that has never contributed to this asset, such as an owner inheriting the baseline from before owners existed, still has to be recorded as one.
			touched, err := s.assetService.TouchContribution(ctx, assetID, writer)
			if err == nil && (!touched || newDays || asset.SaysMore(existingAsset, role, fields) || s.sentenceLeft(ctx, existingAsset, fields)) {
				fields.SaidBefore = true
				assetID, err = s.contribute(ctx, community, assetID, assetMRN, writer, role, fields)
			}
			if err != nil {
				recorded, _ = s.assetService.TouchContribution(ctx, assetID, writer)
				log.Warn().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to record the run's contribution")
			}
		case StatusCreated:
			createInput := asset.CreateInput{
				Name:          &ast.Name,
				MRN:           &assetMRN,
				Type:          ast.Type,
				Providers:     ast.Providers,
				Description:   ast.Description,
				Metadata:      ast.Metadata,
				Schema:        convertSchemaToStringMap(ast.Schema),
				Tags:          ast.Tags,
				ExternalLinks: convertToAssetExternalLinks(ast.ExternalLinks),
				Query:         ast.Query,
				QueryLanguage: ast.QueryLanguage,
				Sources:       ast.Sources,
				CreatedBy:     run.CreatedBy,
				Writer:        writer,
				Role:          role,
				Was:           id.was,
				PreviousMRNs:  ast.PreviousMRNs,
			}
			created, err := s.assetService.Create(ctx, createInput)
			if created != nil {
				assetID = created.ID
			}

			if err == nil {
				arrived = append(arrived, assetID)
			}
			if err == nil && id.was != nil && id.was.Marks {
				marked++
			}

			// The asset can already exist even though this pipeline has
			// never seen it: another source discovered the same thing
			// first. That is how a catalog imported from elsewhere hands
			// over to the native plugin for the same technology, so the
			// second source adds its contribution rather than failing.
			var exists *asset.ExistsError
			if errors.As(err, &exists) && exists.Asset != nil {
				existingAsset = exists.Asset
				assetID = existingAsset.ID
				status = StatusUpdated
				err = nil
				if community != nil {
					if refusal := s.communityRefusal(ctx, community, assetID); refusal != "" {
						err, refused = errors.New(refusal), true
					}
				}
			}

			if err != nil {
				log.Error().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to create asset")
				assetError = err.Error()
				status = StatusFailed
			}
		}

		if status == StatusUpdated {
			if assetID, err = s.contribute(ctx, community, assetID, assetMRN, writer, role, fields); err != nil {
				log.Error().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to update asset")
				assetError = err.Error()
				status = StatusFailed
			} else if len(ast.Sources) > 0 {
				if _, err := s.assetService.Update(ctx, assetID, asset.UpdateInput{Sources: ast.Sources, SkipNotification: true}); err != nil {
					log.Warn().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to record the asset's sources")
				}
			}
		}

		// A run that could not read the SQL has not stored it, so the first that reads it is still the first.
		sqlNoted := !unreadSQL[i] || notedSQL(assetCheckpoints[assetMRN])
		if sql != nil && status != StatusFailed {
			if stored, err := s.assetService.StoreSQL(ctx, assetID, writer, sql.query, sql.language); err != nil || !stored {
				log.Error().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to store the asset's SQL")
				// The next run tries again, as quietly.
				sqlNoted = false
			}
		}

		// An asset is no longer an earlier owner's when that owner can't come back, as the runs from before runs had owners, or when it is in this owner's zone and this is the owner's first run or the first that reads it. Otherwise the same person's other runs may read another system that shares it, so theirs stays with them.
		earlierWriter := ""
		if inheritedBaseline && baselineOwner == "" {
			earlierWriter = legacyWriter
		} else if person, zone, zoned := strings.Cut(run.Owner, "/"); zoned && isInZone(assetMRN, zone) && (inheritedBaseline || heldFor(assetCheckpoints[assetMRN]) != "") {
			earlierWriter = WriterKey(pipelineName, sourceName, person)
		}
		if status != StatusFailed && status != StatusSkipped && recorded && earlierWriter != "" && assetID != "" {
			if _, err := s.assetService.Withdraw(ctx, assetID, earlierWriter); err != nil {
				log.Warn().Err(err).Str("asset_mrn", assetMRN).Msg("Failed to hand over the earlier owner's contribution")
			}
		}

		if status != StatusFailed && status != StatusSkipped && len(ast.Terms) > 0 && assetID != "" {
			if s.linkTerms(ctx, assetID, ast.Terms, termIDsByName, sourceName) && response.Glossary != nil {
				response.Glossary.AssetsLinked++
			}
		}

		result := AssetResult{
			Name:      ast.Name,
			Type:      ast.Type,
			Provider:  firstProvider(ast.Providers),
			MRN:       assetMRN,
			Status:    status,
			Asset:     ast,
			Error:     assetError,
			MovedFrom: id.movedFrom,
		}
		response.Assets = append(response.Assets, result)

		if assetMRN == "" {
			continue
		}
		// One that is already in the catalog and could not be updated was found all the same, so it stays and the next run tries again.
		if cp := assetCheckpoints[assetMRN]; status == StatusFailed && !refused && cp != nil && cp.Operation != StatusDeleted {
			unresolved[assetMRN] = true
		}
		// A skipped asset is left out of the current set, so a contribution an earlier run attached is withdrawn like any other the run stopped sending.
		if status != StatusFailed && status != StatusSkipped {
			currentMRNs = append(currentMRNs, assetMRN)
			found = append(found, assetID)
			says := together[assetMRN]
			says.AssetID = assetID
			said = append(said, says)
			if len(says.AnswersTo)+len(says.PointsAt) == 0 {
				silent[assetMRN] = assetID
			}
		}

		// How much is closed is not the run's to show. What the pipeline had of it shows as removed.
		if result.isClosed() {
			continue
		}

		entity := &RunEntity{
			ID:         uuid.New().String(),
			RunID:      runID,
			EntityType: "asset",
			EntityMRN:  assetMRN,
			EntityName: ast.Name,
			Status:     result.Status,
			CreatedAt:  time.Now(),
		}
		if err := s.repo.AddRunEntity(ctx, run.ID, entity); err != nil {
			log.Error().Err(err).Str("run_id", runID).Str("entity_mrn", assetMRN).Msg("Failed to add run entity")
		}

		if status != StatusFailed && status != StatusSkipped {
			if err := s.addCheckpoint(ctx, run, "asset", assetMRN, result.Status, sourceFieldsOf(assetHash, sqlNoted)); err != nil {
				log.Error().Err(err).Str("run_id", runID).Str("entity_mrn", assetMRN).Msg("Failed to add checkpoint")
			}
		}
	}

	// Every asset the run found is asked for, so that what an earlier run could not give back is given now.
	s.assetService.GiveBack(ctx, found, same...)
	response.Warnings = append(response.Warnings, awayWarnings(0, 0, marked)...)
	if tagged, err := s.assetService.ProtectedByEarlier(ctx, arrived...); err != nil {
		log.Warn().Err(err).Str("run_id", runID).Msg("Failed to tell which assets were tagged as sensitive")
	} else if len(tagged) > 0 {
		response.Warnings = append(response.Warnings, fmt.Sprintf("Marmot put the tag `sensitive` on %s because of what somebody wrote on the earlier item. To keep it off, take the tag off on the asset's page", countItems(len(tagged))))
	}

	keepFrom, keepAssetsFrom := lastCheckpoints, assetCheckpoints
	if inheritedBaseline && !mayTakeOver(baselineOwner) {
		keepFrom, keepAssetsFrom = nil, nil
	}
	// The baseline is the same person's from before this zone.
	otherSystem := inheritedBaseline && baselineOwner != ""
	kept, err := s.planKept(ctx, run, notRead, keepFrom, keepAssetsFrom, lineage, otherSystem, response)
	if err != nil {
		return nil, err
	}
	emptied := false
	if keepFrom != nil {
		if kept, emptied, err = s.keepEmptied(ctx, run, writer, kept, keepFrom, keepAssetsFrom, lineage, len(lineage)+len(docs)+len(terms) == 0, otherSystem, response); err != nil {
			return nil, err
		}
	}
	if err := s.recordKept(ctx, run, kept); err != nil {
		return nil, err
	}
	if inheritedBaseline {
		s.takeOver(ctx, run, kept, assetCheckpoints, baselineOwner)
	} else {
		if kept != nil {
			maps.Copy(unresolved, kept.assets)
		}
		away, stuck := s.removeStale(ctx, run, runID, writer, assetCheckpoints, currentMRNs, unresolved, response)
		response.Warnings = append(response.Warnings, awayWarnings(away, stuck, 0)...)
	}
	if glossarySynced {
		s.trackTermWriters(ctx, writer, WriterKey(pipelineName, sourceName, ""), inheritedBaseline, len(notRead) > 0 || emptied, sentTermIDs, response)
	}

	owned := map[string]bool{}
	s.linkTermAssets(ctx, terms, termIDsByName, sourceName, community, owned, response)

	// current holds the checkpoint keys of the edges and documents this run sent.
	current := make(map[string]bool, len(lineage)+len(docs))
	links := &linkWriter{run: run, runID: runID, pipeline: pipelineName, community: community, owned: owned, before: lastCheckpoints, current: current, assets: response.Assets, full: new([]*link)}
	for some := range slices.Chunk(lineage, linksAtOnce) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("writing to the catalog was cut short: %w", err)
		}
		links.at = len(response.Lineage)
		results, err := s.writeLinks(ctx, links, some)
		if err != nil {
			return nil, err
		}
		response.Lineage = append(response.Lineage, results...)
	}

	for _, doc := range docs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("writing to the catalog was cut short: %w", err)
		}
		ctx := context.WithoutCancel(ctx)
		docAsset := doc.AssetMRN
		if resolved, err := s.assetService.ResolveMRN(ctx, doc.AssetMRN); err == nil && resolved != "" {
			docAsset = resolved
		}
		docKey := documentationCheckpointKey(doc.Type, docAsset)
		current[docKey] = true
		if community != nil && !s.ownsMRN(ctx, community, owned, docAsset) {
			response.Documentation = append(response.Documentation, DocumentationResult{AssetMRN: docAsset, Type: doc.Type, Status: StatusFailed,
				Error: fmt.Sprintf("community plugin %s may only document assets its own pipeline describes", community.source)})
			continue
		}
		docHash := hashDocumentation(doc)

		status := StatusCreated
		if checkpoint, exists := lastCheckpoints[docKey]; exists && checkpoint.Operation != StatusDeleted {
			status = StatusUpdated
			if checkpoint.Operation != StatusFailed && len(checkpoint.SourceFields) > 0 && checkpoint.SourceFields[0] == docHash {
				status = StatusUnchanged
			}
		}

		result := DocumentationResult{
			AssetMRN: docAsset,
			Type:     doc.Type,
			Status:   status,
		}
		if err := s.storeDocumentation(ctx, docAsset, documentationSource(pipelineName, sourceName, doc.Type), doc.Content, status, open[doc.AssetMRN]); err != nil {
			log.Error().Err(err).Str("run_id", runID).Str("entity_mrn", docKey).Msg("Failed to store documentation")
			result.Status = StatusFailed
			result.Error = "failed to store documentation"
		}
		response.Documentation = append(response.Documentation, result)

		entity := &RunEntity{
			ID:         uuid.New().String(),
			RunID:      runID,
			EntityType: "documentation",
			EntityMRN:  docKey,
			EntityName: fmt.Sprintf("%s (%s)", docAsset, doc.Type),
			Status:     result.Status,
			CreatedAt:  time.Now(),
		}
		if err := s.repo.AddRunEntity(ctx, run.ID, entity); err != nil {
			log.Error().Err(err).Str("run_id", runID).Str("entity_mrn", docKey).Msg("Failed to add documentation run entity")
		}

		if err := s.addCheckpoint(ctx, run, "documentation", docKey, result.Status, []string{docHash}); err != nil {
			log.Error().Err(err).Str("run_id", runID).Str("entity_mrn", docKey).Msg("Failed to add documentation checkpoint")
		}
	}

	s.removeWithdrawn(ctx, run, lastCheckpoints, current, kept, !inheritedBaseline, response)
	s.writeFull(ctx, links, response.Lineage)
	response.Warnings = append(response.Warnings, leftOut(response.Lineage)...)
	if !inheritedBaseline && len(notRead) == 0 && !emptied {
		// The first run says nothing, since the same file may run another zone right after this one. Nor does a run with parts it could not read, as only the earlier runs may hold those.
		s.warnOfEarlierZones(ctx, run, response)
	}

	unread := silentParts(kept, silent)
	s.recordIdentifiers(ctx, run, writer, community, slices.DeleteFunc(said, func(a assetlinks.Said) bool { return unread[a.AssetID] }), response)

	if community != nil {
		stats = s.ownedStatistics(ctx, community, owned, stats, response)
	}
	if len(stats) > 0 {
		s.processStatistics(ctx, stats)
	}

	// Not all of it may have been written, and as the baseline of the next run this one would hide that.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("writing to the catalog was cut short: %w", err)
	}
	return response, nil
}

// warnOfEarlierZones says what the same person's runs under another zone, or none, still keep once they stopped running. Whether this run's zone replaced theirs or they read another system can't be told, so nothing is removed and the person gets the command that does.
func (s *service) warnOfEarlierZones(ctx context.Context, run *plugin.Run, response *ProcessAssetsResponse) {
	idle, err := s.repo.IdleOwners(ctx, run.PipelineName, run.SourceName, run.Owner)
	if err != nil {
		log.Warn().Err(err).Str("pipeline", run.PipelineName).Msg("Failed to look for runs under an earlier zone")
		return
	}
	for _, owner := range slices.Sorted(maps.Keys(idle)) {
		writer := WriterKey(run.PipelineName, run.SourceName, owner)
		assets, err := s.assetService.AssetIDsByWriter(ctx, writer)
		if err != nil {
			log.Warn().Err(err).Str("writer", writer).Msg("Failed to count what an earlier zone keeps")
			continue
		}
		var terms map[string][]string
		if s.glossaryService != nil {
			if terms, err = s.glossaryService.TermsByWriter(ctx, writer); err != nil {
				log.Warn().Err(err).Str("writer", writer).Msg("Failed to count the terms an earlier zone keeps")
			}
		}
		if len(assets)+len(terms) == 0 {
			continue
		}
		_, zone, zoned := strings.Cut(owner, "/")
		from := "without a zone"
		if zoned {
			from = fmt.Sprintf("with zone %q", zone)
		}
		response.Warnings = append(response.Warnings, fmt.Sprintf("Runs of this pipeline %s, the last on %s, still keep assets (%d) and glossary terms (%d). If they read another system, leave them. If this run replaces them, remove what only they keep with: marmot ingest -c <pipeline file> --destroy --zone %q",
			from, idle[owner].Format("2 January 2006"), len(assets), len(terms), zone))
	}
}

// syncGlossary upserts the terms a run discovered and returns their ids
// by name, ready for the assets that reference them, the ids of the terms
// the run itself sent, and whether the sync went through. A glossary is
// supporting detail: failing to write it is reported but never fails the
// run, so an ingestion still lands its assets.
func (s *service) syncGlossary(ctx context.Context, sourceName string, terms []GlossaryTermInput, response *ProcessAssetsResponse, owned bool) (map[string]string, []string, bool) {
	if s.glossaryService == nil {
		return nil, nil, false
	}
	if len(terms) == 0 {
		return nil, nil, true
	}

	inputs := make([]glossary.TermInput, 0, len(terms))
	for _, term := range terms {
		inputs = append(inputs, glossary.TermInput{
			Name:        term.Name,
			Definition:  term.Definition,
			Description: term.Description,
			Parent:      term.Parent,
			Synonyms:    term.Synonyms,
			Tags:        term.Tags,
			Metadata:    term.Metadata,

			RelatedTerms: term.RelatedTerms,
		})
	}

	sync := s.glossaryService.SyncTerms
	if owned {
		// A community plugin writes only the terms it created, and only those can be linked to its assets.
		sync = s.glossaryService.SyncOwnedTerms
	}
	result, err := sync(ctx, sourceName, inputs)
	if err != nil {
		log.Error().Err(err).Str("source", sourceName).Msg("Failed to sync glossary terms")
		return nil, nil, false
	}

	response.Glossary = &GlossaryResult{
		TermsCreated:   result.Created,
		TermsUpdated:   result.Updated,
		TermsUnchanged: result.Unchanged,
		TermsFailed:    len(result.Failed),
	}
	for _, f := range result.Failed {
		response.Glossary.Failed = append(response.Glossary.Failed, GlossaryTermFailure{Name: f.Name, Error: f.Error})
	}

	// IDsByName also holds parents looked up from earlier runs, so the terms this run sent are found by their own names.
	sent := make([]string, 0, len(terms))
	seen := make(map[string]bool, len(terms))
	for _, term := range terms {
		if id, ok := result.IDsByName[strings.TrimSpace(term.Name)]; ok && !seen[id] {
			seen[id] = true
			sent = append(sent, id)
		}
	}

	return result.IDsByName, sent, true
}

// trackTermWriters records the run's writer on the terms it sent and withdraws it from the terms it sent before but not this time, the way removeStale withdraws a run's contribution from the assets it no longer finds. A term goes only when no other pipeline and no person describes it. A run that takes over an earlier owner's baseline withdraws nothing, as for assets. A run with parts it could not read withdraws no term, since nothing says which part a term came from.
func (s *service) trackTermWriters(ctx context.Context, writer, legacyWriter string, inheritedBaseline, partlyRead bool, sent []string, response *ProcessAssetsResponse) {
	s.handOverTerms(ctx, writer, legacyWriter, sent)
	if inheritedBaseline || partlyRead {
		return
	}

	previous, err := s.glossaryService.TermsByWriter(ctx, writer)
	if err != nil {
		log.Error().Err(err).Str("writer", writer).Msg("Failed to read the glossary terms the pipeline sent before")
		return
	}
	keep := make(map[string]bool, len(sent))
	for _, id := range sent {
		keep[id] = true
	}
	removed := 0
	for termID := range previous {
		if keep[termID] {
			continue
		}
		deleted, err := s.glossaryService.Withdraw(ctx, termID, writer)
		if err != nil {
			log.Error().Err(err).Str("term_id", termID).Msg("Failed to withdraw a glossary term the run no longer sends")
			continue
		}
		if deleted {
			removed++
		}
	}
	if removed > 0 {
		if response.Glossary == nil {
			response.Glossary = &GlossaryResult{}
		}
		response.Glossary.TermsRemoved = removed
	}
}

// handOverTerms withdraws the runs from before runs had owners from the terms this run sent, as those runs can't come back. Every run does it, not only an owner's first, since that one may have found none of them.
func (s *service) handOverTerms(ctx context.Context, writer, legacyWriter string, sent []string) {
	if writer == legacyWriter || len(sent) == 0 {
		return
	}
	legacy, err := s.glossaryService.TermsByWriter(ctx, legacyWriter)
	if err != nil {
		log.Warn().Err(err).Str("writer", legacyWriter).Msg("Failed to read the pre-owner glossary terms")
		return
	}
	for _, termID := range sent {
		if _, ok := legacy[termID]; !ok {
			continue
		}
		if _, err := s.glossaryService.Withdraw(ctx, termID, legacyWriter); err != nil {
			log.Warn().Err(err).Str("term_id", termID).Msg("Failed to hand over the pre-owner glossary term")
		}
	}
}

// linkTermAssets links each term to the assets it names. It runs after the run's own assets are written, so a term can name an asset from the same run; an MRN the catalog does not hold is skipped rather than created. A community plugin links only assets its own pipelines describe, as it may only document those.
func (s *service) linkTermAssets(ctx context.Context, terms []GlossaryTermInput, idsByName map[string]string, sourceName string, community *communityRun, owned map[string]bool, response *ProcessAssetsResponse) {
	var refs []string
	for _, term := range terms {
		if _, ok := idsByName[strings.TrimSpace(term.Name)]; ok {
			refs = append(refs, term.AssetMRNs...)
		}
	}
	if len(refs) == 0 {
		return
	}
	found, err := s.assetService.GetByMRNs(ctx, refs)
	if err != nil {
		log.Error().Err(err).Msg("Failed to look up the assets glossary terms name")
		return
	}

	termsByAsset := map[string][]string{}
	var assetOrder []string
	for _, term := range terms {
		termID, ok := idsByName[strings.TrimSpace(term.Name)]
		if !ok {
			continue
		}
		for _, ref := range term.AssetMRNs {
			a := found[ref]
			if a == nil {
				log.Debug().Str("term", term.Name).Str("asset_mrn", ref).Msg("Glossary term names an asset the catalog does not hold, skipping the link")
				continue
			}
			if community != nil && !s.ownsMRN(ctx, community, owned, ref) {
				log.Debug().Str("term", term.Name).Str("asset_mrn", ref).Msg("Community plugin named an asset it does not describe, skipping the link")
				continue
			}
			if _, seen := termsByAsset[a.ID]; !seen {
				assetOrder = append(assetOrder, a.ID)
			}
			if !slices.Contains(termsByAsset[a.ID], termID) {
				termsByAsset[a.ID] = append(termsByAsset[a.ID], termID)
			}
		}
	}
	for _, assetID := range assetOrder {
		if err := s.assetService.AddTerms(ctx, assetID, termsByAsset[assetID], sourceName, ""); err != nil {
			log.Error().Err(err).Str("asset_id", assetID).Msg("Failed to link glossary terms to asset")
			continue
		}
		if response.Glossary != nil {
			response.Glossary.AssetsLinked++
		}
	}
}

// linkTerms attaches an asset to the glossary terms it names, and
// reports whether any link was written. Existing links survive: the
// write only adds rows, so a term someone attached by hand stays put
// with its own source on it.
func (s *service) linkTerms(ctx context.Context, assetID string, names []string, idsByName map[string]string, sourceName string) bool {
	termIDs := resolveTermIDs(names, idsByName)
	if len(termIDs) == 0 {
		return false
	}

	if err := s.assetService.AddTerms(ctx, assetID, termIDs, sourceName, ""); err != nil {
		log.Error().Err(err).Str("asset_id", assetID).Msg("Failed to attach glossary terms to asset")
		return false
	}

	return true
}

// resolveTermIDs turns the term names an asset carries into term ids,
// dropping duplicates and any name this run's glossary does not know.
func resolveTermIDs(names []string, idsByName map[string]string) []string {
	termIDs := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))

	for _, name := range names {
		termID, ok := idsByName[strings.TrimSpace(name)]
		if !ok {
			log.Debug().Str("term", name).Msg("Asset references an unknown glossary term")
			continue
		}
		if seen[termID] {
			continue
		}
		seen[termID] = true
		termIDs = append(termIDs, termID)
	}

	return termIDs
}

func (s *service) processStatistics(ctx context.Context, statistics []StatisticInput) {
	if len(statistics) == 0 {
		return
	}

	metricsToRecord := make([]metrics.Metric, 0, len(statistics))
	now := time.Now()

	refs := make([]string, len(statistics))
	for i, stat := range statistics {
		refs[i] = stat.AssetMRN
	}
	if resolved, err := s.assetService.ResolveMRNs(ctx, refs); err == nil {
		for i := range statistics {
			if resolved[i] != "" {
				statistics[i].AssetMRN = resolved[i]
			}
		}
	}

	for _, stat := range statistics {
		metricsToRecord = append(metricsToRecord, metrics.Metric{
			Name:  stat.MetricName,
			Type:  metrics.Gauge,
			Value: stat.Value,
			Labels: map[string]string{
				"asset_mrn": stat.AssetMRN,
			},
			Timestamp: now,
		})
	}

	if err := s.metricsRecorder.RecordCustomMetrics(ctx, metricsToRecord); err != nil {
		log.Warn().Err(err).Msg("Failed to record asset statistics")
	}
}

func convertSchemaToStringMap(schema map[string]interface{}) map[string]string {
	result := make(map[string]string)
	for k, v := range schema {
		result[k] = fmt.Sprintf("%v", v)
	}
	return result
}

func convertToAssetExternalLinks(links []map[string]string) []asset.ExternalLink {
	result := make([]asset.ExternalLink, 0, len(links))
	for _, link := range links {
		result = append(result, asset.ExternalLink{
			Name: link["name"],
			URL:  link["url"],
		})
	}
	return result
}

func (s *service) ProcessAssets(ctx context.Context, runID string, assets []CreateAssetInput, pipelineName, sourceName string) (*ProcessAssetsResponse, error) {
	return s.ProcessEntities(ctx, runID, assets, nil, nil, nil, nil, pipelineName, sourceName)
}

func (s *service) AddCheckpoint(ctx context.Context, runID, entityType, entityMRN, operation string, sourceFields []string) error {
	if runID == "" || entityType == "" || entityMRN == "" || operation == "" {
		return fmt.Errorf("%w: runID, entityType, entityMRN, and operation are required", ErrInvalidInput)
	}

	run, err := s.repo.GetByRunID(ctx, runID)
	if err != nil {
		return fmt.Errorf("getting run: %w", err)
	}

	return s.addCheckpoint(ctx, run, entityType, entityMRN, operation, sourceFields)
}

// addCheckpoint records a checkpoint against a run the caller has already loaded, which spares a lookup by run id for every entity of a batch.
func (s *service) addCheckpoint(ctx context.Context, run *plugin.Run, entityType, entityMRN, operation string, sourceFields []string) error {
	if entityType == "" || entityMRN == "" || operation == "" {
		return fmt.Errorf("%w: entityType, entityMRN, and operation are required", ErrInvalidInput)
	}

	checkpoint := &plugin.RunCheckpoint{
		ID:           uuid.New().String(),
		RunID:        run.RunID,
		EntityType:   entityType,
		EntityMRN:    entityMRN,
		Operation:    operation,
		SourceFields: sourceFields,
		CreatedAt:    time.Now(),
	}

	return s.repo.AddCheckpoint(ctx, run.ID, checkpoint)
}

func (s *service) GetLastRunCheckpoints(ctx context.Context, pipelineName, sourceName string) (map[string]*plugin.RunCheckpoint, error) {
	if pipelineName == "" || sourceName == "" {
		return nil, fmt.Errorf("%w: pipeline_name and source_name are required", ErrInvalidInput)
	}

	checkpoints, _, err := s.repo.GetLastRunCheckpoints(ctx, pipelineName, sourceName, "", "")
	return checkpoints, err
}

// DestroyPipeline removes everything a pipeline put in the catalog, under every source and every owner. Its contributions are withdrawn from the assets it described, so an asset another writer also describes stays, and one only this pipeline described is deleted.
func (s *service) DestroyPipeline(ctx context.Context, pipelineName string) (*DestroyRunResponse, error) {
	if pipelineName == "" {
		return nil, fmt.Errorf("%w: pipeline_name is required", ErrInvalidInput)
	}

	allRuns, _, err := s.repo.List(ctx, pipelineName, 10000, 0)
	if err != nil {
		return nil, fmt.Errorf("listing runs for pipeline: %w", err)
	}
	// A name no run was recorded under has nothing to destroy, so it answers an empty result and records no destroy run, which keeps a teardown before the first run succeeding.
	if len(allRuns) == 0 {
		return &DestroyRunResponse{DeletedEntityMRNs: []string{}}, nil
	}

	sourceNames := make(map[string]bool)
	for _, run := range allRuns {
		if run.SourceName != "destroy" {
			sourceNames[run.SourceName] = true
		}
	}

	response := &DestroyRunResponse{DeletedEntityMRNs: []string{}}

	destroyRunID := uuid.New().String()
	now := time.Now()
	destroyRun := &plugin.Run{
		ID:           uuid.New().String(),
		PipelineName: pipelineName,
		SourceName:   "destroy",
		RunID:        destroyRunID,
		Status:       plugin.StatusRunning,
		StartedAt:    now,
		Config:       plugin.RawPluginConfig{"operation": "destroy_pipeline"},
		CreatedBy:    "system",
	}
	if err := s.repo.Create(ctx, destroyRun); err != nil {
		return nil, fmt.Errorf("creating destroy run: %w", err)
	}
	track := func(entityType, entityMRN, status, message string) {
		entity := &RunEntity{ID: uuid.New().String(), RunID: destroyRunID, EntityType: entityType, EntityMRN: entityMRN, Status: status, ErrorMessage: message, CreatedAt: time.Now()}
		if err := s.repo.AddRunEntity(ctx, destroyRun.ID, entity); err != nil {
			log.Error().Err(err).Str("destroy_run_id", destroyRunID).Str("entity_mrn", entityMRN).Msg("Failed to track entity deletion")
		}
	}

	// Edges and documentation are found through the checkpoints of every owner's latest run.
	for sourceName := range sourceNames {
		owners, err := s.repo.ListOwners(ctx, pipelineName, sourceName)
		if err != nil {
			log.Warn().Err(err).Str("pipeline", pipelineName).Str("source", sourceName).Msg("Failed to list run owners, skipping")
			continue
		}
		for _, owner := range owners {
			checkpoints, baselineOwner, err := s.repo.GetLastRunCheckpoints(ctx, pipelineName, sourceName, owner, "")
			if err != nil || baselineOwner != owner {
				continue
			}
			settled := map[string]bool{}
			for key, checkpoint := range checkpoints {
				if checkpoint.Operation == StatusDeleted {
					continue
				}
				switch checkpoint.EntityType {
				case "lineage":
					_, source, target, _ := parseLineageCheckpointKey(key)
					pair := source + " -> " + target
					if settled[pair] {
						continue
					}
					settled[pair] = true
					gone, err := s.settleLink(ctx, key, &leaving{pipeline: pipelineName, owner: owner})
					if err != nil {
						log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to delete lineage edge")
						track("lineage", key, StatusFailed, err.Error())
					}
					for _, key := range gone {
						response.LineageDeleted++
						response.DeletedEntityMRNs = append(response.DeletedEntityMRNs, key)
						track("lineage", key, StatusDeleted, "")
					}
				case "documentation":
					deleted, err := s.deleteCheckpointedDocumentation(ctx, pipelineName, sourceName, key)
					if err != nil {
						log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to delete documentation")
						track("documentation", key, StatusFailed, err.Error())
					}
					if deleted {
						response.DocumentationDeleted++
						response.DeletedEntityMRNs = append(response.DeletedEntityMRNs, key)
						track("documentation", key, StatusDeleted, "")
					}
				}
			}
		}
	}

	assetIDs, err := s.assetService.AssetIDsByWriter(ctx, writerPrefix(pipelineName)+"*")
	if err != nil {
		return nil, fmt.Errorf("listing the pipeline's assets: %w", err)
	}
	away := 0
	for _, assetID := range assetIDs {
		a, err := s.assetService.Get(ctx, assetID)
		if err != nil {
			continue
		}
		contribs, err := s.assetService.Contributions(ctx, assetID)
		if err != nil {
			continue
		}
		var left asset.Withdrawal
		for _, c := range contribs {
			// The prefix also matches a pipeline whose name continues past a slash, such as "p/alice" for "p", so the pipeline is compared whole.
			if !strings.HasPrefix(c.Writer, writerPrefix(pipelineName)) || asset.ParseWriter(c.Writer).Pipeline != pipelineName {
				continue
			}
			left, err = s.assetService.WithdrawPipeline(ctx, assetID, c.Writer)
			if err != nil {
				log.Error().Err(err).Str("asset_id", assetID).Msg("Failed to withdraw the pipeline's contribution")
				track("asset", *a.MRN, StatusFailed, err.Error())
				break
			}
		}
		if left.PutAway {
			away++
		}
		if left.Deleted() {
			response.AssetsDeleted++
			response.DeletedEntityMRNs = append(response.DeletedEntityMRNs, *a.MRN)
			track("asset", *a.MRN, StatusDeleted, "")
		}
	}

	if s.glossaryService != nil {
		response.GlossaryTermsDeleted = s.withdrawPipelineTerms(ctx, pipelineName)
	}

	for sourceName := range sourceNames {
		if err := s.repo.DeleteCheckpoints(ctx, pipelineName, sourceName); err != nil {
			log.Error().Err(err).Str("pipeline", pipelineName).Str("source", sourceName).Msg("Failed to delete checkpoints")
		}
	}

	if away > 0 {
		response.Warnings = []string{fmt.Sprintf("People had written on %s of this pipeline. What they wrote left Marmot with it and comes back when a pipeline of the same name and plugin sends it again. `marmot put-away` lists what is away", countItems(away))}
	}
	completedAt := time.Now()
	destroyRun.Status = plugin.StatusCompleted
	destroyRun.CompletedAt = &completedAt
	destroyRun.Summary = &plugin.RunSummary{
		AssetsDeleted:   response.AssetsDeleted,
		LineageDeleted:  response.LineageDeleted,
		TotalEntities:   len(response.DeletedEntityMRNs),
		DurationSeconds: int(completedAt.Sub(now).Seconds()),
		Warnings:        response.Warnings,
	}
	if err := s.repo.Update(ctx, destroyRun); err != nil {
		log.Error().Err(err).Str("destroy_run_id", destroyRunID).Msg("Failed to complete destroy run")
	}

	log.Info().
		Str("pipeline", pipelineName).
		Int("assets_deleted", response.AssetsDeleted).
		Int("lineage_deleted", response.LineageDeleted).
		Int("documentation_deleted", response.DocumentationDeleted).
		Dur("duration", completedAt.Sub(now)).
		Msg("Pipeline destruction completed")

	return response, nil
}

// withdrawPipelineTerms withdraws every writer of a pipeline from the glossary terms it sent and returns how many terms nobody describes any more and were deleted.
func (s *service) withdrawPipelineTerms(ctx context.Context, pipelineName string) int {
	terms, err := s.glossaryService.TermsByWriter(ctx, writerPrefix(pipelineName)+"*")
	if err != nil {
		log.Error().Err(err).Str("pipeline", pipelineName).Msg("Failed to list the pipeline's glossary terms")
		return 0
	}
	deleted := 0
	for termID, writers := range terms {
		for _, w := range writers {
			// The prefix also matches a pipeline whose name continues past a slash, so the pipeline is compared whole.
			if asset.ParseWriter(w).Pipeline != pipelineName {
				continue
			}
			gone, err := s.glossaryService.Withdraw(ctx, termID, w)
			if err != nil {
				log.Error().Err(err).Str("term_id", termID).Msg("Failed to withdraw the pipeline from a glossary term")
				break
			}
			if gone {
				deleted++
			}
		}
	}
	return deleted
}

func (s *service) GetStaleEntities(ctx context.Context, lastCheckpoints map[string]*plugin.RunCheckpoint, currentEntityMRNs []string) []string {
	currentSet := make(map[string]bool)
	for _, mrn := range currentEntityMRNs {
		currentSet[mrn] = true
	}

	var staleEntities []string
	for mrn, checkpoint := range lastCheckpoints {
		// The checkpoint map is keyed by MRN alone, so it holds lineage and
		// documentation rows alongside assets, while currentEntityMRNs only
		// ever holds assets. Without this guard every lineage checkpoint
		// looks stale and is handed to the asset deleter, which both inflates
		// the reported deletion count and leaves lineage permanently absent:
		// the lineage loop only recreates an edge whose checkpoint is
		// missing, and a deleted-then-recorded checkpoint is not missing.
		if checkpoint.EntityType != "asset" {
			continue
		}
		if checkpoint.Operation != StatusDeleted && !currentSet[mrn] {
			staleEntities = append(staleEntities, mrn)
		}
	}

	return staleEntities
}

func (s *service) CleanupStaleRuns(ctx context.Context, owner string, timeout time.Duration) (int, error) {
	stale, err := s.repo.CleanupStaleRuns(ctx, owner, timeout)
	if err != nil {
		return 0, err
	}
	if s.finishObserver != nil {
		for _, run := range stale {
			s.finishObserver.IngestionFinished(ctx, run)
		}
	}
	return len(stale), nil
}

func (s *service) ListRuns(ctx context.Context, pipelineName string, limit, offset int) ([]*plugin.Run, int, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	if offset < 0 {
		offset = 0
	}

	return s.repo.List(ctx, pipelineName, limit, offset)
}

func (s *service) GetRun(ctx context.Context, id string) (*plugin.Run, error) {
	if id == "" {
		return nil, fmt.Errorf("%w: id is required", ErrInvalidInput)
	}

	run, err := s.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("getting run: %w", err)
	}

	return run, nil
}

func (s *service) GetByRunID(ctx context.Context, runID string) (*plugin.Run, error) {
	if runID == "" {
		return nil, fmt.Errorf("%w: run_id is required", ErrInvalidInput)
	}
	return s.repo.GetByRunID(ctx, runID)
}

func (s *service) ListRunEntities(ctx context.Context, runID, entityType, status string, limit, offset int) ([]*RunEntity, int, error) {
	if runID == "" {
		return nil, 0, fmt.Errorf("%w: run_id is required", ErrInvalidInput)
	}

	run, err := s.repo.Get(ctx, runID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, fmt.Errorf("getting run: %w", err)
	}

	if limit <= 0 {
		limit = 100
	} else if limit > 1000 {
		limit = 1000
	}

	if offset < 0 {
		offset = 0
	}

	return s.repo.ListRunEntities(ctx, run.ID, entityType, status, limit, offset)
}

// HideRemoved takes the name, MRN and error out of the entities that are not in the catalog any more, or never were, for those who do not run pipelines. The source may have closed them since.
func (s *service) HideRemoved(ctx context.Context, entities []*RunEntity) error {
	about := func(e *RunEntity) []string {
		if _, source, target, ok := parseLineageCheckpointKey(e.EntityMRN); ok {
			return []string{source, target}
		}
		if _, assetMRN, ok := parseDocumentationCheckpointKey(e.EntityMRN); ok {
			return []string{assetMRN}
		}
		return []string{e.EntityMRN}
	}
	var mrns []string
	for _, e := range entities {
		mrns = append(mrns, about(e)...)
	}
	found, err := s.assetService.GetByMRNs(ctx, mrns)
	if err != nil {
		return fmt.Errorf("looking for what a run changed: %w", err)
	}
	for _, e := range entities {
		if slices.ContainsFunc(about(e), func(m string) bool { return found[m] == nil }) {
			e.EntityMRN, e.EntityName, e.ErrorMessage = "", "", ""
		}
	}
	return nil
}

// daysAfter parts an asset's hash from that of the days its tests last passed, which are stored but say of no change to it.
const daysAfter = ":"

// sentenceLeft reports whether an asset still shows a sentence its plugin made up though no source sends it any more, as when the plugin was updated before Marmot, or a copy of one.
func (s *service) sentenceLeft(ctx context.Context, a *asset.Asset, sent asset.ContributionFields) bool {
	if asset.HoldsCopy(a) {
		return true
	}
	if sent.Description != nil || !asset.ShowsMadeUp(a) {
		return false
	}
	contribs, err := s.assetService.Contributions(ctx, a.ID)
	return err == nil && asset.MergeContributions(contribs).Description == nil
}

func (s *service) hashAsset(ast CreateAssetInput) string {
	metadata, dated := asset.WithoutTestDays(ast.Metadata)
	if !dated {
		return hashWords(ast)
	}
	days, _ := json.Marshal(ast.Metadata)
	ast.Metadata = metadata
	return hashWords(ast) + daysAfter + fmt.Sprintf("%x", sha256.Sum256(days))[:16]
}

func hashWords(asset CreateAssetInput) string {
	// Only the names take part in the hash. Widening it to the whole source
	// would change every existing asset's hash and mark the entire catalog
	// as modified on the next run.
	sourceNames := make([]string, len(asset.Sources))
	for i, src := range asset.Sources {
		sourceNames[i] = src.Name
	}

	normalized := struct {
		Name          string                 `json:"name"`
		Type          string                 `json:"type"`
		Providers     []string               `json:"providers"`
		Description   *string                `json:"description"`
		Metadata      map[string]interface{} `json:"metadata"`
		Schema        map[string]interface{} `json:"schema"`
		Tags          []string               `json:"tags"`
		Sources       []string               `json:"sources"`
		ExternalLinks []map[string]string    `json:"external_links"`
	}{
		Name:          asset.Name,
		Type:          asset.Type,
		Providers:     asset.Providers,
		Description:   asset.Description,
		Metadata:      asset.Metadata,
		Schema:        asset.Schema,
		Tags:          asset.Tags,
		Sources:       sourceNames,
		ExternalLinks: asset.ExternalLinks,
	}

	data, _ := json.Marshal(normalized)
	hash := sha256.Sum256(data)
	return fmt.Sprintf("%x", hash)
}

// waitsForAsset reports whether an edge was refused only because another source has not brought in one of its ends. An end this run sent and failed to write, or one that is no asset MRN, is a failure.
func waitsForAsset(err error, sent []AssetResult) bool {
	var missing *lineage.MissingAssetsError
	if !errors.As(err, &missing) {
		return false
	}
	for _, m := range missing.MRNs {
		if _, err := asset.CanonicalMRN(m); err != nil {
			return false
		}
		if slices.ContainsFunc(sent, func(a AssetResult) bool { return a.Status == StatusFailed && sentAs(a, m) }) {
			return false
		}
	}
	return true
}

// sentAs reports whether an asset result is the asset of that MRN, which one refused before its MRN was worked out names only in what the plugin sent.
func sentAs(a AssetResult, assetMRN string) bool {
	sent, ok := a.Asset.(CreateAssetInput)
	if a.MRN != "" || !ok || sent.MRN == nil {
		return a.MRN == assetMRN
	}
	canonical, err := asset.CanonicalMRN(*sent.MRN)
	return err == nil && canonical == assetMRN
}

// hashLineage hashes what a run declares about an edge beyond its ends and type, which the checkpoint key already names, so a repeat run can tell an edge it declared the same way from one whose job or column lineage changed. Checkpoints from before this hash held field names instead, so each edge reads as updated once more and unchanged after that.
func hashLineage(lin LineageInput) string {
	normalized := struct {
		Type          string               `json:"type"`
		JobMRN        string               `json:"job_mrn"`
		ColumnLineage []lineage.ColumnEdge `json:"column_lineage"`
	}{
		Type:          lin.Type,
		JobMRN:        lin.JobMRN,
		ColumnLineage: lin.ColumnLineage,
	}

	data, _ := json.Marshal(normalized)
	hash := sha256.Sum256(data)
	return fmt.Sprintf("%x", hash)
}

// hashDocumentation hashes a document's type and content, so a repeat run can tell documentation it sent the same way from documentation that changed. Checkpoints from before this hash held field names instead, so each document reads as updated once more and unchanged after that.
func hashDocumentation(doc DocumentationInput) string {
	normalized := struct {
		Type    string `json:"type"`
		Content string `json:"content"`
	}{
		Type:    doc.Type,
		Content: doc.Content,
	}

	data, _ := json.Marshal(normalized)
	hash := sha256.Sum256(data)
	return fmt.Sprintf("%x", hash)
}

// ProcessRunHistory stores the run history a run of a pipeline reported. A community plugin's run stores it only when the plugin was approved for run history, and only for assets its own pipeline describes.
func (s *service) ProcessRunHistory(ctx context.Context, runID string, runHistory []RunHistoryInput) (int, error) {
	if len(runHistory) == 0 {
		return 0, nil
	}
	run, err := s.repo.GetByRunID(ctx, runID)
	if err != nil {
		return 0, fmt.Errorf("getting run: %w", err)
	}
	community, err := s.communityPolicy(ctx, run, run.PipelineName, run.SourceName)
	if err != nil {
		return 0, err
	}
	if community != nil {
		if err := community.requireCapability(pluginsdk.CapabilityRunHistory, len(runHistory)); err != nil {
			return 0, err
		}
		owned := map[string]bool{}
		kept := runHistory[:0:0]
		for _, rh := range runHistory {
			rh.AssetMRN = safetext.Line(rh.AssetMRN)
			rh.RunID, rh.JobNamespace, rh.JobName, rh.EventType = safetext.Line(rh.RunID), safetext.Line(rh.JobNamespace), safetext.Line(rh.JobName), safetext.Line(rh.EventType)
			rh.RunFacets, rh.JobFacets = cleanAnyMap(rh.RunFacets), cleanAnyMap(rh.JobFacets)
			ref := rh.AssetMRN
			if resolved, err := s.assetService.ResolveMRN(ctx, ref); err == nil && resolved != "" {
				ref = resolved
			}
			if !s.ownsMRN(ctx, community, owned, ref) {
				log.Warn().Str("source", community.source).Str("asset_mrn", ref).Msg("Refused run history for an asset the community plugin does not own")
				continue
			}
			kept = append(kept, rh)
		}
		runHistory = kept
	}

	stored := 0
	for _, rh := range runHistory {
		// Get the asset by MRN to get its ID
		existingAsset, err := s.assetService.GetByMRN(ctx, rh.AssetMRN)
		if err != nil {
			log.Warn().Err(err).Str("asset_mrn", rh.AssetMRN).Msg("Failed to get asset for run history, skipping")
			continue
		}

		entry := &lineage.RunHistoryEntry{
			ID:           uuid.New().String(),
			AssetID:      existingAsset.ID,
			RunID:        rh.RunID,
			JobNamespace: rh.JobNamespace,
			JobName:      rh.JobName,
			EventType:    rh.EventType,
			EventTime:    rh.EventTime,
			Producer:     "marmot-plugin",
			RunFacets:    rh.RunFacets,
			JobFacets:    rh.JobFacets,
			CreatedAt:    time.Now(),
			SentBy:       WriterKey(run.PipelineName, run.SourceName, run.Owner),
		}

		if err := s.lineageService.StoreRunHistory(ctx, entry); err != nil {
			log.Error().Err(err).Str("asset_mrn", rh.AssetMRN).Str("run_id", rh.RunID).Msg("Failed to store run history")
			continue
		}
		stored++
	}

	return stored, nil
}
