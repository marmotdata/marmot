// Package localrunner runs plugin tools for a Marmot that has no runner of its own. The server starts one child process, which is the same program serving over the same signed, mutually authenticated connection as any runner, and keeps it going while a pipeline has a tool or trigger switched on. The server itself never runs a tool.
//
// Not covered: a used approval may run again when a clock was wrong by about a month, when every clock at hand was behind as a server took over from one whose audit file it cannot read, or when the database's clock was behind and somebody then deleted the file.
//
// At most one local runner exists for a database. Its replica holds a Postgres advisory lock on a connection of its own, checks it every two seconds and kills the runner the moment it may be lost; a replica that takes the lock waits fifteen seconds before it starts one.
package localrunner

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	policyFileName = "local-runner-policy.yaml"
	auditDirName   = "audit"
	// maxPipelines is how many sources one runner can enrol.
	maxPipelines = 100
	// missedWindow is how recently an audit file must have been written to for its absence to be a fault. An older one may have been tidied away.
	missedWindow = 2 * time.Hour
	// auditKeptFor is how much older than the newest an audit file is before a start no longer reads it back. A policy's max_age is an hour at most.
	auditKeptFor = 30 * 24 * time.Hour
)

// maxAuditLines is how many lines an audit file may have for the next child to go on with it.
var maxAuditLines int64 = 100_000

// Serving is what the child connects to on this replica.
type Serving struct {
	Hub      *pluginserve.Hub
	Keyring  *pluginserve.Keyring
	Enroller *pluginserve.Enroller
	// Close stops the hub, unless it is shared with runners outside Marmot.
	Close func()
}

// Identity mints pipelines' tokens and names the subject they carry. *workloadidentity.Issuer satisfies it.
type Identity interface {
	runs.IdentityMinter
	PipelineSubject(name, id string) string
}

// Connections gives tools tokens for pipelines that sign in through a connection. *githubconnect.Providers satisfies it.
type Connections interface {
	CheckTool(ctx context.Context, config map[string]any, call githubconnect.ToolCall) (less *githubconnect.Error, err error)
	ToolToken(ctx context.Context, config map[string]any, call githubconnect.ToolCall) (*githubconnect.ToolToken, error)
	ToolRepositories(ctx context.Context, config map[string]any) ([]githubconnect.ToolRepository, error)
	ToolProblems(ctx context.Context, config map[string]any, on githubconnect.ToolsNow) []githubconnect.ToolProblem
}

// Options configures the local runner of one server.
type Options struct {
	// Enabled is plugins.local_runner.enabled.
	Enabled bool
	// Replica names this server in audit files, such as its host name.
	Replica string
	DB      *pgxpool.Pool
	// LockDSN reaches the database itself rather than a pooler.
	LockDSN   string
	Schedules *runs.ScheduleService
	// Encryptor is nil without an encryption key, and then nothing starts.
	Encryptor *crypto.Encryptor
	// Identity mints the tokens of pipelines that sign in with Marmot's identity. It is nil on a server without an issuer, and then their tools do not run.
	Identity Identity
	// Connections is nil on a server that connects to nothing, and then the tools of pipelines that sign in through a connection do not run.
	Connections Connections
	// Open starts the hub the child connects to, or returns the one already running. It is called only once something is switched on.
	Open func(ctx context.Context) (*Serving, error)
	// OpenOnEveryReplica has replicas without the lock open theirs too, so they can pass tools on to the one with it.
	OpenOnEveryReplica bool
	// Dir holds the policy file and the audit files.
	Dir              string
	AllowedFilePaths []string
	// DeniedFilePaths are the files holding the server's own secrets, which no plugin is pointed at.
	DeniedFilePaths []string
	// Tier3Approvals is how many people must approve a tool of the highest risk, 2 when unset.
	Tier3Approvals int
	// Held reports whether every agent is stopped. It is asked at every look and before every tool, and should read the switch from where it is kept, so a restart does not forget it. While it fails nothing new starts and what runs goes on. Never held when unset.
	Held func(ctx context.Context) (bool, error)
	// Command starts the child; Command when unset.
	Command func() (*exec.Cmd, error)
}

// Runner is the server's side of the local runner.
type Runner struct {
	opts    Options
	tools   *pipelinetools.Store
	system  *serviceaccount.System
	sup     *supervisor
	cancel  context.CancelFunc
	stopped chan struct{}
	saves   auditSaver
	minted  mintedTokens

	mu      sync.Mutex
	account string
	serving *Serving
	enrol   *enrolServer
	// triggers outlives the hubs in serving, and unfeed stops the present one from feeding it.
	triggers *pluginserve.TriggerFeed
	unfeed   func()

	// auditFile is the file this replica's children write while it holds the lock, and auditLines how many lines earlier children wrote to it.
	auditFile  string
	auditLines int64
	// faults are the harmed audit files the database lists, guarded by mu.
	faults []AuditFault
}

// New returns a runner that does nothing until Start.
func New(opts Options) *Runner {
	if opts.Command == nil {
		opts.Command = Command
	}
	if opts.Tier3Approvals == 0 {
		opts.Tier3Approvals = pluginserve.DefaultTier3Approvals
	}
	r := &Runner{
		opts:   opts,
		tools:  pipelinetools.NewStore(opts.DB, opts.Schedules),
		system: serviceaccount.NewSystem(opts.DB),

		triggers: pluginserve.NewTriggerFeed(),
	}
	r.saves.save = r.saveAuditHead
	r.sup = newSupervisor(r, pgLocker{dsn: opts.LockDSN, main: opts.DB}, startProcess(opts.Command, &r.minted))
	if !opts.Enabled {
		r.sup.state.Status = StatusDisabled
	}
	return r
}

// Start begins supervising. It does nothing when the local runner is switched off.
func (r *Runner) Start() {
	if !r.opts.Enabled || r.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.stopped = cancel, make(chan struct{})
	go func() {
		defer close(r.stopped)
		defer fault.Caught(nil, "Stopping the local runner failed")
		r.sup.run(ctx)
	}()
}

// Stop lets a running tool finish for a few seconds, stops the child and everything it started, gives up the lock and ends every subscription to triggers.
func (r *Runner) Stop() {
	defer r.triggers.Stop()
	if r.cancel == nil {
		return
	}
	r.cancel()
	<-r.stopped
}

// State is what the local runner is doing on this replica. Its messages name files and not where they are.
func (r *Runner) State() State {
	state := r.sup.current()
	r.mu.Lock()
	defer r.mu.Unlock()
	state.AuditFaults = slices.Clone(r.faults)
	// The log has the whole paths.
	state.Message = plugin.FileNames(state.Message, r.opts.Dir)
	for i := range state.Problems {
		state.Problems[i].Message = plugin.FileNames(state.Problems[i].Message, r.opts.Dir)
	}
	for i := range state.AuditFaults {
		state.AuditFaults[i].Message = plugin.FileNames(state.AuditFaults[i].Message, r.opts.Dir)
	}
	return state
}

// Tools is where what is switched on for each pipeline is kept.
func (r *Runner) Tools() *pipelinetools.Store { return r.tools }

// Hub routes tools to the local runner, or is nil while nothing is switched on or another replica runs it out of this one's reach.
func (r *Runner) Hub() *pluginserve.Hub {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.serving == nil {
		return nil
	}
	return r.serving.Hub
}

// ToolHub is the hub tools are sent through on this replica, looked up on each use since the local runner's own comes and goes with what is switched on. shared is the hub runners outside Marmot connect to, or nil where there is none; the local runner connects to it too.
func (r *Runner) ToolHub(shared *pluginserve.Hub) pluginserve.HubFunc {
	return func() *pluginserve.Hub {
		if shared != nil {
			return shared
		}
		return r.Hub()
	}
}

// SubscribeTriggers calls fn with every trigger event that reaches this replica, from now until the server stops or unsubscribe is called, whatever becomes of the local runner meanwhile: it may start later, restart, be switched off and on again, or move to another replica, which then gets its events. shared is as for ToolHub, and the local runner's events arrive there too, so each event comes once. TriggerFeed.Subscribe says how fn is called.
func (r *Runner) SubscribeTriggers(shared *pluginserve.Hub, fn pluginserve.TriggerSubscriber) (unsubscribe func()) {
	if shared != nil {
		return shared.SubscribeTriggers(fn)
	}
	return r.triggers.Subscribe(fn)
}

// Owner returns the account the local runner serves a pipeline as, and false when the pipeline's tools are off. It fails on a replica that can no longer be sure it holds the lock, so nothing is sent to a runner that should be gone.
func (r *Runner) Owner(ctx context.Context, schedule *runs.Schedule) (pluginserve.Owner, bool, error) {
	if !r.opts.Enabled {
		return pluginserve.Owner{}, false, nil
	}
	settings, err := r.tools.Get(ctx, schedule.ID)
	if err != nil || !settings.On() {
		return pluginserve.Owner{}, false, err
	}
	if err := r.sup.mayRoute(); err != nil {
		return pluginserve.Owner{}, false, err
	}
	id, err := r.accountID(ctx)
	if err != nil {
		return pluginserve.Owner{}, false, err
	}
	return pluginserve.Owner{Type: string(auth.PrincipalTypeServiceAccount), ID: id}, true, nil
}

// startLimit is how long a replica waiting for the lock is taken to be about to serve: a server that stopped without giving the lock up loses it well within this.
const startLimit = time.Minute

// Starting says about a pipeline whose tools nothing serves whether this runner is to serve them, and whether it is about to. Neither holds for a pipeline with no tools on or one a runner outside Marmot serves. A runner that is stuck, such as on a mistake in its policy, is not starting.
func (r *Runner) Starting(ctx context.Context, pipeline string) (on, starting bool, err error) {
	if !r.opts.Enabled {
		return false, false, nil
	}
	schedule, err := r.opts.Schedules.GetScheduleByName(ctx, pipeline)
	if errors.Is(err, runs.ErrScheduleNotFound) {
		return false, false, nil
	}
	if err != nil || schedule.Served() {
		return false, false, err
	}
	settings, err := r.tools.Get(ctx, schedule.ID)
	if err != nil || settings == nil || len(settings.Tools) == 0 {
		return false, false, err
	}
	return true, r.sup.current().starting(pipeline, time.Now()), nil
}

// starting reports whether the runner in this state is on its way to serving a pipeline that has tools on.
func (s State) starting(pipeline string, now time.Time) bool {
	if slices.ContainsFunc(s.Problems, func(p Problem) bool { return p.Pipeline == pipeline }) {
		return false
	}
	switch s.Status {
	case StatusIdle:
		// It has not looked since the tools were switched on or the server started
		return true
	case StatusWaiting:
		return s.Message == "" && now.Sub(s.Since) < startLimit
	case StatusLeading:
		// A child that finishes what it runs is about to be replaced
		return s.Message == "" || strings.HasPrefix(s.Message, "starting") || s.Message == "reconnecting" || s.Message == finishingMessage
	}
	return false
}

// accountID is the system account the child enrols as, made the first time something is switched on.
func (r *Runner) accountID(ctx context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account != "" {
		return r.account, nil
	}
	id, err := r.system.EnsureLocalRunner(ctx)
	if err != nil {
		return "", err
	}
	r.account = id
	return id, nil
}

// want reads what is switched on, leaving out the pipelines that cannot be served with the reason for each.
func (r *Runner) want(ctx context.Context) (*wanted, error) {
	if err := r.readFaults(ctx); err != nil {
		return nil, err
	}
	enabled, err := r.tools.ListEnabled(ctx)
	if err != nil {
		return nil, err
	}
	w := &wanted{noKey: r.opts.Encryptor == nil}
	if len(enabled) == 0 {
		return w, nil
	}
	// Until the plugins are loaded every pipeline would look as if its plugin were missing.
	if !plugin.GetLoadState().Ready() {
		return w, nil
	}
	if w.held, err = r.held(ctx); err != nil {
		return nil, err
	}
	for _, settings := range enabled {
		schedule, err := r.opts.Schedules.GetSchedule(ctx, settings.ScheduleID)
		if errors.Is(err, runs.ErrScheduleNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		p, err := r.pipelineFor(schedule, settings)
		if err == nil && len(w.pipelines) == maxPipelines {
			err = fmt.Errorf("the local runner serves at most %d pipelines", maxPipelines)
		}
		if err != nil {
			w.problems = append(w.problems, Problem{Pipeline: schedule.Name, Message: err.Error()})
			continue
		}
		w.pipelines = append(w.pipelines, *p)
	}
	if len(w.pipelines) == 0 || w.noKey {
		return w, nil
	}

	policy, err := os.ReadFile(r.policyFile())
	if err == nil {
		err = checkOwn(r.policyFile())
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// The child reads it too and says what is wrong.
		policy = []byte(err.Error())
	} else if err != nil {
		policy = []byte(pluginserve.DefaultLocalPolicy)
	}
	data, err := json.Marshal(struct {
		Pipelines []pipeline
		Policy    []byte
	}{w.pipelines, policy})
	if err != nil {
		return nil, errors.New("the settings of a pipeline with tools on do not encode")
	}
	sum := sha256.Sum256(data)
	w.fingerprint = hex.EncodeToString(sum[:])
	return w, nil
}

func (r *Runner) pipelineFor(schedule *runs.Schedule, settings *pipelinetools.Settings) (*pipeline, error) {
	if err := settings.CheckNames(); err != nil {
		return nil, err
	}
	meta, binary, err := pipelinetools.Eligible(schedule)
	if err != nil {
		return nil, err
	}
	// A copy is decrypted, so whoever holds the schedule can ask again and its secrets stay as they are stored.
	own := *schedule
	own.Config = maps.Clone(schedule.Config)
	schedule = &own
	if err := runs.DecryptScheduleConfig(schedule, r.opts.Encryptor); err != nil {
		log.Debug().Err(err).Str("pipeline", schedule.Name).Msg("Could not decrypt a pipeline's settings for the local runner")
		return nil, errors.New("its stored credentials could not be decrypted")
	}
	if err := plugin.CheckConfigFiles(schedule.PluginID, schedule.Config); err != nil {
		return nil, err
	}
	config, connected, err := r.withoutGrant(schedule)
	if err != nil {
		return nil, err
	}
	tools := settings.Tools
	if connected != nil {
		if len(settings.Triggers) > 0 {
			return nil, pipelinetools.CanWatch(schedule)
		}
		tools = pipelinetools.OnlyReads(meta, tools)
	}
	// Written into the settings, so the child and the binding both have the audience the server mints for.
	audience, err := plugin.BindIdentityAudience(schedule.PluginID, config)
	switch {
	case err != nil:
		return nil, err
	case audience != "" && r.opts.Identity == nil:
		return nil, fmt.Errorf("%w: %w", pipelinetools.ErrNotEligible, runs.ErrNoIssuer)
	case audience != "" && len(settings.Triggers) > 0:
		return nil, pipelinetools.ErrNoEvents
	}
	return &pipeline{
		ID: schedule.ID, Name: schedule.Name, FormerNames: settings.FormerNames(schedule.Name), PluginID: schedule.PluginID,
		PluginPath: binary.Path, PluginSHA256: binary.SHA256,
		Config: config, Tools: tools, Triggers: settings.Triggers, connected: connected,
	}, nil
}

// connectionKeyPurpose names what the key that stands in for a grant is for.
const connectionKeyPurpose = "marmot local runner connection v1"

// withoutGrant is a pipeline's decrypted settings as its runner may have them. A grant stays in the server: in its place is a keyed digest, by which the runner knows to ask for a token and what was planned before somebody connected again no longer holds. connected is the settings with the grant, nil for a pipeline that signs in another way.
func (r *Runner) withoutGrant(schedule *runs.Schedule) (config, connected map[string]any, err error) {
	if schedule.PluginID != githubconnect.PluginID {
		return schedule.Config, nil, nil
	}
	config = maps.Clone(schedule.Config)
	if !githubconnect.UsesConnection(schedule.PluginID, schedule.Config) {
		githubconnect.DeleteConfigKey(config, githubconnect.ConnectionKey)
		return config, nil, nil
	}
	if r.opts.Encryptor == nil {
		return nil, nil, errors.New("the local runner needs an encryption key")
	}
	key, err := r.opts.Encryptor.DeriveKey(connectionKeyPurpose)
	if err != nil {
		return nil, nil, err
	}
	mac := hmac.New(sha256.New, key)
	for _, k := range slices.Sorted(maps.Keys(config)) {
		if strings.EqualFold(k, githubconnect.ConnectionKey) {
			_, _ = fmt.Fprintf(mac, "%s\x00%v\x00", k, config[k])
		}
	}
	githubconnect.SetConfigKey(config, githubconnect.ConnectionKey, hex.EncodeToString(mac.Sum(nil)))
	return config, schedule.Config, nil
}

// ReadGap is what the settings of a pipeline lack for a tool to read anything, empty when nothing does.
func (r *Runner) ReadGap(ctx context.Context, pipelineID, tool string) (plugin.ReadGap, error) {
	schedule, err := r.opts.Schedules.GetSchedule(ctx, pipelineID)
	if err != nil {
		return plugin.ReadGap{}, err
	}
	return pipelinetools.ReadGap(schedule, tool), nil
}

// bindingKeyPurpose names what the key that hashes pipelines' settings is for.
const bindingKeyPurpose = "marmot local runner pipeline binding v1"

func (r *Runner) bindingKey() ([]byte, error) {
	if r.opts.Encryptor == nil {
		return nil, errors.New("the local runner needs an encryption key")
	}
	return r.opts.Encryptor.DeriveKey(bindingKeyPurpose)
}

// Binding says what a pipeline's tools would act on now: its id and a keyed hash of its settings as its runner is given them. Every replica answers the same, whether or not it runs the runner. It fails for a pipeline a runner outside Marmot serves.
func (r *Runner) Binding(ctx context.Context, pipelineID string) (*pluginserve.Binding, error) {
	schedule, err := r.opts.Schedules.GetSchedule(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	p, err := r.pipelineFor(schedule, &pipelinetools.Settings{})
	if err != nil {
		return nil, err
	}
	return r.bindingOf(p)
}

func (r *Runner) bindingOf(p *pipeline) (*pluginserve.Binding, error) {
	key, err := r.bindingKey()
	if err != nil {
		return nil, err
	}
	return pluginserve.NewBinding(key, p.ID, p.PluginID, p.Config)
}

func (r *Runner) policyFile() string { return filepath.Join(r.opts.Dir, policyFileName) }

func (r *Runner) auditDir() string { return filepath.Join(r.opts.Dir, auditDirName) }

func (r *Runner) openOnEveryReplica() bool { return r.opts.OpenOnEveryReplica }

// open starts the hub and the enrolment endpoint.
func (r *Runner) open(ctx context.Context) error {
	serving, err := r.opts.Open(ctx)
	if err != nil {
		return err
	}
	enrol, err := startEnrolServer(r.validateKey, func(ctx context.Context, principal auth.Principal, credential auth.Credential, in pluginserve.EnrolInput) (*pluginserve.EnrolResult, error) {
		return serving.Enroller.EnrolLocal(ctx, principal, credential, in, r.mayServe)
	}, func(ctx context.Context, nonce []byte, audience string) (string, error) {
		return r.mintIdentity(ctx, serving.Hub, nonce, audience)
	}, func(ctx context.Context, nonce []byte) (*pluginserve.ConnectionToken, error) {
		return r.mintConnection(ctx, serving.Hub, nonce)
	})
	if err != nil {
		serving.Close()
		return err
	}
	r.mu.Lock()
	r.serving, r.enrol, r.unfeed = serving, enrol, serving.Hub.FeedTriggers(r.triggers)
	r.mu.Unlock()
	return nil
}

func (r *Runner) close() {
	r.mu.Lock()
	serving, enrol, unfeed := r.serving, r.enrol, r.unfeed
	r.serving, r.enrol, r.unfeed = nil, nil, nil
	r.mu.Unlock()
	if enrol != nil {
		enrol.stop()
	}
	if serving != nil {
		serving.Close()
		unfeed()
	}
}

// validateKey accepts the local runner's own credential and no other, whatever it may do elsewhere.
func (r *Runner) validateKey(ctx context.Context, key string) (*serviceaccount.ServiceAccount, error) {
	id, err := r.accountID(ctx)
	if err != nil {
		return nil, err
	}
	sa, err := r.system.ValidateKey(ctx, key)
	if err != nil {
		return nil, err
	}
	if sa.ID != id {
		return nil, serviceaccount.ErrKeyNotFound
	}
	return sa, nil
}

// mayServe refuses the child any pipeline but one that has tools on now and that it can serve.
func (r *Runner) mayServe(ctx context.Context, name, pluginID string) error {
	schedule, err := r.opts.Schedules.GetScheduleByName(ctx, name)
	if err != nil {
		return fmt.Errorf("pipeline %q was not found", name)
	}
	if schedule.PluginID != pluginID {
		return fmt.Errorf("pipeline %q does not use plugin %s", name, pluginID)
	}
	settings, err := r.tools.Get(ctx, schedule.ID)
	if err != nil {
		return err
	}
	if !settings.On() {
		return fmt.Errorf("pipeline %q has no tools switched on", name)
	}
	if err := settings.CheckNames(); err != nil {
		return err
	}
	_, _, err = pipelinetools.Eligible(schedule)
	return err
}

func (r *Runner) tookLock() { r.auditFile, r.auditLines = "", 0 }

// prepare readies the policy file, the audit file and a new credential, the only one that works from here on.
func (r *Runner) prepare(ctx context.Context, w *wanted) (*frame, error) {
	if err := r.ensurePolicyFile(); err != nil {
		return nil, err
	}
	audit, err := r.nextAudit(ctx)
	if err != nil {
		return nil, err
	}
	// Reading a long audit log takes a while, and only the holder of the lock may replace the credential.
	if err := r.sup.mayRoute(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	account, err := r.system.EnsureLocalRunner(ctx)
	if err != nil {
		return nil, err
	}
	key, err := r.system.RotateKey(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("making the local runner's credential: %w", err)
	}
	bindingKey, err := r.bindingKey()
	if err != nil {
		return nil, err
	}
	// Absolute, so what the child compares them with does not depend on where it runs.
	pluginsDir, err := filepath.Abs(plugin.PluginsDir())
	if err != nil {
		return nil, err
	}
	cacheDir, err := filepath.Abs(plugin.CacheDir())
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.account = account
	f := &frame{
		Version:          frameVersion,
		APIKey:           key,
		EnrolURL:         r.enrol.url(enrolPath),
		EnrolCertSHA256:  r.enrol.certSum,
		IdentityURL:      r.enrol.url(identityPath),
		ConnectionURL:    r.enrol.url(connectionPath),
		PolicyFile:       r.policyFile(),
		Tier3Approvals:   r.opts.Tier3Approvals,
		Audit:            *audit,
		AllowedFilePaths: r.opts.AllowedFilePaths,
		DeniedFilePaths:  r.opts.DeniedFilePaths,
		PluginsDir:       pluginsDir,
		PluginCacheDir:   cacheDir,
		LogLevel:         zerolog.GlobalLevel().String(),
		Pipelines:        w.pipelines,
		BindingKey:       bindingKey,
	}
	for _, g := range r.serving.Keyring.Generations() {
		f.CAFingerprints = append(f.CAFingerprints, g.CAFingerprint)
	}
	return f, nil
}

func (r *Runner) held(ctx context.Context) (bool, error) {
	if r.opts.Held == nil {
		return false, nil
	}
	held, err := r.opts.Held(ctx)
	if err != nil {
		return false, fmt.Errorf("reading whether every agent is stopped: %w", err)
	}
	return held, nil
}

// MayRunTool refuses every tool, wherever it is served, while every agent is stopped, and one that is not switched on now, whatever the running child was told when it started. What else a pipeline served from outside Marmot may do is that runner's to decide.
func (r *Runner) MayRunTool(ctx context.Context, source, tool string) error {
	held, err := r.held(ctx)
	if err != nil {
		return err
	}
	if held {
		return status.Error(codes.PermissionDenied, "refused: every agent is stopped, and no tool runs until they are resumed")
	}
	schedule, err := r.opts.Schedules.GetScheduleByName(ctx, source)
	if errors.Is(err, runs.ErrScheduleNotFound) {
		return status.Errorf(codes.PermissionDenied, "refused: pipeline %q was not found", source)
	}
	if err != nil {
		return err
	}
	if schedule.Served() {
		return nil
	}
	settings, err := r.tools.Get(ctx, schedule.ID)
	if err != nil {
		return err
	}
	if !slices.Contains(settings.Tools, tool) {
		return status.Errorf(codes.PermissionDenied, "refused: tool %q is switched off for pipeline %q", tool, source)
	}
	if err := settings.CheckNames(); err != nil {
		return status.Errorf(codes.PermissionDenied, "refused: %v", err)
	}
	return nil
}

// ensurePolicyFile writes the default policy when there is none, and never touches one that is there.
func (r *Runner) ensurePolicyFile() error {
	if err := os.MkdirAll(r.auditDir(), 0o700); err != nil {
		return shownError{fmt.Errorf("the local runner needs to write to %s: %w", r.opts.Dir, err)}
	}
	for _, dir := range []string{r.opts.Dir, r.auditDir()} {
		if err := plugin.CheckOwnership(dir); err != nil {
			return shownError{fmt.Errorf("the local runner's directory could be changed by others: %w; fix it with chmod go-w and make sure this user or root owns it, or, when it is the root of a volume, set %s to a directory inside the volume and let Marmot create it", err, plugin.PluginsDirEnvVar)}
		}
	}
	if err := checkAbove(r.opts.Dir); err != nil {
		return shownError{err}
	}
	f, err := os.OpenFile(r.policyFile(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return shownError{fmt.Errorf("writing the local runner's policy file: %w", err)}
	}
	_, err = f.WriteString(pluginserve.DefaultLocalPolicy)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(r.policyFile())
		return shownError{fmt.Errorf("writing the local runner's policy file: %w", err)}
	}
	log.Info().Str("file", r.policyFile()).Msg("Wrote the local runner's policy file; edit it to narrow what plugin tools may do")
	return nil
}

// fileSafe is what may appear in an audit file's name.
var fileSafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (r *Runner) auditHead(path, head string, lines int64) {
	r.saves.note(filepath.Base(path), head, lines+r.auditLines)
}

// ended revokes the credential of a child that is gone and saves what its audit log came to.
func (r *Runner) ended() {
	ctx, cancel := context.WithTimeout(context.Background(), prepareTimeout)
	defer cancel()
	_ = r.saves.flush(ctx)
	r.mu.Lock()
	account := r.account
	r.mu.Unlock()
	if account == "" {
		return
	}
	if err := r.system.RevokeKeys(ctx, account); err != nil {
		log.Warn().Err(err).Msg("Could not revoke the local runner's credential; its next start will")
	}
}

// auditSaver writes audit heads to the database without holding up whoever reports them, keeping only the latest of each file.
type auditSaver struct {
	save func(ctx context.Context, file, head string, lines int64) error

	mu      sync.Mutex
	pending map[string]auditMark
	saving  bool
	// writing is held while a batch is written, so flush also waits for one under way.
	writing sync.Mutex
}

type auditMark struct {
	head  string
	lines int64
}

func (a *auditSaver) note(file, head string, lines int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		a.pending = map[string]auditMark{}
	}
	a.pending[file] = auditMark{head, lines}
	if a.saving {
		return
	}
	a.saving = true
	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := a.flush(ctx)
			cancel()
			if err != nil {
				time.Sleep(5 * time.Second)
			}
			a.mu.Lock()
			if len(a.pending) == 0 {
				a.saving = false
				a.mu.Unlock()
				return
			}
			a.mu.Unlock()
		}
	}()
}

// flush writes everything noted so far. What fails is kept for the next time unless something newer came in.
func (a *auditSaver) flush(ctx context.Context) error {
	a.writing.Lock()
	defer a.writing.Unlock()
	a.mu.Lock()
	batch := a.pending
	a.pending = nil
	a.mu.Unlock()
	var failed error
	for file, m := range batch {
		if err := fault.Try(nil, "Recording the local runner's audit log failed", func() error { return a.save(ctx, file, m.head, m.lines) }); err != nil {
			failed = err
			a.mu.Lock()
			if _, newer := a.pending[file]; !newer {
				if a.pending == nil {
					a.pending = map[string]auditMark{}
				}
				a.pending[file] = m
			}
			a.mu.Unlock()
		}
	}
	if failed != nil {
		log.Warn().Err(failed).Msg("Could not record the local runner's audit log in the database; trying again")
	}
	return failed
}
