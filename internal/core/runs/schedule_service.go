package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

type ScheduleService struct {
	repo        ScheduleRepository
	broadcaster EventBroadcaster
	finished    FinishObserver
}

func NewScheduleService(repo ScheduleRepository) *ScheduleService {
	return &ScheduleService{
		repo:        repo,
		broadcaster: &NoopBroadcaster{},
	}
}

// SetBroadcaster sets the event broadcaster for this service
func (s *ScheduleService) SetBroadcaster(broadcaster EventBroadcaster) {
	s.broadcaster = broadcaster
}

// broadcast tells open pages of a run. What goes wrong there changes nothing about the run.
func (s *ScheduleService) broadcast(tell func(*JobRun), run *JobRun) {
	defer fault.Caught(fault.About{"run_id": run.ID}, "Telling open pages of a run failed")
	tell(run)
}

// SetFinishObserver registers what hears of a scheduled run that failed before it could start, such as on a plugin that could not be installed. Service tells of all the others. Call it before any run can end.
func (s *ScheduleService) SetFinishObserver(observer FinishObserver) {
	s.finished = observer
}

// Schedule operations

// ScheduleDetails are the descriptive fields of a pipeline. A nil field is left as it is on update; an empty Description or OwnerType clears it.
type ScheduleDetails struct {
	Description *string
	OwnerType   *string
	OwnerID     *string
	// ChangedBy is what people call whoever writes, kept when they trust a certificate.
	ChangedBy string
	// CheckedCertificate is the certificate setting an update was allowed on; an update is refused when another one is stored by then.
	CheckedCertificate *string
	// KeepQueryable and KeepIngestOnQuery leave a query setting as it is stored by then, whatever value the update was called with.
	KeepQueryable, KeepIngestOnQuery bool
	// CheckTables switches the checks of the source's tables on or off (see Schedule.ChecksTables).
	CheckTables *bool
}

// apply copies the set fields onto a schedule, rejecting an owner that is half given or of an unknown type.
func (d ScheduleDetails) apply(schedule *Schedule) error {
	if d.Description != nil {
		description := *d.Description
		schedule.Description = &description
	}
	if d.CheckTables != nil {
		schedule.CheckTables, schedule.SetCheckTables = d.CheckTables, d.CheckTables
	}
	if d.OwnerType == nil && d.OwnerID == nil {
		return nil
	}
	ownerType, ownerID := "", ""
	if d.OwnerType != nil {
		ownerType = *d.OwnerType
	}
	if d.OwnerID != nil {
		ownerID = *d.OwnerID
	}
	if ownerType == "" && ownerID == "" {
		schedule.OwnerType, schedule.OwnerID, schedule.OwnerName = nil, nil, nil
		return nil
	}
	if (ownerType != ScheduleOwnerUser && ownerType != ScheduleOwnerTeam) || ownerID == "" {
		return ErrScheduleOwnerNotFound
	}
	schedule.OwnerType, schedule.OwnerID, schedule.OwnerName = &ownerType, &ownerID, nil
	return nil
}

func (s *ScheduleService) CreateSchedule(ctx context.Context, name, pluginID string, config map[string]interface{}, cronExpression string, enabled bool, queryable, ingestOnQuery bool, createdBy *string) (*Schedule, error) {
	return s.CreateScheduleWithDetails(ctx, name, pluginID, config, cronExpression, enabled, queryable, ingestOnQuery, createdBy, ScheduleDetails{})
}

// CreateScheduleWithDetails creates a schedule with its description and owner in the same write, so a bad owner never leaves a half-made pipeline behind.
func (s *ScheduleService) CreateScheduleWithDetails(ctx context.Context, name, pluginID string, config map[string]interface{}, cronExpression string, enabled bool, queryable, ingestOnQuery bool, createdBy *string, details ScheduleDetails) (*Schedule, error) {
	schedule := &Schedule{
		Name:           name,
		PluginID:       pluginID,
		Config:         config,
		CronExpression: cronExpression,
		Enabled:        enabled,
		Queryable:      queryable,
		IngestOnQuery:  ingestOnQuery,
		CreatedBy:      createdBy,
	}
	if err := details.apply(schedule); err != nil {
		return nil, err
	}

	written := stampCertificate(schedule, nil, details.ChangedBy)
	if err := s.repo.CreateSchedule(ctx, schedule); err != nil {
		return nil, err
	}
	written()

	// Read back so the response carries the owner's name like every other read.
	if created, err := s.repo.GetSchedule(ctx, schedule.ID); err == nil {
		return created, nil
	}
	return schedule, nil
}

func (s *ScheduleService) GetSchedule(ctx context.Context, id string) (*Schedule, error) {
	return s.repo.GetSchedule(ctx, id)
}

func (s *ScheduleService) GetScheduleByName(ctx context.Context, name string) (*Schedule, error) {
	return s.repo.GetScheduleByName(ctx, name)
}

func (s *ScheduleService) LinkAssetsByMRN(ctx context.Context, scheduleID string, assetMRNs []string) error {
	return s.repo.LinkAssetsByMRN(ctx, scheduleID, assetMRNs)
}

func (s *ScheduleService) GetScheduleForAsset(ctx context.Context, assetID string) (*Schedule, error) {
	return s.repo.GetScheduleForAsset(ctx, assetID)
}

func (s *ScheduleService) UpdateSchedule(ctx context.Context, id string, name, pluginID string, config map[string]interface{}, cronExpression string, enabled bool, queryable, ingestOnQuery bool) (*Schedule, error) {
	return s.UpdateScheduleWithDetails(ctx, id, name, pluginID, config, cronExpression, enabled, queryable, ingestOnQuery, ScheduleDetails{})
}

// UpdateScheduleWithDetails updates a schedule, changing its description and owner only where details sets them, so older clients that do not send them keep what is there.
func (s *ScheduleService) UpdateScheduleWithDetails(ctx context.Context, id string, name, pluginID string, config map[string]interface{}, cronExpression string, enabled bool, queryable, ingestOnQuery bool, details ScheduleDetails) (*Schedule, error) {
	existing, err := s.repo.GetSchedule(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := details.apply(existing); err != nil {
		return nil, err
	}

	before := existing.Config
	setting := CertificateSetting(before)
	if details.CheckedCertificate != nil && *details.CheckedCertificate != setting {
		return nil, ErrCertificateChanged
	}
	existing.certificateBefore = &setting
	existing.Name = name
	existing.PluginID = pluginID
	existing.Config = config
	existing.CronExpression = cronExpression
	existing.Enabled = enabled
	if !details.KeepQueryable {
		existing.Queryable = queryable
	}
	if !details.KeepIngestOnQuery {
		existing.IngestOnQuery = ingestOnQuery
	}

	written := stampCertificate(existing, before, details.ChangedBy)
	if err := s.repo.UpdateSchedule(ctx, existing); err != nil {
		return nil, err
	}
	written()

	if updated, err := s.repo.GetSchedule(ctx, id); err == nil {
		return updated, nil
	}
	return existing, nil
}

// DeleteSchedule cancels the schedule's pending and running job runs and then deletes it with its run history. It does not wait for a running job to stop: the worker executing it notices the cancellation and abandons the run without writing to the catalog.
func (s *ScheduleService) DeleteSchedule(ctx context.Context, id string) error {
	if _, err := s.CancelScheduleJobRuns(ctx, id); err != nil {
		return err
	}
	return s.repo.DeleteSchedule(ctx, id)
}

// ErrJobRunsStillWriting is returned when a schedule's cancelled run is still writing to the catalog after the wait.
var ErrJobRunsStillWriting = errors.New("a job run of this schedule is still writing to the catalog")

// StopScheduleRuns cancels the schedule's unfinished runs and waits up to wait for any that already began writing to the catalog to finish, so a teardown after it cannot have assets written back behind it.
func (s *ScheduleService) StopScheduleRuns(ctx context.Context, scheduleID string, wait time.Duration) error {
	if _, err := s.CancelScheduleJobRuns(ctx, scheduleID); err != nil {
		return err
	}
	deadline := time.Now().Add(wait)
	for {
		writing, err := s.repo.CountJobRunsWriting(ctx, scheduleID)
		if err != nil {
			return err
		}
		if writing == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrJobRunsStillWriting
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(stopPollInterval):
		}
	}
}

// stopPollInterval is how often StopScheduleRuns looks again for a run still writing.
const stopPollInterval = 100 * time.Millisecond

// BeginJobRunWrite records that a run is writing to the catalog; it returns ErrJobRunNotActive when the run was cancelled first, and the caller must then write nothing.
func (s *ScheduleService) BeginJobRunWrite(ctx context.Context, id string) error {
	if err := s.repo.BeginJobRunWrite(ctx, id); err != nil {
		return err
	}
	if run, err := s.repo.GetJobRun(ctx, id); err == nil {
		s.broadcast(s.broadcaster.BroadcastJobRunProgress, run)
	}
	return nil
}

// maxActiveRunsCancelled bounds how many of a schedule's unfinished runs one call cancels; a schedule never has more than a few.
const maxActiveRunsCancelled = 1000

// CancelScheduleJobRuns cancels every job run of the schedule that has not finished, through the same path as cancelling one run, and returns how many it cancelled.
func (s *ScheduleService) CancelScheduleJobRuns(ctx context.Context, scheduleID string) (int, error) {
	if !isUUID(scheduleID) {
		return 0, nil
	}
	active := strings.Join([]string{JobStatusPending, JobStatusClaimed, JobStatusRunning}, ",")
	runs, _, err := s.repo.ListJobRuns(ctx, &scheduleID, &active, maxActiveRunsCancelled, 0)
	if err != nil {
		return 0, fmt.Errorf("listing active job runs: %w", err)
	}
	cancelled := 0
	for _, run := range runs {
		err := s.CancelJobRun(ctx, run.ID)
		// A run that finished since it was listed cannot be cancelled, which is the outcome wanted anyway.
		if errors.Is(err, ErrJobRunNotFound) {
			continue
		}
		if err != nil {
			return cancelled, fmt.Errorf("cancelling job run %s: %w", run.ID, err)
		}
		cancelled++
	}
	return cancelled, nil
}

func (s *ScheduleService) ListSchedules(ctx context.Context, enabled *bool, limit, offset int) ([]*Schedule, int, error) {
	return s.repo.ListSchedules(ctx, enabled, limit, offset)
}

// SearchSchedules pages through schedules filtered by name, plugin and latest run status.
func (s *ScheduleService) SearchSchedules(ctx context.Context, filter ScheduleFilter) ([]*Schedule, int, error) {
	return s.repo.SearchSchedules(ctx, filter)
}

// CountSchedulesByPlugin counts the pipelines each plugin backs.
func (s *ScheduleService) CountSchedulesByPlugin(ctx context.Context) (map[string]int, error) {
	return s.repo.CountSchedulesByPlugin(ctx)
}

func (s *ScheduleService) GetSchedulesDueForRun(ctx context.Context, limit int) ([]*Schedule, error) {
	return s.repo.GetSchedulesDueForRun(ctx, limit)
}

// ClaimServedSources records, all or nothing, that a plugin running outside Marmot serves the queryable sources the schedules name; see ScheduleRepository.ClaimServedSources for the ownership rule.
func (s *ScheduleService) ClaimServedSources(ctx context.Context, schedules []*Schedule) error {
	return s.repo.ClaimServedSources(ctx, schedules)
}

// ListQueryableSchedules pages through the sources that answer data queries.
func (s *ScheduleService) ListQueryableSchedules(ctx context.Context, search string, limit, offset int) ([]*Schedule, int, error) {
	return s.repo.ListQueryableSchedules(ctx, search, limit, offset)
}

// CalculateNextRun calculates the next run time for a schedule
func (s *ScheduleService) CalculateNextRun(cronExpression string, fromTime time.Time) (time.Time, error) {
	cronSchedule, err := assetsignal.ParseCron(cronExpression)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid cron expression: %w", err)
	}
	return cronSchedule.Next(fromTime), nil
}

// UpdateScheduleNextRun updates the next_run_at timestamp for a schedule
func (s *ScheduleService) UpdateScheduleNextRun(ctx context.Context, id string, nextRunAt time.Time) error {
	return s.repo.UpdateScheduleNextRun(ctx, id, nextRunAt)
}

// UpdateScheduleLastRun updates the last_run_at timestamp for a schedule
func (s *ScheduleService) UpdateScheduleLastRun(ctx context.Context, id string, lastRunAt time.Time) error {
	return s.repo.UpdateScheduleLastRun(ctx, id, lastRunAt)
}

// SyncSchedule upserts a schedule by name, used by the operator to register pipelines.
func (s *ScheduleService) SyncSchedule(ctx context.Context, name, pluginID string, config map[string]interface{}, cronExpression string, managedBy string) (*Schedule, error) {
	schedule := &Schedule{
		Name:           name,
		PluginID:       pluginID,
		Config:         config,
		CronExpression: cronExpression,
		Enabled:        true,
		ManagedBy:      &managedBy,
	}
	var before map[string]interface{}
	existing, err := s.repo.GetScheduleByName(ctx, name)
	switch {
	case err == nil:
		schedule.Certificate, before = existing.Certificate, existing.Config
	case !errors.Is(err, ErrScheduleNotFound):
		return nil, err
	}
	written := stampCertificate(schedule, before, managedBy)

	if err := s.repo.UpsertSchedule(ctx, schedule); err != nil {
		return nil, err
	}
	written()

	return schedule, nil
}

// Job run operations

func (s *ScheduleService) CreateJobRun(ctx context.Context, scheduleID *string, triggeredBy string) (*JobRun, error) {
	run := &JobRun{
		ScheduleID: scheduleID,
		Status:     JobStatusPending,
		CreatedBy:  triggeredBy,
	}

	if err := s.repo.CreateJobRun(ctx, run); err != nil {
		return nil, err
	}

	// Broadcast event
	s.broadcast(s.broadcaster.BroadcastJobRunCreated, run)

	return run, nil
}

func (s *ScheduleService) GetJobRun(ctx context.Context, id string) (*JobRun, error) {
	return s.repo.GetJobRun(ctx, id)
}

func (s *ScheduleService) ListJobRuns(ctx context.Context, scheduleID *string, status *string, limit, offset int) ([]*JobRun, int, error) {
	return s.repo.ListJobRuns(ctx, scheduleID, status, limit, offset)
}

func (s *ScheduleService) ClaimJobRun(ctx context.Context, id, workerID string) (*JobRun, error) {
	run, err := s.repo.ClaimJobRun(ctx, id, workerID)
	if err != nil {
		return nil, err
	}

	// Broadcast event
	s.broadcast(s.broadcaster.BroadcastJobRunClaimed, run)

	return run, nil
}

// StartJobRun marks a pending or claimed run as running; it returns ErrJobRunNotActive when the run was cancelled first, and the caller must then leave it alone.
func (s *ScheduleService) StartJobRun(ctx context.Context, id string) error {
	if err := s.repo.StartJobRun(ctx, id); err != nil {
		return err
	}

	// Broadcast event
	if run, err := s.repo.GetJobRun(ctx, id); err == nil {
		s.broadcast(s.broadcaster.BroadcastJobRunStarted, run)
	}

	return nil
}

func (s *ScheduleService) UpdateJobRunProgress(ctx context.Context, id string, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded int) error {
	if err := s.repo.UpdateJobRunProgress(ctx, id, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded); err != nil {
		return err
	}

	// Get updated run for broadcasting
	run, err := s.repo.GetJobRun(ctx, id)
	if err == nil {
		s.broadcast(s.broadcaster.BroadcastJobRunProgress, run)
	}

	return nil
}

func (s *ScheduleService) CompleteJobRun(ctx context.Context, id string, success bool, errorMessage *string, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded int) error {
	status := JobStatusSucceeded
	if !success {
		status = JobStatusFailed
	}

	if err := s.repo.CompleteJobRun(ctx, id, status, errorMessage, assetsCreated, assetsUpdated, assetsDeleted, lineageCreated, documentationAdded); err != nil {
		return err
	}
	s.tellOfEnd(ctx, id, success)
	return nil
}

// SucceedJobRun ends a job run that went well together with the summary of what it did and could not read, and then tells open pages.
func (s *ScheduleService) SucceedJobRun(ctx context.Context, id string, summary *plugin.RunSummary) error {
	if err := s.repo.SucceedJobRun(ctx, id, summary); err != nil {
		return err
	}
	s.tellOfEnd(ctx, id, true)
	return nil
}

func (s *ScheduleService) tellOfEnd(ctx context.Context, id string, success bool) {
	// Get updated run for broadcasting
	run, err := s.repo.GetJobRun(ctx, id)
	if err == nil {
		s.broadcast(s.broadcaster.BroadcastJobRunCompleted, run)
		if !success && run.PluginRunID == nil && s.finished != nil {
			s.finished.IngestionFinished(ctx, failedBeforeStart(run))
		}
	}
}

// failedBeforeStart is a job run that failed with no plugin run to its name, as the plugin run it would have been.
func failedBeforeStart(job *JobRun) *plugin.Run {
	run := &plugin.Run{
		PipelineName: job.PipelineName, SourceName: job.SourceName, Status: plugin.StatusFailed,
		CompletedAt: job.FinishedAt, Config: job.Config, CreatedBy: job.CreatedBy,
	}
	if job.ErrorMessage != nil {
		run.ErrorMessage = *job.ErrorMessage
	}
	return run
}

func (s *ScheduleService) CancelJobRun(ctx context.Context, id string) error {
	if err := s.repo.CancelJobRun(ctx, id); err != nil {
		return err
	}

	// Get updated run for broadcasting
	run, err := s.repo.GetJobRun(ctx, id)
	if err == nil {
		s.broadcast(s.broadcaster.BroadcastJobRunCancelled, run)
	}

	return nil
}

// MarkJobRunPhase records that a run reached a phase and tells watchers, so an open run shows it move.
func (s *ScheduleService) MarkJobRunPhase(ctx context.Context, id, phase string) error {
	if err := s.repo.MarkJobRunPhase(ctx, id, phase); err != nil {
		return err
	}
	if run, err := s.repo.GetJobRun(ctx, id); err == nil {
		s.broadcast(s.broadcaster.BroadcastJobRunProgress, run)
	}
	return nil
}

func (s *ScheduleService) ReleaseExpiredClaims(ctx context.Context, expiry time.Duration) (int, error) {
	return s.repo.ReleaseExpiredClaims(ctx, expiry)
}

func (s *ScheduleService) RenewJobRun(ctx context.Context, id string) error {
	return s.repo.RenewJobRun(ctx, id)
}

// RenewIngest says that whoever does a run from outside, such as marmot ingest, is still there. It returns ErrJobRunNotActive when the run has ended.
func (s *ScheduleService) RenewIngest(ctx context.Context, runID string) error {
	return s.repo.RenewIngest(ctx, runID, true)
}

// KeepIngest keeps a run from outside going while this server writes what it sent, whether or not its CLI gives signs, until stop is called.
func (s *ScheduleService) KeepIngest(ctx context.Context, runID string) (stop func()) {
	ctx, stop = context.WithCancel(ctx)
	renew := func() {
		defer fault.Caught(fault.About{"run_id": runID}, "Failed to renew a run from outside")
		if err := s.repo.RenewIngest(ctx, runID, false); err != nil && ctx.Err() == nil && !errors.Is(err, ErrJobRunNotFound) && !errors.Is(err, ErrJobRunNotActive) {
			log.Warn().Err(err).Str("run_id", runID).Msg("Failed to renew a run from outside")
		}
	}
	renew()
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				renew()
			}
		}
	}()
	return stop
}

func (s *ScheduleService) ForgetRemovedAssets(ctx context.Context) error {
	return s.repo.ForgetRemovedAssets(ctx)
}

func (s *ScheduleService) AbandonedJobRuns(ctx context.Context, expiry time.Duration) ([]string, error) {
	return s.repo.AbandonedJobRuns(ctx, expiry)
}

func (s *ScheduleService) EndOldJobRun(ctx context.Context, id, reason string) (bool, error) {
	return s.repo.EndOldJobRun(ctx, id, reason)
}

// GetJobRunPluginRunID gets the plugin run ID for a job run
func (s *ScheduleService) GetJobRunPluginRunID(ctx context.Context, jobRunID string) (*string, error) {
	run, err := s.repo.GetJobRun(ctx, jobRunID)
	if err != nil {
		return nil, err
	}
	return run.PluginRunID, nil
}

// SetJobRunPluginRunID sets the plugin run ID for a job run
func (s *ScheduleService) SetJobRunPluginRunID(ctx context.Context, jobRunID, pluginRunID string) error {
	return s.repo.SetJobRunPluginRunID(ctx, jobRunID, pluginRunID)
}

// CreateCLIJobRun creates a JobRun for a CLI-initiated ingestion run so it appears in the UI.
func (s *ScheduleService) CreateCLIJobRun(ctx context.Context, pipelineName, sourceName, pluginRunID, createdBy string) (*JobRun, error) {
	now := time.Now()
	run := &JobRun{
		ScheduleID:   nil,
		Status:       JobStatusRunning,
		StartedAt:    &now,
		PipelineName: pipelineName,
		SourceName:   sourceName,
		PluginRunID:  &pluginRunID,
		CreatedBy:    createdBy,
	}

	if err := s.repo.CreateJobRun(ctx, run); err != nil {
		return nil, err
	}

	s.broadcast(s.broadcaster.BroadcastJobRunCreated, run)
	s.broadcast(s.broadcaster.BroadcastJobRunStarted, run)

	return run, nil
}

// GetJobRunByPluginRunID finds a job run by its associated plugin run ID.
func (s *ScheduleService) GetJobRunByPluginRunID(ctx context.Context, pluginRunID string) (*JobRun, error) {
	return s.repo.GetJobRunByPluginRunID(ctx, pluginRunID)
}
