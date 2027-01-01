package runs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	DefaultSchedulerInterval = 1 * time.Minute
	DefaultMaxWorkers        = 10
	DefaultLeaseExpiry       = 5 * time.Minute
	DefaultClaimExpiry       = 30 * time.Second
	DefaultPollInterval      = 2 * time.Second
)

type Scheduler struct {
	service        *ScheduleService
	runsService    Service
	encryptor      *crypto.Encryptor
	registry       *plugin.Registry
	loadState      *plugin.LoadState
	db             *pgxpool.Pool
	linkAssets     bool
	pluginVersions PluginVersions
	community      CommunityRuns
	identity       IdentityMinter
	connections    ConnectionInjector

	maxWorkers        int
	schedulerInterval time.Duration
	leaseExpiry       time.Duration
	claimExpiry       time.Duration
	pollInterval      time.Duration

	jobQueue      chan *JobRun
	semaphore     chan struct{}
	activeWorkers atomic.Int32

	schedulerTask *background.SingletonTask

	// running holds the ids of the runs this server is at. It never takes one of them for abandoned, however late it is to renew it.
	running sync.Map

	// workerID names this server on the runs it claims, which the run page shows as the worker.
	workerID string

	// ctx ends once Stop is called, and with it every run that is not writing to the catalog yet. writing ends when one that is has had its time.
	ctx           context.Context
	cancel        context.CancelFunc
	writing       context.Context
	cancelWriting context.CancelFunc
	finishWriting time.Duration
	wg            sync.WaitGroup
	workers       sync.WaitGroup
	stopOnce      sync.Once
}

// finishWriting is how long a run that is writing may take to finish once the server is told to stop. Docker kills a container after ten seconds, and the rest of the server stops in what is left.
const finishWriting = 7 * time.Second

type SchedulerConfig struct {
	MaxWorkers        int
	SchedulerInterval time.Duration
	LeaseExpiry       time.Duration
	ClaimExpiry       time.Duration
	// PollInterval is how often the server looks for runs that wait to start.
	PollInterval time.Duration
	LinkAssets   bool
	DB           *pgxpool.Pool
	// PluginVersions, when set, installs a core plugin a job needs and moves it to the version the cluster chose before the job runs it.
	PluginVersions PluginVersions
	// IdentityMinter is optional; nil refuses schedules whose plugin
	// config federates, before the plugin starts.
	IdentityMinter IdentityMinter
	// Connections trades a connection in a pipeline's config, such as a Connect to GitHub grant, for a short-lived credential before the plugin runs. Nil runs pipelines with their stored config.
	Connections ConnectionInjector
	// Community prepares the runs of community plugins: their version and the pipeline's allowances. Nil refuses every community plugin's run.
	Community CommunityRuns
}

// CommunityRuns prepares one run of a community plugin's pipeline.
type CommunityRuns interface {
	// EnsureCurrent registers exactly the approved version of the plugin, or fails when it is not approved.
	EnsureCurrent(ctx context.Context, pluginID string) error
	// RunFor returns the sandbox run for one run of pipeline, carrying what its owner allowed the plugin.
	RunFor(ctx context.Context, pipeline, pluginID string, config map[string]any) (*sandbox.Run, error)
}

// ConnectionInjector trades a connection in a decrypted plugin config for a short-lived credential, set in the in-memory config only, and returns the keys it set. *githubconnect.Injector satisfies it.
type ConnectionInjector interface {
	Inject(ctx context.Context, pluginID string, config map[string]interface{}, write bool) ([]string, error)
}

func NewScheduler(service *ScheduleService, runsService Service, encryptor *crypto.Encryptor, registry *plugin.Registry, loadState *plugin.LoadState, config *SchedulerConfig) *Scheduler {
	if config == nil {
		config = &SchedulerConfig{}
	}
	if loadState == nil {
		loadState = plugin.GetLoadState()
	}

	maxWorkers := config.MaxWorkers
	if maxWorkers <= 0 {
		maxWorkers = DefaultMaxWorkers
	}

	schedulerInterval := config.SchedulerInterval
	if schedulerInterval <= 0 {
		schedulerInterval = DefaultSchedulerInterval
	}

	leaseExpiry := config.LeaseExpiry
	if leaseExpiry <= 0 {
		leaseExpiry = DefaultLeaseExpiry
	}

	claimExpiry := config.ClaimExpiry
	if claimExpiry <= 0 {
		claimExpiry = DefaultClaimExpiry
	}

	pollInterval := config.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}

	return &Scheduler{
		service:           service,
		runsService:       runsService,
		encryptor:         encryptor,
		registry:          registry,
		loadState:         loadState,
		db:                config.DB,
		linkAssets:        config.LinkAssets,
		pluginVersions:    config.PluginVersions,
		community:         config.Community,
		identity:          config.IdentityMinter,
		connections:       config.Connections,
		maxWorkers:        maxWorkers,
		schedulerInterval: schedulerInterval,
		leaseExpiry:       leaseExpiry,
		claimExpiry:       claimExpiry,
		pollInterval:      pollInterval,
		workerID:          schedulerWorkerID(),
		jobQueue:          make(chan *JobRun, 100),
		semaphore:         make(chan struct{}, maxWorkers),
		finishWriting:     finishWriting,
	}
}

// schedulerWorkerID names this server by host, which is what an operator recognises when a run shows where it ran.
func schedulerWorkerID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "marmot"
	}
	return host
}

func (s *Scheduler) Start(ctx context.Context) error {
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.writing, s.cancelWriting = context.WithCancel(context.WithoutCancel(ctx))

	if !s.loadState.Ready() {
		log.Info().Msg("Scheduler waiting for plugin loading to complete before dispatching jobs")
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			select {
			case <-s.loadState.Done():
				log.Info().Msg("Scheduler received plugin-ready signal; dispatching enabled")
			case <-s.ctx.Done():
			}
		}()
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.jobDispatcher()
	}()

	s.schedulerTask = background.NewSingletonTask(background.SingletonConfig{
		Name:     "schedule-processor",
		DB:       s.db,
		Interval: s.schedulerInterval,
		TaskFn: func(ctx context.Context) error {
			return s.processSchedules(ctx)
		},
	})
	s.schedulerTask.Start(s.ctx)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.leaseCleanupLoop()
	}()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.pendingJobsPoller()
	}()

	log.Info().
		Int("max_workers", s.maxWorkers).
		Dur("interval", s.schedulerInterval).
		Msg("Ingestion scheduler started")

	return nil
}

// Stop stops the scheduler and ends the runs this server is at, so that the pipelines can run again at once. One that is writing to the catalog gets finishWriting to finish. Calling it again waits for the first call.
func (s *Scheduler) Stop() { s.stopOnce.Do(s.stop) }

func (s *Scheduler) stop() {
	if s.cancel == nil {
		return
	}
	log.Info().Msg("Stopping ingestion scheduler...")

	s.cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.schedulerTask.Stop()
		s.wg.Wait()
		s.workers.Wait()
	}()
	select {
	case <-done:
	case <-time.After(s.finishWriting):
	}
	s.cancelWriting()
	select {
	case <-done:
	case <-time.After(time.Second):
		// Whatever does not listen goes with the process, and its runs are ended for it.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		s.running.Range(func(id, _ any) bool {
			s.endRun(ctx, id.(string), stoppedRun)
			return true
		})
	}

	log.Info().Msg("Ingestion scheduler stopped")
}

func (s *Scheduler) jobDispatcher() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case job, ok := <-s.jobQueue:
			if !ok {
				return
			}

			select {
			case s.semaphore <- struct{}{}:
			case <-s.ctx.Done():
				return
			}
			s.activeWorkers.Add(1)

			s.workers.Add(1)
			go func(j *JobRun) {
				defer s.workers.Done()
				defer func() {
					<-s.semaphore
					s.activeWorkers.Add(-1)
				}()
				defer fault.Caught(fault.About{"run_id": j.ID}, "A pipeline run failed", func() { s.endRun(context.Background(), j.ID, fault.Err.Error()) })

				worker := newWorker(s.service, s.runsService, s.encryptor, s.registry, s.linkAssets)
				worker.versions = s.pluginVersions
				worker.community = s.community
				worker.identity = s.identity
				worker.connections = s.connections
				worker.id = s.workerID
				worker.running = &s.running
				worker.writing = s.writing
				worker.endStopped = func(id string) { s.endRun(context.Background(), id, stoppedRun) }
				// Four may fail before another server takes the run for abandoned.
				worker.renewInterval = s.leaseExpiry / 5
				if err := worker.executeJob(s.ctx, j); err != nil {
					log.Error().
						Err(err).
						Str("run_id", j.ID).
						Msg("Worker failed to execute job")
				}
			}(job)
		}
	}
}

// endPluginRun ends the plugin run of a job whose worker no longer can, if it had started one.
func (s *Scheduler) endPluginRun(ctx context.Context, jobRunID string, status plugin.RunStatus, errorMsg string) {
	job, err := s.service.GetJobRun(ctx, jobRunID)
	if err != nil || job.PluginRunID == nil {
		return
	}
	run, err := s.runsService.GetRun(ctx, *job.PluginRunID)
	if err != nil || run.Status != plugin.StatusRunning {
		return
	}
	if err := s.runsService.CompleteRun(ctx, run.RunID, status, nil, errorMsg); err != nil {
		log.Warn().Err(err).Str("run_id", jobRunID).Msg("Failed to end the plugin run of a job that ended")
	}
}

func (s *Scheduler) processSchedules(ctx context.Context) error {
	if !s.loadState.Ready() {
		return nil
	}

	schedules, err := s.service.GetSchedulesDueForRun(ctx, 100)
	if err != nil {
		return fmt.Errorf("getting due schedules: %w", err)
	}

	for _, schedule := range schedules {
		s.runDue(ctx, schedule)
	}

	return nil
}

// runDue starts the run of a schedule that is due and sets its next time.
func (s *Scheduler) runDue(ctx context.Context, schedule *Schedule) {
	var nextRun time.Time
	defer fault.Caught(fault.About{"schedule_id": schedule.ID, "schedule_name": schedule.Name}, "Starting a scheduled run failed", func() {
		if !nextRun.IsZero() {
			_ = s.service.UpdateScheduleNextRun(ctx, schedule.ID, nextRun)
		}
	})
	// Before the run, since a schedule without a next time would start another at every look
	nextRun, err := s.service.CalculateNextRun(schedule.CronExpression, time.Now())
	if err != nil {
		log.Error().
			Err(err).
			Str("schedule_id", schedule.ID).
			Msg("Failed to calculate next run time")
		return
	}

	run, err := s.service.CreateJobRun(ctx, &schedule.ID, "scheduler")
	going := errors.Is(err, ErrJobRunGoing)
	if err != nil && !going {
		log.Error().
			Err(err).
			Str("schedule_id", schedule.ID).
			Str("schedule_name", schedule.Name).
			Msg("Failed to create job run")
		return
	}

	if !going {
		log.Info().
			Str("schedule_id", schedule.ID).
			Str("schedule_name", schedule.Name).
			Str("run_id", run.ID).
			Msg("Created job run for schedule")
	}

	if err := s.service.UpdateScheduleNextRun(ctx, schedule.ID, nextRun); err != nil {
		log.Error().
			Err(err).
			Str("schedule_id", schedule.ID).
			Msg("Failed to update next run time")
		return
	}
	if going {
		log.Info().Str("schedule_name", schedule.Name).Time("next_run", nextRun).Msg("Skipped a scheduled run because the one before is still going. The pipeline runs again at its next time")
	}
}

func (s *Scheduler) pendingJobsPoller() {
	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.checkPendingJobs()
		}
	}
}

func (s *Scheduler) checkPendingJobs() {
	defer fault.Caught(nil, "Looking for waiting runs failed")
	if !s.loadState.Ready() {
		return
	}

	ctx := context.Background()
	status := JobStatusPending

	runs, _, err := s.service.ListJobRuns(ctx, nil, &status, 50, 0)
	if err != nil {
		log.Error().Err(err).Msg("Error listing pending jobs")
		return
	}

	for _, run := range runs {
		select {
		case s.jobQueue <- run:
		default:
			log.Warn().Str("run_id", run.ID).Msg("Job queue full, skipping")
		}
	}
}

func (s *Scheduler) leaseCleanupLoop() {
	ticker := time.NewTicker(s.claimExpiry)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.cleanUpLeases()
		}
	}
}

func (s *Scheduler) cleanUpLeases() {
	defer fault.Caught(nil, "Ending the runs of servers that stopped failed")
	ctx := context.Background()
	released, err := s.service.ReleaseExpiredClaims(ctx, s.leaseExpiry)
	if err != nil {
		log.Error().Err(err).Msg("Error releasing expired claims")
	} else if released > 0 {
		log.Warn().Int("count", released).Msg("Released expired job claims")
	}
	s.endAbandonedRuns(ctx)
	if err := s.service.ForgetRemovedAssets(ctx); err != nil {
		log.Error().Err(err).Msg("Error clearing assets that were removed long ago")
	}
}

// stoppedRun is what a run says whose server was told to stop while it was running.
const stoppedRun = "The Marmot server that ran this was stopped. Run the pipeline again, or wait for its next scheduled run"

// abandonedRun is what a run says whose server stopped while it was running.
const abandonedRun = "The Marmot server that ran this stopped before it was done. Run the pipeline again, or wait for its next scheduled run"

// silentRun is what a run from outside says of which nothing more was heard.
const silentRun = "Marmot heard nothing more from the machine that ran this, so it was probably stopped. Run it again"

// EndedBySilence reports whether a run from outside was ended because nothing more was heard of it.
func EndedBySilence(run *plugin.Run) bool {
	return run.Status == plugin.StatusFailed && run.ErrorMessage == silentRun
}

// endAbandonedRuns fails the runs whose server, or whose marmot ingest, no longer says that it is there, so that they do not hold up the pipeline's next run and it knows what they wrote.
func (s *Scheduler) endAbandonedRuns(ctx context.Context) {
	ids, err := s.service.AbandonedJobRuns(ctx, s.leaseExpiry)
	if err != nil {
		log.Error().Err(err).Msg("Error looking for abandoned runs")
		return
	}
	for _, id := range ids {
		if _, ours := s.running.Load(id); ours {
			continue
		}
		reason := abandonedRun
		if run, err := s.service.GetJobRun(ctx, id); err == nil && run.ScheduleID == nil {
			reason = silentRun
		}
		old, err := s.service.EndOldJobRun(ctx, id, reason)
		if err != nil {
			log.Error().Err(err).Str("run_id", id).Msg("Error ending an old run")
		}
		if err == nil && !old {
			s.endRun(ctx, id, reason)
		}
	}
}

// endRun ends a run that nobody is at any more, unless it has ended.
func (s *Scheduler) endRun(ctx context.Context, id, reason string) {
	status := plugin.StatusFailed
	err := s.service.CompleteJobRun(ctx, id, false, &reason, 0, 0, 0, 0, 0)
	if errors.Is(err, ErrJobRunNotActive) {
		run, getErr := s.service.GetJobRun(ctx, id)
		// Another server was faster, or the run ended well after all.
		if getErr != nil || run.Status != JobStatusCancelled {
			return
		}
		status, reason, err = plugin.StatusCancelled, "", nil
	}
	if err != nil {
		log.Error().Err(err).Str("run_id", id).Msg("Error ending a run nobody is at")
		return
	}
	s.endPluginRun(ctx, id, status, reason)
	log.Warn().Str("run_id", id).Msg("Ended a run that nobody was at any more")
}

type worker struct {
	id          string
	service     *ScheduleService
	runsService Service
	encryptor   *crypto.Encryptor
	registry    *plugin.Registry
	linkAssets  bool
	versions    PluginVersions
	identity    IdentityMinter
	connections ConnectionInjector
	community   CommunityRuns
	// watchInterval is how often the worker checks that the run it executes has not been cancelled or deleted with its pipeline.
	watchInterval time.Duration
	// running is where the server keeps the ids of the runs it is at.
	running *sync.Map
	// writing ends when a run that is writing has to stop as well. Nil never does.
	writing context.Context
	// endStopped ends a run that its server's stop cut short.
	endStopped func(id string)
	// renewInterval is how often the worker says that it is still at its run. Zero never does.
	renewInterval time.Duration
}

// PluginVersions installs core plugins and keeps each at the version the cluster chose for it. *updates.Manager satisfies it.
type PluginVersions interface {
	// EnsureInstalled installs a core plugin and records it as installed, or fails saying why it cannot.
	EnsureInstalled(ctx context.Context, pluginID, source, by string) error
	EnsureCurrent(ctx context.Context, pluginID string) error
}

// installSourcePipeline records a plugin installed because a pipeline ran with it; it matches updates.SourcePipeline.
const installSourcePipeline = "pipeline"

func newWorker(service *ScheduleService, runsService Service, encryptor *crypto.Encryptor, registry *plugin.Registry, linkAssets bool) *worker {
	return &worker{
		service:       service,
		runsService:   runsService,
		encryptor:     encryptor,
		registry:      registry,
		linkAssets:    linkAssets,
		watchInterval: defaultJobRunWatchInterval,
	}
}

// defaultJobRunWatchInterval is how often a worker checks that its run is still wanted while the plugin discovers.
const defaultJobRunWatchInterval = 5 * time.Second

// errJobRunStopped is the cause a worker gives discovery's context when the run was cancelled or deleted with its pipeline.
var errJobRunStopped = errors.New("job run cancelled")

// runWanted reports whether the run is still one to finish: false once it is cancelled or gone with its pipeline. A failed lookup counts as wanted, so a database blip never stops a run.
func (w *worker) runWanted(ctx context.Context, id string) bool {
	run, err := w.service.GetJobRun(ctx, id)
	if errors.Is(err, ErrJobRunNotFound) {
		return false
	}
	if err != nil {
		return true
	}
	return run.Status != JobStatusCancelled
}

// watchRun cancels discovery with errJobRunStopped as soon as the run stops being wanted, since the run may be cancelled or its pipeline deleted on another server.
func (w *worker) watchRun(ctx context.Context, stop context.CancelCauseFunc, id string) {
	ticker := time.NewTicker(w.watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			wanted := true
			_ = fault.Try(fault.About{"run_id": id}, "Looking whether a run is still wanted failed", func() error { wanted = w.runWanted(ctx, id); return nil })
			if !wanted {
				stop(errJobRunStopped)
				return
			}
		}
	}
}

// renewRun says until ctx ends that this server is still at the run. Should another server have ended it meanwhile, as after this machine slept, it calls stop, because the next run may have begun.
func (w *worker) renewRun(ctx context.Context, stop context.CancelFunc, id string) {
	ticker := time.NewTicker(w.renewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A connection that died without a word must not hold up the attempts after this one.
			attempt, cancel := context.WithTimeout(ctx, w.renewInterval)
			err := fault.Try(fault.About{"run_id": id}, "Renewing a run failed", func() error { return w.service.RenewJobRun(attempt, id) })
			cancel()
			if errors.Is(err, ErrJobRunNotActive) {
				log.Warn().Str("run_id", id).Msg("Another server ended this run, so it stops here")
				stop()
				return
			}
			if err != nil && ctx.Err() == nil {
				log.Warn().Err(err).Str("run_id", id).Msg("Failed to renew a job run")
			}
		}
	}
}

// abandonRun ends a run that was cancelled or whose pipeline was deleted: the plugin run is marked cancelled and the job run is left as the cancellation left it.
func (w *worker) abandonRun(ctx context.Context, runID, pluginRunID string) {
	log.Info().Str("run_id", runID).Msg("Job run cancelled, stopping without writing to the catalog")
	if err := w.runsService.CompleteRun(ctx, pluginRunID, plugin.StatusCancelled, nil, ""); err != nil {
		log.Warn().Err(err).Str("run_id", runID).Msg("Failed to mark cancelled plugin run")
	}
}

func (w *worker) executeJob(ctx context.Context, run *JobRun) error {
	if run.ScheduleID == nil {
		return fmt.Errorf("job run has no schedule_id")
	}

	// Told to stop before it began, so it is left for another server or the next start.
	if ctx.Err() != nil {
		return nil
	}
	// What a run saves about itself is saved whatever ends it.
	server, stopping := context.WithoutCancel(ctx), ctx

	// The poller hands the same pending run over again until it starts, and every replica polls, so only the worker whose claim lands runs it.
	if w.id != "" {
		if _, err := w.service.ClaimJobRun(server, run.ID, w.id); err != nil {
			if errors.Is(err, ErrJobRunNotClaimable) {
				return nil
			}
			return fmt.Errorf("claiming job run: %w", err)
		}
	}

	log.Info().
		Str("run_id", run.ID).
		Str("schedule_id", *run.ScheduleID).
		Msg("Executing job run")

	if err := w.service.StartJobRun(server, run.ID); err != nil {
		// Cancelled, or deleted with its pipeline, between the claim and the start: nothing has run yet, so there is nothing to undo.
		if errors.Is(err, ErrJobRunNotActive) || errors.Is(err, ErrJobRunNotFound) {
			log.Info().Str("run_id", run.ID).Msg("Job run cancelled before it started")
			return nil
		}
		return fmt.Errorf("starting job run: %w", err)
	}
	if w.running != nil {
		w.running.Store(run.ID, nil)
		defer w.running.Delete(run.ID)
	}
	var pluginRun *plugin.Run
	if w.endStopped != nil {
		defer func() {
			if stopping.Err() == nil {
				return
			}
			w.endStopped(run.ID)
			// Deleted with its pipeline, it can't say which plugin run was its own.
			if _, err := w.service.GetJobRun(server, run.ID); errors.Is(err, ErrJobRunNotFound) && pluginRun != nil {
				w.abandonRun(server, run.ID, pluginRun.RunID)
			}
		}()
	}

	// Until it writes, a run ends with whichever comes first of work and stopping. From then on only work ends it.
	work, stop := context.WithCancel(server)
	defer stop()
	if w.writing != nil {
		defer context.AfterFunc(w.writing, stop)()
	}
	ctx, stopReading := context.WithCancel(ctx)
	defer stopReading()
	// Unguarded: it only cancels a context
	defer context.AfterFunc(work, stopReading)()
	if w.renewInterval > 0 {
		go w.renewRun(work, stop, run.ID)
	}

	schedule, err := w.service.GetSchedule(ctx, *run.ScheduleID)
	if err != nil {
		errorMsg := fmt.Sprintf("Failed to get schedule: %v", err)
		_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
		return fmt.Errorf("getting schedule: %w", err)
	}

	// A core plugin is installed before anything reads its settings, since decrypting them needs the plugin's own spec of which are secret. A pipeline saved before on-demand installs, or on another replica, gets its plugin here.
	if !plugin.IsCommunityID(schedule.PluginID) && w.versions != nil {
		if err := w.versions.EnsureInstalled(ctx, schedule.PluginID, installSourcePipeline, "scheduler"); err != nil {
			errorMsg := fmt.Sprintf("Plugin %s could not be installed: %v", schedule.PluginID, err)
			_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
			return fmt.Errorf("installing plugin: %w", err)
		}
	}

	if err := DecryptScheduleConfig(schedule, w.encryptor); err != nil {
		errorMsg := fmt.Sprintf("Failed to decrypt config: %v", err)
		_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
		return fmt.Errorf("decrypting config: %w", err)
	}

	w.markPhase(ctx, run.ID, JobPhaseConnecting)
	// A community plugin runs only at the version approved now, and only with what the pipeline's owner allowed; anything missing fails the run here, before the plugin starts.
	if plugin.IsCommunityID(schedule.PluginID) {
		if w.community == nil {
			errorMsg := fmt.Sprintf("Plugin %s is a community plugin, and community plugins are not enabled on this server", schedule.PluginID)
			_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
			return errors.New(errorMsg)
		}
		if err := w.community.EnsureCurrent(ctx, schedule.PluginID); err != nil {
			errorMsg := err.Error()
			_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
			return fmt.Errorf("preparing community plugin: %w", err)
		}
		sandboxRun, err := w.community.RunFor(ctx, schedule.Name, schedule.PluginID, schedule.Config)
		if err != nil {
			errorMsg := err.Error()
			_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
			return fmt.Errorf("preparing community plugin: %w", err)
		}
		ctx = sandbox.WithRun(ctx, sandboxRun)
	} else if w.versions != nil {
		// A failure here leaves the plugin on the version it has, which beats failing the run; the settings page shows the error.
		if err := w.versions.EnsureCurrent(ctx, schedule.PluginID); err != nil {
			log.Warn().Err(err).Str("plugin", schedule.PluginID).Msg("Could not move plugin to its chosen version, running the loaded version")
		}
	}
	source, err := w.registry.GetSource(schedule.PluginID)
	if err != nil {
		errorMsg := fmt.Sprintf("Failed to get plugin source: %v", err)
		_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
		return fmt.Errorf("getting plugin source: %w", err)
	}

	// After decryption, before validation, so a plugin that requires the credential validates against it. Discovery only reads, so it asks for a read token.
	var injected []string
	if w.connections != nil && schedule.Config != nil {
		injected, err = w.connections.Inject(plugin.WithScheduleID(ctx, schedule.ID), schedule.PluginID, schedule.Config, false)
		if err != nil {
			errorMsg := fmt.Sprintf("Failed to connect: %v", err)
			_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
			return fmt.Errorf("connecting: %w", err)
		}
	}
	// A plugin's errors may quote the credential it was given, whether a connection injected it or it was entered as a sensitive setting, and they are stored and served.
	redact := redactor(append(injectedValues(schedule.Config, injected), secretValues(schedule.PluginID, schedule.Config)...))

	validatedConfig, err := plugin.ValidateConfig(ctx, source, schedule.Config)
	if err != nil {
		errorMsg := redact(fmt.Sprintf("Failed to validate plugin config: %v", err))
		_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
		return fmt.Errorf("validating plugin config: %s", errorMsg)
	}

	// Discovery runs under its own context so cancelling the run, or deleting its pipeline, stops the plugin.
	runCtx, stopRun := context.WithCancelCause(ctx)
	defer stopRun(nil)
	// A federated plugin config gets the means to mint the pipeline's
	// identity; on a server that cannot, the run fails here, before the
	// plugin starts, the way a missing secret does.
	discoverCtx, err := WithPipelineIdentity(runCtx, w.identity, schedule, validatedConfig, workloadidentity.OperationDiscover, "schedule:"+schedule.ID)
	if err != nil {
		errorMsg := fmt.Sprintf("Failed to prepare pipeline identity: %v", err)
		_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
		return fmt.Errorf("preparing pipeline identity: %w", err)
	}

	pluginRun, err = w.runsService.StartRunAs(work, schedule.Name, schedule.PluginID, run.CreatedBy, "schedule:"+schedule.ID, validatedConfig)
	if err != nil {
		errorMsg := fmt.Sprintf("Failed to start run: %v", err)
		_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
		return fmt.Errorf("starting run: %w", err)
	}

	// Link the plugin run to the job run for entity tracking
	if err := w.service.SetJobRunPluginRunID(work, run.ID, pluginRun.ID); err != nil {
		log.Warn().Err(err).Msg("Failed to set plugin run ID on job run")
	}

	w.markPhase(ctx, run.ID, JobPhaseExtracting)
	if w.watchInterval > 0 {
		go w.watchRun(runCtx, stopRun, run.ID)
	}
	result, err := source.Discover(plugin.WithRun(pluginsdk.AcceptNotRead(discoverCtx), schedule.Name, run.ID), validatedConfig)
	if err == nil {
		// Here and not once it writes, as until then a cancel still stops the run.
		if waitErr := w.runsService.WaitForRemoval(runCtx, pluginRun.RunID); waitErr != nil && runCtx.Err() == nil {
			log.Warn().Err(waitErr).Str("run_id", run.ID).Msg("Failed to look for a removal before writing")
		}
	}
	if errors.Is(context.Cause(runCtx), errJobRunStopped) {
		w.abandonRun(server, run.ID, pluginRun.RunID)
		return nil
	}
	stopRun(nil)
	if stopping.Err() != nil {
		return nil
	}
	if err != nil {
		errorMsg := redact(fmt.Sprintf("Plugin discovery failed: %v", err))
		// Before the run ends, since pages read it again when it does.
		if untrustedCertificate(err) != nil {
			if markErr := w.service.MarkJobRunCertificate(ctx, run.ID); markErr != nil {
				log.Warn().Err(markErr).Str("job_run_id", run.ID).Msg("Failed to record that a run stopped at a certificate")
			}
		}
		if errors.Is(w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0), ErrJobRunNotActive) {
			w.abandonRun(server, run.ID, pluginRun.RunID)
			return nil
		}
		_ = w.runsService.CompleteRun(server, pluginRun.RunID, plugin.StatusFailed, nil, redact(err.Error()))
		return fmt.Errorf("executing plugin: %s", errorMsg)
	}

	leftOut := plugin.FilterDiscoveryResult(result, validatedConfig)

	assetsInput := make([]CreateAssetInput, 0, len(result.Assets))
	for _, a := range result.Assets {
		name := ""
		if a.Name != nil {
			name = *a.Name
		}

		schema := make(map[string]interface{})
		for k, v := range a.Schema {
			schema[k] = v
		}

		sources := make([]asset.AssetSource, len(a.Sources))
		for j, source := range a.Sources {
			sources[j] = asset.AssetSource{
				Name:       source.Name,
				LastSyncAt: source.LastSyncAt,
				Properties: source.Properties,
				Priority:   source.Priority,
			}
		}

		assetsInput = append(assetsInput, CreateAssetInput{
			Name:          name,
			MRN:           a.MRN,
			PreviousMRNs:  a.PreviousMRNs,
			AttachOnly:    a.AttachOnly,
			AnswersTo:     a.AnswersTo,
			PointsAt:      a.PointsAt,
			Type:          a.Type,
			Providers:     a.Providers,
			Description:   a.Description,
			Metadata:      a.Metadata,
			Schema:        schema,
			Tags:          a.Tags,
			Sources:       sources,
			ExternalLinks: convertAssetExternalLinks(a.ExternalLinks),
			Query:         a.Query,
			QueryLanguage: a.QueryLanguage,
			Terms:         a.Terms,
		})
	}

	lineageInput := make([]LineageInput, 0, len(result.Lineage))
	for _, l := range result.Lineage {
		lineageInput = append(lineageInput, LineageInput{
			Source:        l.Source,
			Target:        l.Target,
			Type:          l.Type,
			JobMRN:        l.JobMRN,
			ColumnLineage: l.ColumnLineage,
		})
	}

	docsInput := make([]DocumentationInput, 0, len(result.Documentation))
	for _, d := range result.Documentation {
		docsInput = append(docsInput, DocumentationInput{
			AssetMRN: d.MRN,
			Content:  d.Content,
			Type:     d.Source,
		})
	}

	statsInput := make([]StatisticInput, 0, len(result.Statistics))
	for _, s := range result.Statistics {
		statsInput = append(statsInput, StatisticInput{
			AssetMRN:   s.AssetMRN,
			MetricName: s.MetricName,
			Value:      s.Value,
		})
	}

	termsInput := make([]GlossaryTermInput, 0, len(result.GlossaryTerms))
	for _, t := range result.GlossaryTerms {
		termsInput = append(termsInput, GlossaryTermInput{
			Name:        t.Name,
			Definition:  t.Definition,
			Description: t.Description,
			Parent:      t.Parent,
			Synonyms:    t.Synonyms,
			Tags:        t.Tags,
			Metadata:    t.Metadata,

			RelatedTerms: t.RelatedTerms,
			AssetMRNs:    t.AssetMRNs,
		})
	}

	notRead := make([]NotReadInput, 0, len(result.NotRead))
	for _, p := range result.NotRead {
		notRead = append(notRead, NotReadInput{Under: p.Under, Type: p.Type, Reason: redact(p.Reason)})
	}

	// Entering the writing phase only succeeds while the run is still running, in one statement, so a cancel lands either before it (and nothing is written) or after it (and whoever cancelled can see the run is writing and wait for it). Once writing starts it finishes, so a run never leaves half its entities behind.
	ctx = work
	if err := w.service.BeginJobRunWrite(ctx, run.ID); err != nil {
		if errors.Is(err, ErrJobRunNotActive) || errors.Is(err, ErrJobRunNotFound) {
			w.abandonRun(server, run.ID, pluginRun.RunID)
			return nil
		}
		log.Warn().Err(err).Str("run_id", run.ID).Msg("Failed to record job run phase")
	}
	if err := w.runsService.RecordZoneBindings(ctx, pluginRun.RunID, result.ZoneBindings); err != nil {
		log.Warn().Err(err).Str("schedule", schedule.Name).Msg("Failed to record zone bindings")
	}
	processCtx, nothing := executedHere(ctx, result.ReachedAt), ""
	if entry, err := w.registry.Get(schedule.PluginID); err == nil {
		if plugin.SaysNotRead(entry.Meta) {
			processCtx = ReadInFull(processCtx)
		}
		nothing = redact(plugin.FoundNothing(entry.Meta, validatedConfig, result, leftOut))
	}
	response, err := w.runsService.ProcessEntities(
		processCtx,
		pluginRun.RunID,
		assetsInput,
		lineageInput,
		docsInput,
		statsInput,
		termsInput,
		schedule.Name,
		schedule.PluginID,
		notRead...,
	)
	if err != nil && stopping.Err() != nil && ctx.Err() != nil {
		return nil
	}
	if err != nil {
		errorMsg := fmt.Sprintf("Failed to process entities: %v", err)
		_ = w.service.CompleteJobRun(ctx, run.ID, false, &errorMsg, 0, 0, 0, 0, 0)
		_ = w.runsService.CompleteRun(server, pluginRun.RunID, plugin.StatusFailed, nil, err.Error())
		return fmt.Errorf("processing entities: %w", err)
	}

	assetsCreated := 0
	assetsUpdated := 0
	assetMRNs := make([]string, 0, len(response.Assets))
	for _, ar := range response.Assets {
		switch ar.Status {
		case StatusCreated:
			assetsCreated++
		case StatusUpdated:
			assetsUpdated++
		}
		if ar.MRN != "" {
			assetMRNs = append(assetMRNs, ar.MRN)
		}
	}

	lineageCreated := 0
	for _, lr := range response.Lineage {
		if lr.Status == StatusCreated {
			lineageCreated++
		}
	}

	docsAdded := 0
	for _, dr := range response.Documentation {
		if dr.Status == StatusCreated {
			docsAdded++
		}
	}

	runHistoryStored := 0
	if len(result.RunHistory) > 0 {
		var runHistoryInputs []RunHistoryInput
		for _, arh := range result.RunHistory {
			for _, run := range arh.Runs {
				runHistoryInputs = append(runHistoryInputs, RunHistoryInput{
					AssetMRN:     arh.AssetMRN,
					RunID:        run.RunID,
					JobNamespace: run.JobNamespace,
					JobName:      run.JobName,
					EventType:    run.EventType,
					EventTime:    run.EventTime,
					RunFacets:    run.RunFacets,
					JobFacets:    run.JobFacets,
				})
			}
		}
		stored, err := w.runsService.ProcessRunHistory(ctx, pluginRun.RunID, runHistoryInputs)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to process some run history entries")
		}
		runHistoryStored = stored
		log.Debug().Int("run_history_stored", runHistoryStored).Msg("Processed run history")
	}

	warnings, foundNothing := WithNothing(response.Warnings, nothing, leftOut > 0 && len(plugin.Catalogued(result)) == 0)
	summary := &plugin.RunSummary{
		AssetsCreated:      assetsCreated,
		AssetsUpdated:      assetsUpdated,
		AssetsDeleted:      len(response.StaleEntitiesRemoved),
		LineageCreated:     lineageCreated,
		DocumentationAdded: docsAdded,
		TotalEntities:      len(plugin.Catalogued(result)) + len(result.Lineage) + len(result.Documentation),
		Warnings:           warnings,
		FoundNothing:       foundNothing,
	}
	if response.Glossary != nil {
		summary.GlossaryTermsCreated = response.Glossary.TermsCreated
		summary.GlossaryTermsUpdated = response.Glossary.TermsUpdated
		summary.GlossaryTermsRemoved = response.Glossary.TermsRemoved
		summary.AssetsTermsLinked = response.Glossary.AssetsLinked
	}
	// Link assets to this schedule for preview lookups (non-fatal if it fails)
	if w.linkAssets && len(assetMRNs) > 0 {
		if err := w.service.LinkAssetsByMRN(ctx, *run.ScheduleID, assetMRNs); err != nil {
			log.Warn().
				Err(err).
				Str("run_id", run.ID).
				Str("schedule_id", *run.ScheduleID).
				Msg("Failed to link assets to schedule")
		}
	}

	err = w.service.SucceedJobRun(server, run.ID, summary)

	// The plugin run finishes last: whoever cancelled the run waits on it, and its status decides the notification, so a cancel that landed while the run was writing stands and is reported as a cancellation, with the summary of what was written.
	if errors.Is(err, ErrJobRunNotActive) || errors.Is(err, ErrJobRunNotFound) {
		log.Info().Str("run_id", run.ID).Msg("Job run cancelled while writing, leaving it cancelled")
		if err := w.runsService.CompleteRun(server, pluginRun.RunID, plugin.StatusCancelled, summary, ""); err != nil {
			log.Error().Err(err).Str("run_id", run.ID).Msg("Failed to save the end of a cancelled run")
		}
		return nil
	}
	if err := w.runsService.CompleteRun(server, pluginRun.RunID, plugin.StatusCompleted, summary, ""); err != nil {
		log.Error().Err(err).Str("run_id", run.ID).Msg("Failed to save the end of a run")
	}
	if err != nil {
		return fmt.Errorf("completing job run: %w", err)
	}

	log.Info().
		Str("run_id", run.ID).
		Int("assets_created", assetsCreated).
		Int("assets_updated", assetsUpdated).
		Int("lineage_deleted", response.LineageDeleted).
		Int("documentation_deleted", response.DocumentationDeleted).
		Msg("Job run completed successfully")

	return nil
}

// markPhase records a phase the run reached; a failure only loses the timestamp, so it never stops the run.
func (w *worker) markPhase(ctx context.Context, runID, phase string) {
	if err := w.service.MarkJobRunPhase(ctx, runID, phase); err != nil {
		log.Warn().Err(err).Str("run_id", runID).Str("phase", phase).Msg("Failed to record job run phase")
	}
}

func convertAssetExternalLinks(links []asset.ExternalLink) []map[string]string {
	result := make([]map[string]string, 0, len(links))
	for _, link := range links {
		result = append(result, map[string]string{
			"name": link.Name,
			"url":  link.URL,
		})
	}
	return result
}

// injectedValues reads back the string values a connection set, so everything leaving the worker can be swept for them.
func injectedValues(config map[string]interface{}, keys []string) []string {
	values := make([]string, 0, len(keys))
	for _, k := range keys {
		if v, ok := config[k].(string); ok && v != "" {
			values = append(values, v)
		}
	}
	return values
}

// redactor returns a function that sweeps each of values out of a message, as plugin.SecretRedactor does.
func redactor(values []string) func(string) string {
	return plugin.SecretRedactor(values)
}
