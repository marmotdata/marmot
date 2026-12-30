package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/marmotdata/plugin-sdk/mrn"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Job run status constants
const (
	JobStatusPending   = "pending"
	JobStatusClaimed   = "claimed"
	JobStatusRunning   = "running"
	JobStatusSucceeded = "succeeded"
	JobStatusFailed    = "failed"
	JobStatusCancelled = "cancelled"
)

var (
	ErrScheduleNotFound   = errors.New("schedule not found")
	ErrScheduleNameExists = errors.New("schedule name already exists")
	// ErrCertificateChanged is returned when the certificate a pipeline trusts was changed between reading the pipeline and writing it.
	ErrCertificateChanged = errors.New("the certificate this pipeline trusts was changed meanwhile")
	ErrJobRunNotFound     = errors.New("job run not found")
	ErrJobRunNotClaimable = errors.New("job run not claimable")
	// ErrInvalidScheduleID is returned when a filter names a schedule by an id that is not a UUID.
	ErrInvalidScheduleID = errors.New("invalid schedule id")
	// ErrJobRunNotActive is returned when a job run cannot move on because it was cancelled or has already finished.
	ErrJobRunNotActive = errors.New("job run is no longer active")
	// ErrJobRunGoing is returned when a pipeline is to run while a run of it is still going.
	ErrJobRunGoing           = errors.New("a run of this pipeline is still going")
	ErrInvalidJobStatus      = errors.New("invalid job status")
	ErrInvalidCronExpression = errors.New("invalid cron expression")
	// ErrSourceOwned is returned when a source name is already taken by a pipeline Marmot runs or by another principal's served plugin.
	ErrSourceOwned = errors.New("source name is owned by another pipeline")
	// ErrScheduleOwnerNotFound is returned when a schedule names an owner that is not a user or team.
	ErrScheduleOwnerNotFound = errors.New("schedule owner not found")
)

type Schedule struct {
	// MRN is mrn://pipeline/<name>, derived from the name.
	MRN            string                 `json:"mrn,omitempty"`
	ID             string                 `json:"id"`
	Name           string                 `json:"name"`
	PluginID       string                 `json:"plugin_id"`
	Config         map[string]interface{} `json:"config"`
	CronExpression string                 `json:"cron_expression"`
	Enabled        bool                   `json:"enabled"`
	Queryable      bool                   `json:"queryable"`
	IngestOnQuery  bool                   `json:"ingest_on_query"`
	// CheckTables is whether Marmot counts empty values, lists what category columns hold and finds joins in this source's tables after a pipeline run while it answers queries: what somebody chose, or else true. Absent for a plugin whose tables Marmot cannot check.
	CheckTables *bool `json:"check_tables,omitempty"`
	// SetCheckTables is what CheckTables is to become. A save without it leaves what is stored alone, whatever was read before.
	SetCheckTables *bool      `json:"-"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	LastRunStatus  *string    `json:"last_run_status,omitempty"`
	NextRunAt      *time.Time `json:"next_run_at,omitempty"`
	ManagedBy      *string    `json:"managed_by,omitempty"`
	// Identity is what a system must trust to accept this pipeline's
	// tokens; attached by the API on servers with a workload identity
	// issuer, absent otherwise.
	Identity *PipelineIdentity `json:"identity,omitempty"`
	// ServedByType and ServedByID name the principal whose plugin, running outside Marmot, serves this source's queries; nil when Marmot runs the plugin itself.
	ServedByType *string `json:"served_by_type,omitempty"`
	ServedByID   *string `json:"served_by_id,omitempty"`
	// ServingConnected reports, for a served source, whether its plugin holds a live connection to Marmot now; it is only filled in when schedules are read one at a time or listed.
	ServingConnected bool `json:"serving_connected"`
	// PluginAnswersNone is set for a served source whose serving process last said that its plugin answers no queries; it is only filled in when schedules are read one at a time or listed.
	PluginAnswersNone bool `json:"-"`
	// Description says what the pipeline catalogs, in the words of whoever set it up.
	Description *string `json:"description,omitempty"`
	// OwnerType is "user" or "team" and names, with OwnerID, who is told when a run fails; both are nil for an unowned pipeline.
	OwnerType *string `json:"owner_type,omitempty"`
	OwnerID   *string `json:"owner_id,omitempty"`
	OwnerName *string `json:"owner_name,omitempty"`
	// AssetCount counts the assets the pipeline's latest successful run cataloged that are still in the catalog; it is only filled in when schedules are read one at a time or listed.
	AssetCount int     `json:"asset_count"`
	CreatedBy  *string `json:"created_by,omitempty"`
	// CreatedByName is the creator's display name, empty once that user is deleted; it is only filled in when schedules are read one at a time or listed.
	CreatedByName string    `json:"created_by_name,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	// Certificate is the source's self-made certificate the pipeline was last told to trust, and by whom; it is only filled in when schedules are read one at a time or listed.
	Certificate *TrustedCertificate `json:"certificate,omitempty"`
	// certificateBefore is the certificate setting an update was decided on; the update is refused when another one is stored by then.
	certificateBefore *string
} // @name Schedule

// Owner types a schedule can name.
const (
	ScheduleOwnerUser = "user"
	ScheduleOwnerTeam = "team"
)

// ScheduleFilter narrows a list of schedules. Status matches the latest run: failed, succeeded and cancelled match that status, running matches a run that is queued or under way and never matches a pipeline that has not run.
type ScheduleFilter struct {
	Enabled *bool
	Search  string
	Status  string
	// LooksAfter keeps the pipelines of one person, their own before their teams' and those before the ones nobody owns.
	LooksAfter *LooksAfter
	Limit      int
	Offset     int
}

// LooksAfter is whose pipelines are meant: those a person or a team of theirs owns, and those they set up that nobody owns.
type LooksAfter struct {
	UserID string
	// Unowned adds every other pipeline that nobody owns.
	Unowned bool
}

// Status filters a schedule list accepts beyond the job run statuses.
const (
	ScheduleStatusRunning = "running"
	ScheduleStatusNever   = "never"
)

// ValidScheduleStatusFilter reports whether a schedule list can be filtered by status.
func ValidScheduleStatusFilter(status string) bool {
	switch status {
	case "", JobStatusFailed, JobStatusSucceeded, JobStatusCancelled, ScheduleStatusRunning, ScheduleStatusNever:
		return true
	}
	return false
}

// Served reports whether a plugin running outside Marmot serves this source, in which case Marmot never runs the plugin itself.
func (s *Schedule) Served() bool {
	return s.ServedByID != nil
}

// CheckTablesByDefault is whether Marmot checks the tables of a source for which nobody has chosen (see Schedule.ChecksTables). It can only check those of databases and of BigQuery, which says beforehand what a statement costs (see dataquery.ChecksTables).
const CheckTablesByDefault = true

// ChecksTables reports whether Marmot checks the source's tables after a pipeline run.
func (s *Schedule) ChecksTables() bool {
	if !s.Queryable || s.Served() {
		return false
	}
	if s.CheckTables != nil {
		return *s.CheckTables
	}
	return CheckTablesByDefault
}

// showChecks fills in what holds while nobody has chosen, and nothing for a plugin whose tables are never checked.
func (s *Schedule) showChecks() {
	switch {
	case !dataquery.ChecksTables(s.PluginID):
		s.CheckTables = nil
	case s.CheckTables == nil:
		s.CheckTables = new(CheckTablesByDefault)
	}
}

// ChecksTablesSQL is ChecksTables as a condition on a row of ingestion_schedules.
var ChecksTablesSQL = fmt.Sprintf("(queryable AND served_by_id IS NULL AND COALESCE(check_tables, %t))", CheckTablesByDefault)

type JobRun struct {
	ID                 string                 `json:"id"`
	ScheduleID         *string                `json:"schedule_id,omitempty"`
	PluginRunID        *string                `json:"plugin_run_id,omitempty"`
	PipelineName       string                 `json:"pipeline_name"`
	SourceName         string                 `json:"source_name"`
	RunID              string                 `json:"run_id"`
	Status             string                 `json:"status"`
	ClaimedBy          *string                `json:"claimed_by,omitempty"`
	ClaimedAt          *time.Time             `json:"claimed_at,omitempty"`
	StartedAt          *time.Time             `json:"started_at,omitempty"`
	FinishedAt         *time.Time             `json:"finished_at,omitempty"`
	Log                *string                `json:"log,omitempty"`
	ErrorMessage       *string                `json:"error_message,omitempty"`
	AssetsCreated      int                    `json:"assets_created"`
	AssetsUpdated      int                    `json:"assets_updated"`
	AssetsDeleted      int                    `json:"assets_deleted"`
	LineageCreated     int                    `json:"lineage_created"`
	DocumentationAdded int                    `json:"documentation_added"`
	Config             map[string]interface{} `json:"config,omitempty"`
	CreatedBy          string                 `json:"created_by"`
	CreatedAt          time.Time              `json:"created_at"`
	UpdatedAt          time.Time              `json:"updated_at"`
	// ConnectingAt, ExtractingAt and WritingAt record when the worker began launching the plugin, asked it to discover and began writing to the catalog; empty when the run never got there or predates them.
	ConnectingAt *time.Time `json:"connecting_at,omitempty"`
	ExtractingAt *time.Time `json:"extracting_at,omitempty"`
	WritingAt    *time.Time `json:"writing_at,omitempty"`
	// Warnings are what a person should know of a run that succeeded, one line each, such as a part of the source it could not read.
	Warnings []string `json:"warnings,omitempty"`
	// FoundNothing is true when the first of the warnings says that the run found nothing, or nothing in what it found.
	FoundNothing bool                  `json:"found_nothing,omitempty"`
	Missing      *plugin.MissingAssets `json:"missing,omitempty"`
	// CertificateNotTrusted is true when the run stopped because the source showed a certificate that is not trusted.
	CertificateNotTrusted bool `json:"certificate_not_trusted,omitempty"`
	// IdentityRefused is true when the run signed in with Marmot's identity and failed because the source does not trust the pipeline.
	IdentityRefused bool `json:"identity_refused,omitempty"`
} // @name JobRun

// ValidJobStatus checks if a job status is valid
func ValidJobStatus(status string) bool {
	switch status {
	case JobStatusPending, JobStatusClaimed, JobStatusRunning, JobStatusSucceeded, JobStatusFailed, JobStatusCancelled:
		return true
	default:
		return false
	}
}

// ScheduleRepository defines the interface for schedule data access
type ScheduleRepository interface {
	// Schedule operations
	CreateSchedule(ctx context.Context, schedule *Schedule) error
	GetSchedule(ctx context.Context, id string) (*Schedule, error)
	GetScheduleByName(ctx context.Context, name string) (*Schedule, error)
	UpdateSchedule(ctx context.Context, schedule *Schedule) error
	DeleteSchedule(ctx context.Context, id string) error
	ListSchedules(ctx context.Context, enabled *bool, limit, offset int) ([]*Schedule, int, error)
	SearchSchedules(ctx context.Context, filter ScheduleFilter) ([]*Schedule, int, error)
	CountSchedulesByPlugin(ctx context.Context) (map[string]int, error)
	UpdateScheduleNextRun(ctx context.Context, id string, nextRunAt time.Time) error
	UpdateScheduleLastRun(ctx context.Context, id string, lastRunAt time.Time) error
	GetSchedulesDueForRun(ctx context.Context, limit int) ([]*Schedule, error)
	ListQueryableSchedules(ctx context.Context, search string, limit, offset int) ([]*Schedule, int, error)
	UpsertSchedule(ctx context.Context, schedule *Schedule) error
	ReplaceScheduleConfig(ctx context.Context, id string, previous, config map[string]interface{}) error
	ClaimServedSources(ctx context.Context, schedules []*Schedule) error

	// Job run operations
	CreateJobRun(ctx context.Context, run *JobRun) error
	GetJobRun(ctx context.Context, id string) (*JobRun, error)
	UpdateJobRun(ctx context.Context, run *JobRun) error
	ListJobRuns(ctx context.Context, scheduleID *string, status *string, limit, offset int) ([]*JobRun, int, error)
	ClaimJobRun(ctx context.Context, id, workerID string) (*JobRun, error)
	UpdateJobRunStatus(ctx context.Context, id, status string) error
	UpdateJobRunProgress(ctx context.Context, id string, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded int) error
	SetJobRunPluginRunID(ctx context.Context, jobRunID, pluginRunID string) error
	GetJobRunByPluginRunID(ctx context.Context, pluginRunID string) (*JobRun, error)
	StartJobRun(ctx context.Context, id string) error
	BeginJobRunWrite(ctx context.Context, id string) error
	CountJobRunsWriting(ctx context.Context, scheduleID string) (int, error)
	CompleteJobRun(ctx context.Context, id string, status string, errorMessage *string, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded int) error
	// SucceedJobRun ends a job run that went well and saves the summary of its plugin run with it, so nobody ever reads a run as succeeded without its warnings.
	SucceedJobRun(ctx context.Context, id string, summary *plugin.RunSummary) error
	ReleaseExpiredClaims(ctx context.Context, expiry time.Duration) (int, error)
	// RenewJobRun says that the server running a job run is still there. It returns ErrJobRunNotActive when the run has ended.
	RenewJobRun(ctx context.Context, id string) error
	// RenewIngest says that whoever does a run from outside is still there. The first sign it sends of its own accord makes the run one that ends when they stop.
	RenewIngest(ctx context.Context, runID string, ownAccord bool) error
	// ForgetRemovedAssets clears what is kept of assets that runs removed too long ago to bring back. What people wrote has no clock.
	ForgetRemovedAssets(ctx context.Context) error
	// AbandonedJobRuns lists the runs whose server has not said for as long as expiry that it is still there, and those from outside of which nothing was heard for silentIngest.
	AbandonedJobRuns(ctx context.Context, expiry time.Duration) ([]string, error)
	// EndOldJobRun ends a run without a sign of life for a day, with its plugin run, and reports whether it was one. It tells nobody, as nobody waits for it any more.
	EndOldJobRun(ctx context.Context, id, reason string) (bool, error)
	CancelJobRun(ctx context.Context, id string) error
	MarkJobRunPhase(ctx context.Context, id, phase string) error
	MarkJobRunCertificate(ctx context.Context, id string) error

	// Asset-schedule associations
	LinkAssetsByMRN(ctx context.Context, scheduleID string, assetMRNs []string) error
	GetScheduleForAsset(ctx context.Context, assetID string) (*Schedule, error)
}

type SchedulePostgresRepository struct {
	db *pgxpool.Pool
}

func NewSchedulePostgresRepository(db *pgxpool.Pool) ScheduleRepository {
	return &SchedulePostgresRepository{db: db}
}

// validateCronExpression validates a cron expression and returns the next run time
func validateCronExpression(cronExpr string) (time.Time, error) {
	schedule, err := assetsignal.ParseCron(cronExpr)
	if err != nil {
		return time.Time{}, err
	}
	return schedule.Next(time.Now()), nil
}

// Schedule operations

func (r *SchedulePostgresRepository) CreateSchedule(ctx context.Context, schedule *Schedule) error {
	// Validate cron expression and calculate next run time if provided
	// Empty cron expression means manual-only pipeline
	if schedule.CronExpression != "" {
		nextRun, err := validateCronExpression(schedule.CronExpression)
		if err != nil {
			return ErrInvalidCronExpression
		}
		schedule.NextRunAt = &nextRun
	}

	configJSON, err := json.Marshal(schedule.Config)
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	ownerUserID, ownerTeamID := scheduleOwnerColumns(schedule)
	trustedFingerprint, trustedBy, trustedAt := certificateColumns(schedule)
	query := `
		INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, ingest_on_query, next_run_at, created_by, description, owner_user_id, owner_team_id, certificate_fingerprint, certificate_trusted_by, certificate_trusted_at, check_tables)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''), $11, $12, $13, $14, $15, $16)
		RETURNING id, created_at, updated_at`

	err = r.db.QueryRow(ctx, query,
		schedule.Name,
		schedule.PluginID,
		configJSON,
		schedule.CronExpression,
		schedule.Enabled,
		schedule.Queryable,
		schedule.IngestOnQuery,
		schedule.NextRunAt,
		schedule.CreatedBy,
		schedule.Description,
		ownerUserID,
		ownerTeamID,
		trustedFingerprint,
		trustedBy,
		trustedAt,
		schedule.SetCheckTables,
	).Scan(&schedule.ID, &schedule.CreatedAt, &schedule.UpdatedAt)

	if err != nil {
		if mapped := scheduleWriteError(err); mapped != err {
			return mapped
		}
		return fmt.Errorf("failed to create schedule: %w", err)
	}
	schedule.showChecks()

	return nil
}

// isUUID reports whether id can name a schedule or job run, whose ids are UUIDs, so a malformed id is reported as not found instead of reaching Postgres and failing there.
func isUUID(id string) bool {
	return uuid.Validate(id) == nil
}

func (r *SchedulePostgresRepository) GetSchedule(ctx context.Context, id string) (*Schedule, error) {
	if !isUUID(id) {
		return nil, ErrScheduleNotFound
	}
	schedule, err := scanSchedule(r.db.QueryRow(ctx, scheduleSelect+` WHERE s.id = $1`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrScheduleNotFound
		}
		return nil, fmt.Errorf("failed to get schedule: %w", err)
	}
	return schedule, nil
}

func (r *SchedulePostgresRepository) GetScheduleByName(ctx context.Context, name string) (*Schedule, error) {
	schedule, err := scanSchedule(r.db.QueryRow(ctx, scheduleSelect+` WHERE s.name = $1`, name))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrScheduleNotFound
		}
		return nil, fmt.Errorf("failed to get schedule: %w", err)
	}
	return schedule, nil
}

// scheduleSelect reads a schedule with what the pipeline pages show beside it: its owner's and creator's names, its latest run's status, how many assets it currently catalogs and, for a served source, whether its plugin is connected now. The asset count reads the checkpoints of the same baseline run staleness uses, so it agrees with what a run would remove. A served source's plugin ingests through the CLI rather than as a job Marmot schedules, so its last run is read from those runs instead.
const scheduleSelect = `
	SELECT
		s.id, s.name, s.plugin_id, s.config, s.cron_expression, s.enabled, s.queryable, s.ingest_on_query, s.check_tables,
		COALESCE(s.last_run_at, cli.started_at), s.next_run_at, s.managed_by, s.served_by_type, s.served_by_id, s.created_by, s.created_at, s.updated_at,
		s.description,
		CASE WHEN s.owner_user_id IS NOT NULL THEN 'user' WHEN s.owner_team_id IS NOT NULL THEN 'team' END,
		COALESCE(s.owner_user_id, s.owner_team_id)::text,
		COALESCE(owner_user.name, owner_team.name),
		COALESCE(lr.status, cli.status),
		COALESCE(ac.n, 0),
		COALESCE(sv.connected, false),
		COALESCE((
			SELECT e.served_tools -> s.name ->> 'no_queries' = 'true'
			FROM plugin_serve_enrolments e
			WHERE s.served_by_id IS NOT NULL AND s.name = ANY(e.sources)
			  AND e.principal_type = s.served_by_type AND e.principal_id = s.served_by_id
			ORDER BY e.created_at DESC
			LIMIT 1
		), false),
		(SELECT COALESCE(NULLIF(cu.name, ''), cu.username, '') FROM users cu WHERE cu.id::text = s.created_by),
		s.certificate_fingerprint, s.certificate_trusted_by, s.certificate_trusted_at
	FROM ingestion_schedules s
	LEFT JOIN users owner_user ON owner_user.id = s.owner_user_id
	LEFT JOIN teams owner_team ON owner_team.id = s.owner_team_id
	LEFT JOIN LATERAL (
		SELECT jr.status FROM ingestion_job_runs jr
		WHERE jr.schedule_id = s.id
		ORDER BY jr.created_at DESC
		LIMIT 1
	) lr ON true
	LEFT JOIN LATERAL (
		SELECT r.started_at,
		       CASE r.status WHEN 'completed' THEN 'succeeded' ELSE r.status END AS status
		FROM runs r
		WHERE s.served_by_id IS NOT NULL AND r.pipeline_name = s.name AND r.source_name = s.plugin_id
		ORDER BY r.started_at DESC
		LIMIT 1
	) cli ON true
	LEFT JOIN LATERAL (
		-- A session counts while some replica has heard from it within three sweeps, as for forwarding queries.
		SELECT true AS connected
		FROM plugin_serve_enrolments e
		JOIN plugin_serve_sessions ss ON ss.enrolment_id = e.id
		WHERE s.served_by_id IS NOT NULL
		  AND s.name = ANY(e.sources)
		  AND e.principal_type = s.served_by_type AND e.principal_id = s.served_by_id
		  AND e.expires_at > NOW()
		  AND ss.heartbeat_at > NOW() - INTERVAL '45 seconds'
		LIMIT 1
	) sv ON true
	LEFT JOIN LATERAL (
		SELECT count(*) AS n
		FROM run_checkpoints c
		JOIN assets a ON a.mrn = c.entity_mrn
		WHERE c.entity_type = 'asset' AND c.operation <> 'deleted'
		  AND c.run_id = (
			SELECT pr.id FROM runs pr
			WHERE pr.pipeline_name = s.name AND pr.source_name = s.plugin_id AND pr.status = 'completed'
			  AND EXISTS (SELECT 1 FROM run_checkpoints rc WHERE rc.run_id = pr.id)
			ORDER BY pr.completed_at DESC
			LIMIT 1
		  )
	) ac ON true`

func scanSchedule(row pgx.Row) (*Schedule, error) {
	schedule := &Schedule{}
	var configJSON []byte
	var createdByName, trustedFingerprint, trustedBy *string
	var trustedAt *time.Time
	if err := row.Scan(
		&schedule.ID,
		&schedule.Name,
		&schedule.PluginID,
		&configJSON,
		&schedule.CronExpression,
		&schedule.Enabled,
		&schedule.Queryable,
		&schedule.IngestOnQuery,
		&schedule.CheckTables,
		&schedule.LastRunAt,
		&schedule.NextRunAt,
		&schedule.ManagedBy,
		&schedule.ServedByType,
		&schedule.ServedByID,
		&schedule.CreatedBy,
		&schedule.CreatedAt,
		&schedule.UpdatedAt,
		&schedule.Description,
		&schedule.OwnerType,
		&schedule.OwnerID,
		&schedule.OwnerName,
		&schedule.LastRunStatus,
		&schedule.AssetCount,
		&schedule.ServingConnected,
		&schedule.PluginAnswersNone,
		&createdByName,
		&trustedFingerprint,
		&trustedBy,
		&trustedAt,
	); err != nil {
		return nil, err
	}
	schedule.showChecks()
	if createdByName != nil {
		schedule.CreatedByName = *createdByName
	}
	if err := json.Unmarshal(configJSON, &schedule.Config); err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if trustedFingerprint != nil {
		schedule.Certificate = &TrustedCertificate{Fingerprint: *trustedFingerprint, InUse: *trustedFingerprint == CertificateFingerprint(schedule.Config), TrustedAt: trustedAt}
		if trustedBy != nil {
			schedule.Certificate.TrustedBy = *trustedBy
		}
	}
	return schedule, nil
}

// scheduleOwnerColumns turns an owner type and id into the user and team columns, so the one-owner constraint is kept by construction.
func scheduleOwnerColumns(schedule *Schedule) (userID, teamID *string) {
	if schedule.OwnerID == nil || schedule.OwnerType == nil {
		return nil, nil
	}
	switch *schedule.OwnerType {
	case ScheduleOwnerUser:
		return schedule.OwnerID, nil
	case ScheduleOwnerTeam:
		return nil, schedule.OwnerID
	}
	return nil, nil
}

// scheduleWriteError maps the constraint errors a create or update can hit onto the errors callers check for.
func scheduleWriteError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			return ErrScheduleNameExists
		case "23503", "22P02":
			return ErrScheduleOwnerNotFound
		}
	}
	return err
}

func (r *SchedulePostgresRepository) UpdateSchedule(ctx context.Context, schedule *Schedule) error {
	// Validate cron expression if provided (empty means manual-only pipeline)
	var next *time.Time
	if schedule.CronExpression != "" {
		nextRun, err := validateCronExpression(schedule.CronExpression)
		if err != nil {
			return ErrInvalidCronExpression
		}
		next = &nextRun
	}

	configJSON, err := json.Marshal(schedule.Config)
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	ownerUserID, ownerTeamID := scheduleOwnerColumns(schedule)
	trustedFingerprint, trustedBy, trustedAt := certificateColumns(schedule)
	// What Marmot counted in the source's tables goes with the switch, and with the name it is kept under. What people said of a table is no pipeline's, whatever that is called
	query := `
		WITH before AS (SELECT name FROM ingestion_schedules WHERE id = $8),
		updated AS (
		UPDATE ingestion_schedules
		SET name = $1, plugin_id = $2, config = $3, cron_expression = $4::varchar, enabled = $5, queryable = $6, ingest_on_query = $7,
			description = NULLIF($9, ''), owner_user_id = $10, owner_team_id = $11, certificate_fingerprint = $12, certificate_trusted_by = $13, certificate_trusted_at = $14, check_tables = COALESCE($17::boolean, check_tables), updated_at = NOW(),
			next_run_at = CASE WHEN cron_expression = $4::varchar THEN next_run_at ELSE $16::timestamptz END
		WHERE id = $8 AND ($15::text IS NULL OR COALESCE(config->>'certificate_fingerprint', '') = $15)
		RETURNING name, updated_at, ` + ChecksTablesSQL + ` AS checked),
		forgotten AS (DELETE FROM asset_facts f USING before, updated WHERE f.kind <> 'refused' AND f.source = before.name AND (NOT updated.checked OR updated.name <> before.name)),
		unread AS (DELETE FROM asset_use u USING updated WHERE u.schedule_id = $8 AND NOT updated.checked)
		SELECT updated_at FROM updated`

	err = r.db.QueryRow(ctx, query,
		schedule.Name,
		schedule.PluginID,
		configJSON,
		schedule.CronExpression,
		schedule.Enabled,
		schedule.Queryable,
		schedule.IngestOnQuery,
		schedule.ID,
		schedule.Description,
		ownerUserID,
		ownerTeamID,
		trustedFingerprint,
		trustedBy,
		trustedAt,
		schedule.certificateBefore,
		next,
		schedule.SetCheckTables,
	).Scan(&schedule.UpdatedAt)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if _, missing := r.GetSchedule(ctx, schedule.ID); missing != nil {
				return missing
			}
			return ErrCertificateChanged
		}
		if mapped := scheduleWriteError(err); mapped != err {
			return mapped
		}
		return fmt.Errorf("failed to update schedule: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) DeleteSchedule(ctx context.Context, id string) error {
	if !isUUID(id) {
		return ErrScheduleNotFound
	}
	// What the pipeline's owner allowed community plugins goes with the pipeline, so a later pipeline given its name starts with nothing allowed. So does what Marmot counted in its tables.
	query := `
		WITH deleted AS (DELETE FROM ingestion_schedules WHERE id = $1 RETURNING id, name),
		cleared AS (DELETE FROM community_plugin_allowances WHERE pipeline_name IN (SELECT name FROM deleted)),
		forgotten AS (DELETE FROM asset_facts WHERE kind <> 'refused' AND source IN (SELECT name FROM deleted))
		SELECT id FROM deleted`

	var returnedID string
	err := r.db.QueryRow(ctx, query, id).Scan(&returnedID)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrScheduleNotFound
		}
		return fmt.Errorf("failed to delete schedule: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) ListSchedules(ctx context.Context, enabled *bool, limit, offset int) ([]*Schedule, int, error) {
	return r.SearchSchedules(ctx, ScheduleFilter{Enabled: enabled, Limit: limit, Offset: offset})
}

// SearchSchedules pages through schedules by name, filtered by name or plugin and by the status of each one's latest run.
func (r *SchedulePostgresRepository) SearchSchedules(ctx context.Context, filter ScheduleFilter) ([]*Schedule, int, error) {
	if !ValidScheduleStatusFilter(filter.Status) {
		return nil, 0, ErrInvalidJobStatus
	}

	var args []interface{}
	add := func(v interface{}) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	conditions := []string{}
	if filter.Enabled != nil {
		conditions = append(conditions, "s.enabled = "+add(*filter.Enabled))
	}
	if search := strings.TrimSpace(filter.Search); search != "" {
		pattern := add("%" + likeEscaper.Replace(search) + "%")
		conditions = append(conditions, "(s.name ILIKE "+pattern+" OR s.plugin_id ILIKE "+pattern+")")
	}
	switch filter.Status {
	case "":
	case ScheduleStatusNever:
		conditions = append(conditions, "NOT EXISTS (SELECT 1 FROM ingestion_job_runs jr WHERE jr.schedule_id = s.id)")
	case ScheduleStatusRunning:
		conditions = append(conditions, "lr.status = ANY("+add([]string{JobStatusPending, JobStatusClaimed, JobStatusRunning})+")")
	default:
		conditions = append(conditions, "lr.status = "+add(filter.Status))
	}
	order := "s.name"
	if by := filter.LooksAfter; by != nil {
		me := add(by.UserID)
		theirs := "s.owner_user_id::text = " + me + " OR s.owner_user_id IS NULL AND s.owner_team_id IS NULL AND s.created_by = " + me
		teams := "s.owner_team_id IN (SELECT tm.team_id FROM team_members tm WHERE tm.user_id::text = " + me + ")"
		mine := "(" + theirs + " OR " + teams
		if by.Unowned {
			mine += " OR s.owner_user_id IS NULL AND s.owner_team_id IS NULL"
		}
		conditions = append(conditions, mine+")")
		order = "CASE WHEN " + theirs + " THEN 0 WHEN s.owner_team_id IS NOT NULL THEN 1 ELSE 2 END, s.name"
	}
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}

	// The count needs the latest run only when filtering on it, so the common unfiltered count stays a plain scan.
	countQuery := `SELECT COUNT(*) FROM ingestion_schedules s`
	if filter.Status != "" && filter.Status != ScheduleStatusNever {
		countQuery += ` LEFT JOIN LATERAL (
			SELECT jr.status FROM ingestion_job_runs jr
			WHERE jr.schedule_id = s.id
			ORDER BY jr.created_at DESC
			LIMIT 1
		) lr ON true`
	}
	var total int
	if err := r.db.QueryRow(ctx, countQuery+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("failed to count schedules: %w", err)
	}

	limitArg := add(filter.Limit)
	offsetArg := add(filter.Offset)
	rows, err := r.db.Query(ctx, scheduleSelect+where+" ORDER BY "+order+" LIMIT "+limitArg+" OFFSET "+offsetArg, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list schedules: %w", err)
	}
	defer rows.Close()

	schedules := []*Schedule{}
	for rows.Next() {
		schedule, err := scanSchedule(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to scan schedule: %w", err)
		}
		schedules = append(schedules, schedule)
	}

	return schedules, total, rows.Err()
}

// CountSchedulesByPlugin counts the pipelines each plugin backs, so the plugin gallery can say how many are connected whatever page of pipelines is shown.
func (r *SchedulePostgresRepository) CountSchedulesByPlugin(ctx context.Context) (map[string]int, error) {
	rows, err := r.db.Query(ctx, `SELECT plugin_id, COUNT(*) FROM ingestion_schedules GROUP BY plugin_id`)
	if err != nil {
		return nil, fmt.Errorf("counting schedules by plugin: %w", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var pluginID string
		var n int
		if err := rows.Scan(&pluginID, &n); err != nil {
			return nil, fmt.Errorf("counting schedules by plugin: %w", err)
		}
		counts[pluginID] = n
	}
	return counts, rows.Err()
}

// ClaimServedSources records that each schedule's ServedByType/ServedByID serves the queryable source of its name from a plugin outside Marmot. The first principal to claim a free name owns it; later claims succeed only for that owner, or for the operator on a Run it already manages. The claims are all made or none are: if any name belongs to a pipeline someone else configured, ErrSourceOwned is returned and nothing is claimed.
func (r *SchedulePostgresRepository) ClaimServedSources(ctx context.Context, schedules []*Schedule) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		for _, schedule := range schedules {
			if err := claimServedSource(ctx, tx, schedule); err != nil {
				return err
			}
		}
		return nil
	})
}

func claimServedSource(ctx context.Context, tx pgx.Tx, schedule *Schedule) error {
	if schedule.ServedByType == nil || schedule.ServedByID == nil {
		return fmt.Errorf("claiming served source: no owner")
	}
	configJSON, err := json.Marshal(schedule.Config)
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	query := `
		INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, managed_by, served_by_type, served_by_id)
		VALUES ($1, $2, $3, '', true, $6, 'serve', $4, $5)
		ON CONFLICT (name) DO UPDATE SET
			plugin_id = EXCLUDED.plugin_id,
			config = EXCLUDED.config,
			queryable = EXCLUDED.queryable,
			served_by_type = EXCLUDED.served_by_type,
			served_by_id = EXCLUDED.served_by_id,
			updated_at = NOW()
		WHERE (ingestion_schedules.served_by_type = EXCLUDED.served_by_type AND ingestion_schedules.served_by_id = EXCLUDED.served_by_id)
		   OR (ingestion_schedules.managed_by = 'operator' AND ingestion_schedules.served_by_id IS NULL AND EXCLUDED.served_by_type = 'operator')
		RETURNING id, managed_by, created_at, updated_at`

	err = tx.QueryRow(ctx, query,
		schedule.Name,
		schedule.PluginID,
		configJSON,
		*schedule.ServedByType,
		*schedule.ServedByID,
		schedule.Queryable,
	).Scan(&schedule.ID, &schedule.ManagedBy, &schedule.CreatedAt, &schedule.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrSourceOwned, schedule.Name)
	}
	if err != nil {
		return fmt.Errorf("claiming served source: %w", err)
	}
	// Marmot checks no tables of a source served from elsewhere
	if _, err := tx.Exec(ctx, `DELETE FROM asset_facts WHERE kind <> 'refused' AND source = $1`, schedule.Name); err != nil {
		return fmt.Errorf("deleting what was measured of a source: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM asset_use WHERE schedule_id = $1`, schedule.ID); err != nil {
		return fmt.Errorf("deleting how much the tables of a source are used: %w", err)
	}
	return linkServedSourceAssets(ctx, tx, schedule)
}

// linkServedSourceAssets links a served source to the assets its pipeline's last completed run catalogued, as the scheduler does after each run of a pipeline Marmot runs itself. A serving plugin ingests through the CLI before it claims the source, and that run cannot link anything because the source does not exist yet, so without this the source would list no tables. Claims repeat at every re-enrolment, which keeps the links current with the latest run.
func linkServedSourceAssets(ctx context.Context, tx pgx.Tx, schedule *Schedule) error {
	_, err := tx.Exec(ctx, `
		WITH last_run AS (
			SELECT r.id
			FROM runs r
			WHERE r.pipeline_name = $2 AND r.source_name = $3 AND r.status = 'completed'
			  AND EXISTS (SELECT 1 FROM run_checkpoints c WHERE c.run_id = r.id)
			ORDER BY r.completed_at DESC
			LIMIT 1
		)
		INSERT INTO asset_schedules (asset_id, schedule_id)
		SELECT DISTINCT a.id, $1::uuid
		FROM run_checkpoints c
		JOIN last_run lr ON c.run_id = lr.id
		JOIN assets a ON a.mrn = c.entity_mrn
		WHERE c.entity_type = 'asset' AND c.operation <> $4
		ON CONFLICT (asset_id, schedule_id) DO UPDATE SET updated_at = NOW()`,
		schedule.ID, schedule.Name, schedule.PluginID, StatusDeleted)
	if err != nil {
		return fmt.Errorf("linking served source assets: %w", err)
	}
	return nil
}

// ReplaceScheduleConfig swaps a schedule's config only if it still equals previous, so a concurrent edit or another replica doing the same rewrite is never overwritten
func (r *SchedulePostgresRepository) ReplaceScheduleConfig(ctx context.Context, id string, previous, config map[string]interface{}) error {
	previousJSON, err := json.Marshal(previous)
	if err != nil {
		return fmt.Errorf("marshaling previous config: %w", err)
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	query := `
		UPDATE ingestion_schedules
		SET config = $1, updated_at = NOW()
		WHERE id = $2 AND config = $3::jsonb`

	if _, err := r.db.Exec(ctx, query, configJSON, id, previousJSON); err != nil {
		return fmt.Errorf("replacing schedule config: %w", err)
	}
	return nil
}

func (r *SchedulePostgresRepository) UpdateScheduleNextRun(ctx context.Context, id string, nextRunAt time.Time) error {
	query := `
		UPDATE ingestion_schedules
		SET next_run_at = $1, updated_at = NOW()
		WHERE id = $2
		RETURNING id`

	var returnedID string
	err := r.db.QueryRow(ctx, query, nextRunAt, id).Scan(&returnedID)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrScheduleNotFound
		}
		return fmt.Errorf("failed to update next run: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) UpdateScheduleLastRun(ctx context.Context, id string, lastRunAt time.Time) error {
	query := `
		UPDATE ingestion_schedules
		SET last_run_at = $1, updated_at = NOW()
		WHERE id = $2
		RETURNING id`

	var returnedID string
	err := r.db.QueryRow(ctx, query, lastRunAt, id).Scan(&returnedID)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrScheduleNotFound
		}
		return fmt.Errorf("failed to update last run: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) GetSchedulesDueForRun(ctx context.Context, limit int) ([]*Schedule, error) {
	query := `
		SELECT id, name, plugin_id, config, cron_expression, enabled, queryable, ingest_on_query, check_tables, last_run_at, next_run_at, managed_by, served_by_type, served_by_id, created_by, created_at, updated_at
		FROM ingestion_schedules
		WHERE enabled = true AND managed_by IS NULL AND cron_expression <> '' AND next_run_at IS NOT NULL AND next_run_at <= NOW()
		ORDER BY next_run_at
		LIMIT $1`

	rows, err := r.db.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to get schedules due for run: %w", err)
	}
	defer rows.Close()

	schedules := []*Schedule{}
	for rows.Next() {
		schedule := &Schedule{}
		var configJSON []byte
		err := rows.Scan(
			&schedule.ID,
			&schedule.Name,
			&schedule.PluginID,
			&configJSON,
			&schedule.CronExpression,
			&schedule.Enabled,
			&schedule.Queryable,
			&schedule.IngestOnQuery,
			&schedule.CheckTables,
			&schedule.LastRunAt,
			&schedule.NextRunAt,
			&schedule.ManagedBy,
			&schedule.ServedByType,
			&schedule.ServedByID,

			&schedule.CreatedBy,
			&schedule.CreatedAt,
			&schedule.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan schedule: %w", err)
		}
		if err := json.Unmarshal(configJSON, &schedule.Config); err != nil {
			return nil, fmt.Errorf("unmarshaling config: %w", err)
		}
		schedule.showChecks()
		schedules = append(schedules, schedule)
	}

	return schedules, nil
}

// ListQueryableSchedules pages through the sources that answer data
// queries, whether or not they also have a cron schedule. Search matches the
// source name or plugin, case-insensitively.
func (r *SchedulePostgresRepository) ListQueryableSchedules(ctx context.Context, search string, limit, offset int) ([]*Schedule, int, error) {
	pattern := "%" + likeEscaper.Replace(search) + "%"

	var total int
	if err := r.db.QueryRow(ctx, `
		SELECT COUNT(*) FROM ingestion_schedules
		WHERE queryable = true AND (name ILIKE $1 OR plugin_id ILIKE $1)`, pattern).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("failed to count queryable schedules: %w", err)
	}

	rows, err := r.db.Query(ctx, `
		SELECT id, name, plugin_id, config, cron_expression, enabled, queryable, ingest_on_query, check_tables, last_run_at, next_run_at, managed_by, served_by_type, served_by_id, created_by, created_at, updated_at
		FROM ingestion_schedules
		WHERE queryable = true AND (name ILIKE $1 OR plugin_id ILIKE $1)
		ORDER BY name
		LIMIT $2 OFFSET $3`, pattern, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list queryable schedules: %w", err)
	}
	defer rows.Close()

	schedules := []*Schedule{}
	for rows.Next() {
		schedule := &Schedule{}
		var configJSON []byte
		if err := rows.Scan(
			&schedule.ID,
			&schedule.Name,
			&schedule.PluginID,
			&configJSON,
			&schedule.CronExpression,
			&schedule.Enabled,
			&schedule.Queryable,
			&schedule.IngestOnQuery,
			&schedule.CheckTables,
			&schedule.LastRunAt,
			&schedule.NextRunAt,
			&schedule.ManagedBy,
			&schedule.ServedByType,
			&schedule.ServedByID,
			&schedule.CreatedBy,
			&schedule.CreatedAt,
			&schedule.UpdatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan schedule: %w", err)
		}
		if err := json.Unmarshal(configJSON, &schedule.Config); err != nil {
			return nil, 0, fmt.Errorf("unmarshaling config: %w", err)
		}
		schedule.showChecks()
		schedules = append(schedules, schedule)
	}

	return schedules, total, rows.Err()
}

// likeEscaper makes user input literal inside an ILIKE pattern.
var likeEscaper = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

// Job run operations

// goingJobRun holds for a run that may still write to the catalog: one that has not ended, or was cancelled while it wrote and finishes that. jr is the job run and pr its plugin run.
const goingJobRun = `(jr.status IN ('pending', 'claimed', 'running') OR (jr.status = 'cancelled' AND jr.writing_at IS NOT NULL AND pr.status = 'running'))`

// CreateJobRun returns ErrJobRunGoing when another run of the same pipeline is still going. Of two at once, the older view of the source would remove what the newer one has just added.
func (r *SchedulePostgresRepository) CreateJobRun(ctx context.Context, run *JobRun) error {
	if !ValidJobStatus(run.Status) {
		return ErrInvalidJobStatus
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("creating job run: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if run.ScheduleID != nil {
		// Two servers asking at the same moment take turns.
		var id string
		err := tx.QueryRow(ctx, `SELECT id FROM ingestion_schedules WHERE id = $1 FOR NO KEY UPDATE`, *run.ScheduleID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrScheduleNotFound
		}
		if err != nil {
			return fmt.Errorf("locking schedule: %w", err)
		}
		var going bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM ingestion_job_runs jr LEFT JOIN runs pr ON pr.id = jr.plugin_run_id
				WHERE jr.schedule_id = $1 AND `+goingJobRun+`)`, *run.ScheduleID).Scan(&going); err != nil {
			return fmt.Errorf("looking for a run that is still going: %w", err)
		}
		if going {
			return ErrJobRunGoing
		}
	}

	query := `
		INSERT INTO ingestion_job_runs (schedule_id, status, created_by, pipeline_name, source_name, plugin_run_id, started_at)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), $6, $7)
		RETURNING id, created_at, updated_at`

	err = tx.QueryRow(ctx, query, run.ScheduleID, run.Status, run.CreatedBy, run.PipelineName, run.SourceName, run.PluginRunID, run.StartedAt).Scan(
		&run.ID,
		&run.CreatedAt,
		&run.UpdatedAt,
	)

	if err != nil {
		return fmt.Errorf("failed to create job run: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("failed to create job run: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) GetJobRun(ctx context.Context, id string) (*JobRun, error) {
	if !isUUID(id) {
		return nil, ErrJobRunNotFound
	}
	query := `
		SELECT
			jr.id, jr.schedule_id, jr.plugin_run_id, jr.status, jr.claimed_by, jr.claimed_at, jr.started_at, jr.finished_at,
			jr.log, jr.error_message, jr.assets_created, jr.assets_updated, jr.assets_deleted,
			jr.lineage_created, jr.documentation_added, jr.created_at, jr.updated_at,
			jr.connecting_at, jr.extracting_at, jr.writing_at,
			COALESCE(jr.pipeline_name, s.name, 'Manual Run') as pipeline_name,
			COALESCE(jr.source_name, s.plugin_id, '') as source_name,
			COALESCE(s.config, '{}'::jsonb) as config,
			COALESCE(jr.created_by, u.username, '') as created_by,
			pr.summary->'warnings' as warnings,
			COALESCE((pr.summary->'found_nothing') = 'true', false) as found_nothing,
			pr.summary->'missing' as missing,
			jr.certificate_not_trusted,
			COALESCE(pr.config->>'audience', '') <> '' as used_identity
		FROM ingestion_job_runs jr
		LEFT JOIN runs pr ON pr.id = jr.plugin_run_id
		LEFT JOIN ingestion_schedules s ON jr.schedule_id = s.id
		LEFT JOIN users u ON s.created_by = u.id::text
		WHERE jr.id = $1`

	run := &JobRun{}
	var configJSON []byte
	var usedIdentity bool
	err := r.db.QueryRow(ctx, query, id).Scan(
		&run.ID,
		&run.ScheduleID,
		&run.PluginRunID,
		&run.Status,
		&run.ClaimedBy,
		&run.ClaimedAt,
		&run.StartedAt,
		&run.FinishedAt,
		&run.Log,
		&run.ErrorMessage,
		&run.AssetsCreated,
		&run.AssetsUpdated,
		&run.AssetsDeleted,
		&run.LineageCreated,
		&run.DocumentationAdded,
		&run.CreatedAt,
		&run.UpdatedAt,
		&run.ConnectingAt,
		&run.ExtractingAt,
		&run.WritingAt,
		&run.PipelineName,
		&run.SourceName,
		&configJSON,
		&run.CreatedBy,
		&run.Warnings,
		&run.FoundNothing,
		&run.Missing,
		&run.CertificateNotTrusted,
		&usedIdentity,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrJobRunNotFound
		}
		return nil, fmt.Errorf("failed to get job run: %w", err)
	}

	// Set RunID same as ID for now
	run.RunID = run.ID
	run.markIdentityRefused(usedIdentity)

	// Unmarshal config
	if err := json.Unmarshal(configJSON, &run.Config); err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	// Mask sensitive fields in config
	r.maskJobRunConfig(run)

	return run, nil
}

func (r *SchedulePostgresRepository) UpdateJobRun(ctx context.Context, run *JobRun) error {
	if !ValidJobStatus(run.Status) {
		return ErrInvalidJobStatus
	}

	query := `
		UPDATE ingestion_job_runs
		SET status = $1, claimed_by = $2, claimed_at = $3, started_at = $4, finished_at = $5,
			log = $6, error_message = $7, assets_created = $8, assets_updated = $9, assets_deleted = $10,
			lineage_created = $11, documentation_added = $12, updated_at = NOW()
		WHERE id = $13
		RETURNING updated_at`

	err := r.db.QueryRow(ctx, query,
		run.Status,
		run.ClaimedBy,
		run.ClaimedAt,
		run.StartedAt,
		run.FinishedAt,
		run.Log,
		run.ErrorMessage,
		run.AssetsCreated,
		run.AssetsUpdated,
		run.AssetsDeleted,
		run.LineageCreated,
		run.DocumentationAdded,
		run.ID,
	).Scan(&run.UpdatedAt)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrJobRunNotFound
		}
		return fmt.Errorf("failed to update job run: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) ListJobRuns(ctx context.Context, scheduleID *string, status *string, limit, offset int) ([]*JobRun, int, error) {
	// Build dynamic query based on filters
	var countQuery string
	var listQuery string
	var countArgs []interface{}
	var listArgs []interface{}
	argPos := 1

	if scheduleID != nil && !isUUID(*scheduleID) {
		return nil, 0, ErrInvalidScheduleID
	}

	whereConditions := []string{}
	if scheduleID != nil {
		whereConditions = append(whereConditions, fmt.Sprintf("jr.schedule_id = $%d", argPos))
		countArgs = append(countArgs, *scheduleID)
		listArgs = append(listArgs, *scheduleID)
		argPos++
	}
	if status != nil {
		statuses := strings.Split(*status, ",")
		for _, s := range statuses {
			if !ValidJobStatus(strings.TrimSpace(s)) {
				return nil, 0, ErrInvalidJobStatus
			}
		}
		whereConditions = append(whereConditions, fmt.Sprintf("jr.status = ANY($%d)", argPos))
		countArgs = append(countArgs, statuses)
		listArgs = append(listArgs, statuses)
		argPos++
	}

	whereClause := ""
	if len(whereConditions) > 0 {
		whereClause = "WHERE " + whereConditions[0]
		for i := 1; i < len(whereConditions); i++ {
			whereClause += " AND " + whereConditions[i]
		}
	}

	countQuery = fmt.Sprintf("SELECT COUNT(*) FROM ingestion_job_runs jr %s", whereClause)
	listQuery = fmt.Sprintf(`
		SELECT
			jr.id, jr.schedule_id, jr.plugin_run_id, jr.status, jr.claimed_by, jr.claimed_at, jr.started_at, jr.finished_at,
			jr.log, jr.error_message, jr.assets_created, jr.assets_updated, jr.assets_deleted,
			jr.lineage_created, jr.documentation_added, jr.created_at, jr.updated_at,
			jr.connecting_at, jr.extracting_at, jr.writing_at,
			COALESCE(jr.pipeline_name, s.name, 'Manual Run') as pipeline_name,
			COALESCE(jr.source_name, s.plugin_id, '') as source_name,
			COALESCE(s.config, '{}'::jsonb) as config,
			COALESCE(jr.created_by, u.username, '') as created_by,
			pr.summary->'warnings' as warnings,
			COALESCE((pr.summary->'found_nothing') = 'true', false) as found_nothing,
			pr.summary->'missing' as missing,
			jr.certificate_not_trusted,
			COALESCE(pr.config->>'audience', '') <> '' as used_identity
		FROM ingestion_job_runs jr
		LEFT JOIN runs pr ON pr.id = jr.plugin_run_id
		LEFT JOIN ingestion_schedules s ON jr.schedule_id = s.id
		LEFT JOIN users u ON s.created_by = u.id::text
		%s
		ORDER BY jr.created_at DESC
		LIMIT $%d OFFSET $%d`, whereClause, argPos, argPos+1)

	// Get total count
	var total int
	err := r.db.QueryRow(ctx, countQuery, countArgs...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count job runs: %w", err)
	}

	// Get list
	listArgs = append(listArgs, limit, offset)
	rows, err := r.db.Query(ctx, listQuery, listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list job runs: %w", err)
	}
	defer rows.Close()

	runs := []*JobRun{}
	for rows.Next() {
		run := &JobRun{}
		var configJSON []byte
		var usedIdentity bool
		err := rows.Scan(
			&run.ID,
			&run.ScheduleID,
			&run.PluginRunID,
			&run.Status,
			&run.ClaimedBy,
			&run.ClaimedAt,
			&run.StartedAt,
			&run.FinishedAt,
			&run.Log,
			&run.ErrorMessage,
			&run.AssetsCreated,
			&run.AssetsUpdated,
			&run.AssetsDeleted,
			&run.LineageCreated,
			&run.DocumentationAdded,
			&run.CreatedAt,
			&run.UpdatedAt,
			&run.ConnectingAt,
			&run.ExtractingAt,
			&run.WritingAt,
			&run.PipelineName,
			&run.SourceName,
			&configJSON,
			&run.CreatedBy,
			&run.Warnings,
			&run.FoundNothing,
			&run.Missing,
			&run.CertificateNotTrusted,
			&usedIdentity,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to scan job run: %w", err)
		}

		// Set RunID same as ID for now
		run.RunID = run.ID
		run.markIdentityRefused(usedIdentity)

		// Unmarshal config
		if err := json.Unmarshal(configJSON, &run.Config); err != nil {
			return nil, 0, fmt.Errorf("unmarshaling config: %w", err)
		}

		// Mask sensitive fields in config
		r.maskJobRunConfig(run)

		runs = append(runs, run)
	}

	return runs, total, nil
}

func (r *SchedulePostgresRepository) ClaimJobRun(ctx context.Context, id, workerID string) (*JobRun, error) {
	// Attempt to claim the job using UPDATE...RETURNING, then fetch full details
	updateQuery := `
		UPDATE ingestion_job_runs
		SET status = $1, claimed_by = $2, claimed_at = NOW(), updated_at = NOW()
		WHERE id = $3 AND status = $4
		RETURNING id`

	var runID string
	err := r.db.QueryRow(ctx, updateQuery, JobStatusClaimed, workerID, id, JobStatusPending).Scan(&runID)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrJobRunNotClaimable
		}
		return nil, fmt.Errorf("failed to claim job run: %w", err)
	}

	// Now fetch the full run with joined data
	return r.GetJobRun(ctx, runID)
}

// StartJobRun moves a pending or claimed run to running, and returns ErrJobRunNotActive when it was cancelled or finished first, so a cancel is never overwritten.
func (r *SchedulePostgresRepository) StartJobRun(ctx context.Context, id string) error {
	if !isUUID(id) {
		return ErrJobRunNotFound
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE ingestion_job_runs
		SET status = $1, started_at = NOW(), updated_at = NOW()
		WHERE id = $2 AND status IN ($3, $4)`,
		JobStatusRunning, id, JobStatusPending, JobStatusClaimed)
	if err != nil {
		return fmt.Errorf("failed to start job run: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return r.inactiveOrMissing(ctx, id)
	}
	return nil
}

// BeginJobRunWrite records that a running run is writing to the catalog, and returns ErrJobRunNotActive when it was cancelled first; the status check and the timestamp are one statement, so a cancel either stops the write or sees it.
func (r *SchedulePostgresRepository) BeginJobRunWrite(ctx context.Context, id string) error {
	if !isUUID(id) {
		return ErrJobRunNotFound
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE ingestion_job_runs
		SET writing_at = COALESCE(writing_at, NOW()), updated_at = NOW()
		WHERE id = $1 AND status = $2`, id, JobStatusRunning)
	if err != nil {
		return fmt.Errorf("marking job run writing: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return r.inactiveOrMissing(ctx, id)
	}
	return nil
}

// CountJobRunsWriting counts the schedule's runs that began writing to the catalog and whose plugin run has not finished, which the worker finishes only after its last write.
func (r *SchedulePostgresRepository) CountJobRunsWriting(ctx context.Context, scheduleID string) (int, error) {
	if !isUUID(scheduleID) {
		return 0, nil
	}
	var n int
	err := r.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM ingestion_job_runs jr
		JOIN runs pr ON pr.id = jr.plugin_run_id
		WHERE jr.schedule_id = $1 AND jr.writing_at IS NOT NULL AND pr.status = $2`,
		scheduleID, string(plugin.StatusRunning)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting job runs writing: %w", err)
	}
	return n, nil
}

// inactiveOrMissing explains why a conditional transition changed no row: ErrJobRunNotFound when the run is gone, ErrJobRunNotActive when it was cancelled or finished.
func (r *SchedulePostgresRepository) inactiveOrMissing(ctx context.Context, id string) error {
	var exists bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ingestion_job_runs WHERE id = $1)`, id).Scan(&exists); err != nil {
		return fmt.Errorf("checking job run: %w", err)
	}
	if !exists {
		return ErrJobRunNotFound
	}
	return ErrJobRunNotActive
}

func (r *SchedulePostgresRepository) UpdateJobRunStatus(ctx context.Context, id, status string) error {
	if !ValidJobStatus(status) {
		return ErrInvalidJobStatus
	}

	query := `
		UPDATE ingestion_job_runs
		SET status = $1, updated_at = NOW()
		WHERE id = $2
		RETURNING id`

	var returnedID string
	err := r.db.QueryRow(ctx, query, status, id).Scan(&returnedID)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrJobRunNotFound
		}
		return fmt.Errorf("failed to update job run status: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) SetJobRunPluginRunID(ctx context.Context, jobRunID, pluginRunID string) error {
	query := `
		UPDATE ingestion_job_runs
		SET plugin_run_id = $1, updated_at = NOW()
		WHERE id = $2
		RETURNING id`

	var returnedID string
	err := r.db.QueryRow(ctx, query, pluginRunID, jobRunID).Scan(&returnedID)
	if err != nil {
		return fmt.Errorf("setting plugin run ID: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) GetJobRunByPluginRunID(ctx context.Context, pluginRunID string) (*JobRun, error) {
	query := `
		SELECT
			jr.id, jr.schedule_id, jr.plugin_run_id, jr.status, jr.claimed_by, jr.claimed_at, jr.started_at, jr.finished_at,
			jr.log, jr.error_message, jr.assets_created, jr.assets_updated, jr.assets_deleted,
			jr.lineage_created, jr.documentation_added, jr.created_at, jr.updated_at,
			jr.connecting_at, jr.extracting_at, jr.writing_at,
			COALESCE(jr.pipeline_name, s.name, 'Manual Run') as pipeline_name,
			COALESCE(jr.source_name, s.plugin_id, '') as source_name,
			COALESCE(s.config, '{}'::jsonb) as config,
			COALESCE(jr.created_by, u.username, '') as created_by,
			pr.summary->'warnings' as warnings,
			COALESCE((pr.summary->'found_nothing') = 'true', false) as found_nothing,
			pr.summary->'missing' as missing,
			jr.certificate_not_trusted,
			COALESCE(pr.config->>'audience', '') <> '' as used_identity
		FROM ingestion_job_runs jr
		LEFT JOIN runs pr ON pr.id = jr.plugin_run_id
		LEFT JOIN ingestion_schedules s ON jr.schedule_id = s.id
		LEFT JOIN users u ON s.created_by = u.id::text
		WHERE jr.plugin_run_id = $1`

	run := &JobRun{}
	var configJSON []byte
	var usedIdentity bool
	err := r.db.QueryRow(ctx, query, pluginRunID).Scan(
		&run.ID,
		&run.ScheduleID,
		&run.PluginRunID,
		&run.Status,
		&run.ClaimedBy,
		&run.ClaimedAt,
		&run.StartedAt,
		&run.FinishedAt,
		&run.Log,
		&run.ErrorMessage,
		&run.AssetsCreated,
		&run.AssetsUpdated,
		&run.AssetsDeleted,
		&run.LineageCreated,
		&run.DocumentationAdded,
		&run.CreatedAt,
		&run.UpdatedAt,
		&run.ConnectingAt,
		&run.ExtractingAt,
		&run.WritingAt,
		&run.PipelineName,
		&run.SourceName,
		&configJSON,
		&run.CreatedBy,
		&run.Warnings,
		&run.FoundNothing,
		&run.Missing,
		&run.CertificateNotTrusted,
		&usedIdentity,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrJobRunNotFound
		}
		return nil, fmt.Errorf("failed to get job run by plugin run ID: %w", err)
	}

	run.RunID = run.ID
	run.markIdentityRefused(usedIdentity)

	if err := json.Unmarshal(configJSON, &run.Config); err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	r.maskJobRunConfig(run)

	return run, nil
}

func (r *SchedulePostgresRepository) UpdateJobRunProgress(ctx context.Context, id string, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded int) error {
	query := `
		UPDATE ingestion_job_runs
		SET assets_created = $1, assets_updated = $2, assets_deleted = $3,
			lineage_created = $4, documentation_added = $5, updated_at = NOW()
		WHERE id = $6
		RETURNING id`

	var returnedID string
	err := r.db.QueryRow(ctx, query,
		assetsCreated,
		assetsUpdated,
		assetsDeleted,
		lineageCreated,
		documentationAdded,
		id,
	).Scan(&returnedID)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrJobRunNotFound
		}
		return fmt.Errorf("failed to update job run progress: %w", err)
	}

	return nil
}

func (r *SchedulePostgresRepository) CompleteJobRun(ctx context.Context, id string, status string, errorMessage *string, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded int) error {
	if status != JobStatusSucceeded && status != JobStatusFailed {
		return ErrInvalidJobStatus
	}
	return r.endJobRun(ctx, id, status, errorMessage, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded, nil)
}

func (r *SchedulePostgresRepository) SucceedJobRun(ctx context.Context, id string, summary *plugin.RunSummary) error {
	saved, err := json.Marshal(summary)
	if err != nil {
		return fmt.Errorf("marshaling summary: %w", err)
	}
	return r.endJobRun(ctx, id, JobStatusSucceeded, nil, summary.AssetsCreated, summary.AssetsUpdated, summary.AssetsDeleted, summary.LineageCreated, summary.DocumentationAdded, saved)
}

func (r *SchedulePostgresRepository) endJobRun(ctx context.Context, id string, status string, errorMessage *string, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded int, summary []byte) error {
	query := `
		WITH ended AS (
			UPDATE ingestion_job_runs
			SET status = $1, finished_at = NOW(), error_message = $2,
				assets_created = $3, assets_updated = $4, assets_deleted = $5,
				lineage_created = $6, documentation_added = $7, updated_at = NOW()
			WHERE id = $8 AND status IN ($9, $10, $11)
			RETURNING id, schedule_id, plugin_run_id
		), summed AS (
			UPDATE runs SET summary = $12::jsonb || CASE WHEN runs.summary ? 'missing' THEN jsonb_build_object('missing', runs.summary->'missing') ELSE '{}' END FROM ended WHERE runs.id = ended.plugin_run_id AND $12::jsonb IS NOT NULL
		)
		SELECT id, schedule_id FROM ended`

	var returnedID string
	var scheduleID *string
	err := r.db.QueryRow(ctx, query,
		status,
		errorMessage,
		assetsCreated,
		assetsUpdated,
		assetsDeleted,
		lineageCreated,
		documentationAdded,
		id,
		JobStatusPending, JobStatusClaimed, JobStatusRunning,
		summary,
	).Scan(&returnedID, &scheduleID)

	if err != nil {
		// Only an unfinished run can finish, so a cancel that landed first stands.
		if errors.Is(err, pgx.ErrNoRows) {
			return r.inactiveOrMissing(ctx, id)
		}
		return fmt.Errorf("failed to complete job run: %w", err)
	}

	if scheduleID != nil {
		updateScheduleQuery := `
			UPDATE ingestion_schedules
			SET last_run_at = NOW(), updated_at = NOW()
			WHERE id = $1`

		_, err := r.db.Exec(ctx, updateScheduleQuery, *scheduleID)
		if err != nil {
			return fmt.Errorf("failed to update schedule last_run_at: %w", err)
		}
	}

	return nil
}

func (r *SchedulePostgresRepository) ReleaseExpiredClaims(ctx context.Context, expiry time.Duration) (int, error) {
	expiryTime := time.Now().Add(-expiry)
	query := `
		UPDATE ingestion_job_runs
		SET status = $1, claimed_by = NULL, claimed_at = NULL, updated_at = NOW()
		WHERE status = $2 AND claimed_at < $3`

	result, err := r.db.Exec(ctx, query, JobStatusPending, JobStatusClaimed, expiryTime)
	if err != nil {
		return 0, fmt.Errorf("failed to release expired claims: %w", err)
	}

	return int(result.RowsAffected()), nil
}

func (r *SchedulePostgresRepository) RenewJobRun(ctx context.Context, id string) error {
	// One that is cancelled may still be writing.
	tag, err := r.db.Exec(ctx, `UPDATE ingestion_job_runs SET updated_at = NOW() WHERE id = $1 AND status IN ('running', 'cancelled')`, id)
	if err != nil {
		return fmt.Errorf("renewing job run: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return r.inactiveOrMissing(ctx, id)
	}
	return nil
}

// ingestWorker names the worker of a run that marmot ingest does and gives signs of.
const ingestWorker = "marmot ingest"

// silentIngest is how long nothing may be heard of a run from outside. It is longer than a server's, as nothing waits for such a run and a laptop may nap or Marmot restart meanwhile.
const silentIngest = 15 * time.Minute

func (r *SchedulePostgresRepository) RenewIngest(ctx context.Context, runID string, ownAccord bool) error {
	var id string
	var going bool
	err := r.db.QueryRow(ctx, `
		SELECT jr.id::text, pr.status = 'running' FROM ingestion_job_runs jr JOIN runs pr ON pr.id = jr.plugin_run_id
		WHERE pr.run_id = $1 AND jr.schedule_id IS NULL`, runID).Scan(&id, &going)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrJobRunNotFound
	}
	if err != nil {
		return fmt.Errorf("finding a run to renew: %w", err)
	}
	if !going {
		return ErrJobRunNotActive
	}
	if ownAccord {
		if _, err := r.db.Exec(ctx, `UPDATE ingestion_job_runs SET claimed_by = $2 WHERE id = $1 AND claimed_by IS NULL`, id, ingestWorker); err != nil {
			return fmt.Errorf("renewing a run from outside: %w", err)
		}
	}
	return r.RenewJobRun(ctx, id)
}

func (r *SchedulePostgresRepository) ForgetRemovedAssets(ctx context.Context) error {
	if _, err := r.db.Exec(ctx, `WITH away AS (SELECT asset_id FROM removed_rows WHERE table_name = 'removed_assets'),
		lineage AS (DELETE FROM removed_lineage WHERE removed_at < NOW() - `+asset.KeptAfterRemoval+` AND NOT EXISTS (SELECT 1 FROM away WHERE asset_id IN (source_id, target_id)))
		DELETE FROM removed_assets r WHERE removed_at < NOW() - `+asset.KeptAfterRemoval+` AND NOT EXISTS (SELECT 1 FROM away WHERE away.asset_id = r.asset_id)`); err != nil {
		return fmt.Errorf("forgetting removed assets: %w", err)
	}
	return nil
}

// AbandonedJobRuns also lists the runs from outside, which have no schedule and hold up no other. One that never gave a sign, such as an older CLI's or a script's, may go on for as long as it likes.
func (r *SchedulePostgresRepository) AbandonedJobRuns(ctx context.Context, expiry time.Duration) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT jr.id::text FROM ingestion_job_runs jr LEFT JOIN runs pr ON pr.id = jr.plugin_run_id
		WHERE jr.status IN ('running', 'cancelled') AND CASE
			WHEN jr.schedule_id IS NOT NULL THEN `+goingJobRun+` AND jr.updated_at < NOW() - make_interval(secs => $1)
			ELSE jr.claimed_by IS NOT NULL AND (jr.status = 'running' OR pr.status = 'running') AND jr.updated_at < NOW() - make_interval(secs => $2)
		END`, expiry.Seconds(), silentIngest.Seconds())
	if err != nil {
		return nil, fmt.Errorf("listing abandoned job runs: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing abandoned job runs: %w", err)
	}
	return ids, nil
}

func (r *SchedulePostgresRepository) EndOldJobRun(ctx context.Context, id, reason string) (bool, error) {
	var old bool
	// One that was cancelled stays so, and only its plugin run is left to end. That one ends now, as the next run looks for what ended after the last that went well.
	err := r.db.QueryRow(ctx, `
		WITH old AS (
			UPDATE ingestion_job_runs
			SET status = CASE status WHEN 'cancelled' THEN status ELSE 'failed' END,
				error_message = CASE status WHEN 'cancelled' THEN error_message ELSE $2 END,
				finished_at = COALESCE(finished_at, updated_at), updated_at = NOW()
			WHERE id = $1 AND status IN ('running', 'cancelled') AND updated_at < NOW() - INTERVAL '1 day'
			RETURNING plugin_run_id, status, error_message
		), ended AS (
			UPDATE runs SET status = old.status, completed_at = NOW(), error_message = old.error_message
			FROM old WHERE runs.id = old.plugin_run_id AND runs.status = 'running'
		)
		SELECT EXISTS (SELECT 1 FROM old)`, id, reason).Scan(&old)
	if err != nil {
		return false, fmt.Errorf("ending an old job run: %w", err)
	}
	return old, nil
}

func (r *SchedulePostgresRepository) CancelJobRun(ctx context.Context, id string) error {
	if !isUUID(id) {
		return ErrJobRunNotFound
	}
	query := `
		UPDATE ingestion_job_runs
		SET status = $1, finished_at = NOW(), updated_at = NOW()
		WHERE id = $2 AND status IN ($3, $4, $5)
		RETURNING id`

	var returnedID string
	err := r.db.QueryRow(ctx, query, JobStatusCancelled, id, JobStatusPending, JobStatusClaimed, JobStatusRunning).Scan(&returnedID)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrJobRunNotFound
		}
		return fmt.Errorf("failed to cancel job run: %w", err)
	}

	return nil
}

// Run phases a worker records as it reaches them.
const (
	JobPhaseConnecting = "connecting"
	JobPhaseExtracting = "extracting"
	JobPhaseWriting    = "writing"
)

// MarkJobRunPhase records when a run reached a phase. Only the first time counts, so a retried step does not move the phase later than it began.
func (r *SchedulePostgresRepository) MarkJobRunPhase(ctx context.Context, id, phase string) error {
	var column string
	switch phase {
	case JobPhaseConnecting:
		column = "connecting_at"
	case JobPhaseExtracting:
		column = "extracting_at"
	case JobPhaseWriting:
		column = "writing_at"
	default:
		return fmt.Errorf("unknown job run phase %q", phase)
	}
	query := `UPDATE ingestion_job_runs SET ` + column + ` = COALESCE(` + column + `, NOW()), updated_at = NOW() WHERE id = $1`
	tag, err := r.db.Exec(ctx, query, id)
	if err != nil {
		return fmt.Errorf("marking job run phase: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrJobRunNotFound
	}
	return nil
}

// UpsertSchedule creates or updates a schedule that an external manager, such as the Kubernetes operator, owns. It only ever updates a schedule already owned by the same manager: a pipeline someone created in Marmot, or one another manager owns, keeps its config and the call returns ErrScheduleNameExists, so a Run named after it cannot take it over.
func (r *SchedulePostgresRepository) UpsertSchedule(ctx context.Context, schedule *Schedule) error {
	if schedule.ManagedBy == nil || *schedule.ManagedBy == "" {
		return fmt.Errorf("upserting schedule: no manager")
	}
	if schedule.CronExpression != "" {
		nextRun, err := validateCronExpression(schedule.CronExpression)
		if err != nil {
			return ErrInvalidCronExpression
		}
		schedule.NextRunAt = &nextRun
	}

	configJSON, err := json.Marshal(schedule.Config)
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	trustedFingerprint, trustedBy, trustedAt := certificateColumns(schedule)
	query := `
		INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, next_run_at, managed_by, created_by, certificate_fingerprint, certificate_trusted_by, certificate_trusted_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (name) DO UPDATE SET
			plugin_id = EXCLUDED.plugin_id,
			config = EXCLUDED.config,
			cron_expression = EXCLUDED.cron_expression,
			enabled = EXCLUDED.enabled,
			next_run_at = EXCLUDED.next_run_at,
			certificate_fingerprint = EXCLUDED.certificate_fingerprint,
			certificate_trusted_by = EXCLUDED.certificate_trusted_by,
			certificate_trusted_at = EXCLUDED.certificate_trusted_at,
			updated_at = NOW()
		WHERE ingestion_schedules.managed_by = EXCLUDED.managed_by
		RETURNING id, managed_by, created_at, updated_at`

	err = r.db.QueryRow(ctx, query,
		schedule.Name,
		schedule.PluginID,
		configJSON,
		schedule.CronExpression,
		schedule.Enabled,
		schedule.NextRunAt,
		schedule.ManagedBy,
		schedule.CreatedBy,
		trustedFingerprint,
		trustedBy,
		trustedAt,
	).Scan(&schedule.ID, &schedule.ManagedBy, &schedule.CreatedAt, &schedule.UpdatedAt)

	if errors.Is(err, pgx.ErrNoRows) {
		return ErrScheduleNameExists
	}
	if err != nil {
		return fmt.Errorf("failed to upsert schedule: %w", err)
	}

	return nil
}

// maskJobRunConfig masks sensitive fields in a job run's config, dropping the config entirely when the plugin's spec is unknown, as MaskScheduleConfig does, since without the spec there is no telling which fields are secret
func (r *SchedulePostgresRepository) maskJobRunConfig(run *JobRun) {
	if len(run.Config) == 0 {
		return
	}
	// SourceName holds the plugin id for job runs.
	run.Config = plugin.MaskConfigForPlugin(run.SourceName, run.Config)
}

// LinkAssetsByMRN links assets (identified by MRN) to a schedule.
// Resolves MRNs to asset IDs and upserts into asset_schedules table.
func (r *SchedulePostgresRepository) LinkAssetsByMRN(ctx context.Context, scheduleID string, assetMRNs []string) error {
	if len(assetMRNs) == 0 {
		return nil
	}

	query := `
		INSERT INTO asset_schedules (asset_id, schedule_id)
		SELECT a.id, $1::uuid
		FROM assets a
		WHERE a.mrn IN (SELECT marmot_resolve_asset_mrn(m) FROM unnest($2::text[]) AS m)
		ON CONFLICT (asset_id, schedule_id) DO UPDATE SET updated_at = NOW()`

	_, err := r.db.Exec(ctx, query, scheduleID, assetMRNs)
	if err != nil {
		return fmt.Errorf("linking assets to schedule: %w", err)
	}

	return nil
}

// GetScheduleForAsset returns the most recently linked schedule for an asset.
// Returns ErrScheduleNotFound if no schedule is associated with the asset.
func (r *SchedulePostgresRepository) GetScheduleForAsset(ctx context.Context, assetID string) (*Schedule, error) {
	query := `
		SELECT s.id, s.name, s.plugin_id, s.config, s.cron_expression, s.enabled,
		       s.last_run_at, s.next_run_at, s.created_by, s.created_at, s.updated_at
		FROM ingestion_schedules s
		JOIN asset_schedules asset_sched ON s.id = asset_sched.schedule_id
		WHERE asset_sched.asset_id = $1
		ORDER BY asset_sched.updated_at DESC
		LIMIT 1`

	schedule := &Schedule{}
	var configJSON []byte
	err := r.db.QueryRow(ctx, query, assetID).Scan(
		&schedule.ID,
		&schedule.Name,
		&schedule.PluginID,
		&configJSON,
		&schedule.CronExpression,
		&schedule.Enabled,
		&schedule.LastRunAt,
		&schedule.NextRunAt,
		&schedule.CreatedBy,
		&schedule.CreatedAt,
		&schedule.UpdatedAt,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrScheduleNotFound
		}
		return nil, fmt.Errorf("getting schedule for asset: %w", err)
	}

	if err := json.Unmarshal(configJSON, &schedule.Config); err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	return schedule, nil
}

// MarshalJSON adds the pipeline's MRN, which follows its name, to every response that carries one.
func (v Schedule) MarshalJSON() ([]byte, error) {
	type plain Schedule
	p := plain(v)
	p.MRN = mrn.Pipeline(v.Name).String()
	return json.Marshal(p)
}
