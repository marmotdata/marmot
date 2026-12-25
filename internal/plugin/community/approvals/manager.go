package approvals

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"github.com/sigstore/sigstore-go/pkg/root"
	"oras.land/oras-go/v2/registry"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community"
	"github.com/marmotdata/marmot/internal/plugin/index"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/internal/plugin/sigstore"
	"github.com/marmotdata/marmot/pkg/config"
)

// Errors a caller tells apart.
var (
	// ErrDisabled is returned, wrapped, when community plugins are not enabled on this server.
	ErrDisabled = errors.New("community plugins are not enabled")
	// ErrSandbox is returned, wrapped, when this machine cannot sandbox plugins at the level the operator demands.
	ErrSandbox = errors.New("community plugins cannot be sandboxed here")
	// ErrChanged is returned, wrapped, when what Marmot fetches differs from what the administrator reviewed.
	ErrChanged = errors.New("community plugin changed since it was reviewed")
	// ErrNotAllowed is returned, wrapped, for a version the operator's allowlist does not name.
	ErrNotAllowed = errors.New("community plugin version not on the allowlist")
	// ErrExists is returned, wrapped, when approving a plugin that is already approved.
	ErrExists = errors.New("community plugin already approved")
	// ErrNotApproved is returned, wrapped, for a plugin that is not approved or is disabled.
	ErrNotApproved = errors.New("community plugin not approved")
)

// Config configures a Manager.
type Config struct {
	DB *pgxpool.Pool
	// ListenDSN reaches the database itself, since a pooler never passes notifications on; the address of DB by default.
	ListenDSN string
	Settings  config.CommunityPluginsConfig
	// CacheDir overrides where plugin binaries are kept.
	CacheDir string
	// PlainHTTP talks to registries without TLS, for tests.
	PlainHTTP bool
	// TrustedRoot replaces the Sigstore trusted root the settings name, for tests.
	TrustedRoot root.TrustedMaterial
	// HTTPClient reads the plugin registry and an allowlist URL.
	HTTPClient *http.Client
	// Probe replaces the sandbox self-test, for tests.
	Probe func() sandbox.Status
	// Registry is where approved plugins are registered; the global registry by default.
	Registry *plugin.Registry
	// PublicRegistryURL is the registry whose listing is public, config.DefaultCommunityRegistryURL by default; replaced in tests.
	PublicRegistryURL string
	// OwnEndpoints, OwnPorts and OwnDirs are this Marmot's own endpoints, ports and socket directories, from OwnAddresses, which no community plugin reaches.
	OwnEndpoints []string
	OwnPorts     []int
	OwnDirs      []string
}

// Manager owns which community plugins this Marmot runs, at which version.
type Manager struct {
	cfg        Config
	store      *store
	opts       plugin.CommunityOptions
	maxBinary  int64
	optsErr    error
	sandboxErr error
	status     sandbox.Status

	verifierOnce sync.Once
	verifierV    *sigstore.Verifier
	verifierErr  error

	mu           sync.Mutex
	loaded       map[string]string
	locks        map[string]*sync.Mutex
	allowlist    Allowlist
	allowlistAt  time.Time
	allowlistErr error
	// blocks are the community statements of the last plugin index verified.
	blocks *index.CommunityBlocks
	// listing is the public registry's listing as last fetched, at listingAt.
	listing        []RegistryEntry
	listingAt      time.Time
	listingFetched bool
}

// New returns a Manager. A server with community plugins enabled whose sandbox self-test does not pass at the minimum level still gets one, which refuses every approval and run and reports why.
func New(cfg Config) *Manager {
	if cfg.Registry == nil {
		cfg.Registry = plugin.GetRegistry()
	}
	if cfg.Probe == nil {
		cfg.Probe = plugin.SandboxStatus
	}
	m := &Manager{cfg: cfg, store: &store{db: cfg.DB}, loaded: map[string]string{}, locks: map[string]*sync.Mutex{}}
	m.opts, m.optsErr = CommunityOptions(cfg.Settings)
	m.opts.OwnEndpoints = append(m.opts.OwnEndpoints, cfg.OwnEndpoints...)
	m.opts.OwnPorts = append(m.opts.OwnPorts, cfg.OwnPorts...)
	m.opts.ProtectedDirs = append(m.opts.ProtectedDirs, cfg.OwnDirs...)
	if m.optsErr == nil {
		m.maxBinary, m.optsErr = MaxBinaryBytes(cfg.Settings)
	}
	if cfg.Settings.Enabled {
		m.status = cfg.Probe()
		m.sandboxErr = SandboxReady(m.status, m.opts.MinimumLevel)
		if m.sandboxErr != nil {
			log.Error().Err(m.sandboxErr).Msg("Community plugins are enabled but cannot run on this machine; approvals and runs of community plugins are refused")
		} else if note := m.status.LimitsNote(); note != "" {
			log.Info().Msg(note)
		}
	}
	return m
}

// Enabled reports whether community plugins are switched on, whether or not they can run here.
func (m *Manager) Enabled() bool { return m.cfg.Settings.Enabled }

// usable refuses everything when community plugins are off or cannot be sandboxed.
func (m *Manager) usable() error {
	if !m.cfg.Settings.Enabled {
		return fmt.Errorf("%w on this server: an operator turns them on with plugins.community.enabled", ErrDisabled)
	}
	if m.optsErr != nil {
		return m.optsErr
	}
	return m.sandboxErr
}

// Status is the state of community plugins on this server.
type Status struct {
	Enabled bool `json:"enabled"`
	// Ready is set when plugins can be approved and run; Reason says why not otherwise.
	Ready  bool   `json:"ready"`
	Reason string `json:"reason,omitempty"`
	// SandboxLevel is how strongly this machine confines a plugin, and SandboxReason why not more strongly.
	SandboxLevel  string `json:"sandbox_level,omitempty"`
	SandboxReason string `json:"sandbox_reason,omitempty"`
	MinimumLevel  string `json:"minimum_level"`
	// ResourceLimits is how plugins' memory and processes are held to their limits, cgroup or watchdog; with watchdog the limits are best-effort, and ResourceLimitsReason says why and what gives exact ones.
	ResourceLimits       string `json:"resource_limits,omitempty"`
	ResourceLimitsReason string `json:"resource_limits_reason,omitempty"`
	// Platform is the server's operating system and architecture; on one with no sandbox, DockerCommand is how to run community plugins instead.
	Platform      string `json:"platform"`
	DockerCommand string `json:"docker_command,omitempty"`
	RegistryURL   string `json:"registry_url"`
} // @name CommunityPluginStatus

// Status reports the state of community plugins on this server.
func (m *Manager) Status() Status {
	s := Status{
		Enabled:      m.cfg.Settings.Enabled,
		MinimumLevel: string(m.opts.MinimumLevel),
		Platform:     runtime.GOOS + "/" + runtime.GOARCH,
		RegistryURL:  m.cfg.Settings.RegistryURL,
	}
	if m.cfg.Settings.Enabled {
		s.SandboxLevel, s.SandboxReason, s.ResourceLimits = string(m.status.Level), m.status.Reason, string(m.status.Resources)
		if m.status.BestEffort() {
			s.ResourceLimitsReason = m.status.ResourcesReason
		}
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		s.DockerCommand = sandbox.DockerAdvice
	}
	if err := m.usable(); err != nil {
		s.Reason = err.Error()
	} else {
		s.Ready = true
	}
	return s
}

func (m *Manager) httpClient() *http.Client {
	if m.cfg.HTTPClient != nil {
		return m.cfg.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (m *Manager) repository(ref string) (registry.Repository, error) {
	return install.Repository(ref, m.cfg.PlainHTTP)
}

func (m *Manager) verifier() (*sigstore.Verifier, error) {
	m.verifierOnce.Do(func() {
		trusted := m.cfg.TrustedRoot
		if trusted == nil {
			trusted, m.verifierErr = sigstore.TrustedRoot(m.cfg.Settings.Sigstore.TrustedRoot)
			if m.verifierErr != nil {
				return
			}
		}
		m.verifierV, m.verifierErr = sigstore.NewVerifier(trusted)
	})
	return m.verifierV, m.verifierErr
}

// currentAllowlist returns the operator's allowlist, read again when it is more than a few minutes old.
func (m *Manager) currentAllowlist(ctx context.Context, fresh bool) (Allowlist, error) {
	if m.cfg.Settings.Allowlist == "" {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if fresh || m.allowlistAt.IsZero() || time.Since(m.allowlistAt) > 5*time.Minute {
		list, err := LoadAllowlist(ctx, m.cfg.Settings.Allowlist, m.cfg.HTTPClient)
		m.allowlistAt = time.Now()
		if err == nil || m.allowlist == nil {
			m.allowlist, m.allowlistErr = list, err
		} else {
			log.Warn().Err(err).Msg("Could not read the community plugin allowlist again; keeping the last one read")
		}
	}
	if m.allowlistErr != nil {
		return nil, m.allowlistErr
	}
	return m.allowlist, nil
}

func (m *Manager) checkAllowlist(ctx context.Context, id, digest string, fresh bool) error {
	list, err := m.currentAllowlist(ctx, fresh)
	if err != nil {
		return err
	}
	if list == nil {
		// An empty allowlist file still means "these and no others".
		if m.cfg.Settings.Allowlist != "" {
			return fmt.Errorf("%w: the operator's allowlist (plugins.community.allowlist) names no plugin versions, so %s@%s cannot be approved or run", ErrNotAllowed, id, digest)
		}
		return nil
	}
	if !list.Allows(id, digest) {
		return fmt.Errorf("%w: the operator of this Marmot allows only the plugin versions listed in plugins.community.allowlist, and %s@%s is not one of them. Ask them to add that line", ErrNotAllowed, id, digest)
	}
	return nil
}

// AllowedByOperator reports whether the operator's allowlist lets id at digest be approved: true when there is no allowlist, false when it cannot be read.
func (m *Manager) AllowedByOperator(ctx context.Context, id, digest string) bool {
	return m.checkAllowlist(ctx, id, digest, false) == nil
}

// List returns every approved community plugin.
func (m *Manager) List(ctx context.Context) ([]Record, error) {
	return m.store.list(ctx)
}

// Get returns one approved plugin, or nil.
func (m *Manager) Get(ctx context.Context, id string) (*Record, error) {
	return m.store.get(ctx, id)
}

// Events returns what was done to a plugin, newest first.
func (m *Manager) Events(ctx context.Context, id string, limit int) ([]Event, error) {
	return m.store.events(ctx, id, limit)
}

// ApproveRequest is an administrator's approval of exactly what they were shown.
type ApproveRequest struct {
	// Ref and Identity are what was resolved: namespace/name, or an image with the repository that signs it.
	Ref      string `json:"ref"`
	Identity string `json:"identity,omitempty"`
	// Digest and Permissions are those of the review the administrator saw.
	Digest      string                `json:"digest"`
	Permissions pluginsdk.Permissions `json:"permissions"`
} // @name ApproveCommunityPluginRequest

// UpdateRequest approves another version of a plugin already approved.
type UpdateRequest struct {
	// Ref is the new image, for a plugin not in the registry; empty takes the registry's latest version.
	Ref         string                `json:"ref,omitempty"`
	Digest      string                `json:"digest"`
	Permissions pluginsdk.Permissions `json:"permissions"`
	// AllowDowngrade approves a version that is not newer than the approved one, which is refused otherwise.
	AllowDowngrade bool `json:"allow_downgrade,omitempty"`
} // @name UpdateCommunityPluginRequest

// matchesReview refuses an approval of anything other than what was reviewed.
func matchesReview(review *Review, digest string, permissions pluginsdk.Permissions) error {
	if digest != review.Digest {
		return fmt.Errorf("%w: you reviewed %s, but %s is now %s. Review it again before approving", ErrChanged, digest, review.ID, review.Digest)
	}
	if !permissions.Equal(review.Permissions) {
		return fmt.Errorf("%w: the permissions you reviewed are not the ones %s@%s declares. Review it again before approving", ErrChanged, review.ID, review.Version)
	}
	return nil
}

// Approve approves the plugin ref names at exactly the digest and permissions the administrator was shown. Marmot fetches and verifies it again, refuses if anything differs, installs it, checks the permissions the binary itself declares in the sandbox, and registers it.
func (m *Manager) Approve(ctx context.Context, req ApproveRequest, actor string) (*Record, error) {
	if err := m.usable(); err != nil {
		return nil, err
	}
	review, err := m.Resolve(ctx, req.Ref, req.Identity)
	if err != nil {
		return nil, err
	}
	if review.Installed != nil {
		return nil, fmt.Errorf("%w: %s is already approved at version %s; update it instead", ErrExists, review.ID, review.Installed.Version)
	}
	rec := recordFrom(review, actor)
	return m.approve(ctx, review, rec, req.Digest, req.Permissions, "", ActionApproved)
}

// ApproveUpdate approves another version of an approved plugin, at exactly the digest and permissions the administrator was shown. The new version must be signed by the same repository, owned by the same account, as the approved one. Nothing is ever updated without this.
func (m *Manager) ApproveUpdate(ctx context.Context, id string, req UpdateRequest, actor string) (*Record, error) {
	if err := m.usable(); err != nil {
		return nil, err
	}
	review, err := m.ResolveUpdate(ctx, id, req.Ref)
	if err != nil {
		return nil, err
	}
	installed := review.Installed
	if installed.Digest == review.Digest && installed.Enabled {
		return nil, fmt.Errorf("%w: %s is already approved at %s", ErrExists, id, review.Digest)
	}
	if installed.Digest != review.Digest && !newerVersion(review.Version, installed.Version) && !req.AllowDowngrade {
		return nil, fmt.Errorf("%w: %s %s is not newer than the approved %s; approve it with allow_downgrade (--allow-downgrade) to go back to it", ErrInvalid, id, review.Version, installed.Version)
	}
	rec := recordFrom(review, actor)
	return m.approve(ctx, review, rec, req.Digest, req.Permissions, installed.Digest, ActionUpdated)
}

// ResolveUpdate works out the review of a newer version of an approved plugin: the registry's latest for a listed plugin, or the image ref names for one approved from its image, held to the repository and account IDs and the signing workflow recorded when it was first approved.
func (m *Manager) ResolveUpdate(ctx context.Context, id, ref string) (*Review, error) {
	installed, err := m.store.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if installed == nil {
		return nil, fmt.Errorf("%w: %s is not approved, so there is nothing to update", ErrNotApproved, id)
	}
	var in *resolveInput
	if ref == "" && installed.Tier == TierCommunity {
		if in, err = m.resolveInput(ctx, id, ""); err != nil {
			return nil, err
		}
	} else {
		if ref == "" {
			return nil, fmt.Errorf("%w: %s was approved from its image, so name the new image, such as %s:v<version>", ErrInvalid, id, installed.OCIRepository)
		}
		if in, err = m.resolveInput(ctx, ref, installed.SourceRepository); err != nil {
			return nil, err
		}
		in.tier = installed.Tier
	}
	in.identity.OwnerID, in.identity.RepositoryID = installed.OwnerID, installed.RepositoryID
	if installed.SignerWorkflow != "" {
		in.identity.Workflow = installed.SignerWorkflow
	}
	review, err := m.review(ctx, in)
	if err != nil {
		return nil, err
	}
	if review.ID != id {
		return nil, fmt.Errorf("%w: %s is the plugin %s, not %s", ErrInvalid, ref, review.ID, id)
	}
	if review.Digest != installed.Digest && !newerVersion(review.Version, installed.Version) {
		review.warn(fmt.Sprintf("This version, %s, is not newer than the approved %s. Going back to it needs to be asked for.", review.Version, installed.Version), Notice{Kind: NoticeDowngrade, Value: installed.Version})
	}
	return review, nil
}

// newerVersion reports whether version is a later semantic version than installed; a version that does not parse is never newer.
func newerVersion(version, installed string) bool {
	next, err := semver.NewVersion(version)
	if err != nil {
		return false
	}
	current, err := semver.NewVersion(installed)
	if err != nil {
		return false
	}
	return next.GreaterThan(current)
}

func recordFrom(review *Review, actor string) Record {
	return Record{
		ID:               review.ID,
		Version:          review.Version,
		Digest:           review.Digest,
		OCIRepository:    review.OCIRepository,
		SourceRepository: review.Repository.Name,
		SignerWorkflow:   review.Workflow,
		OwnerID:          review.Repository.OwnerID,
		RepositoryID:     review.Repository.ID,
		Tier:             review.Tier,
		Permissions:      review.Permissions,
		Manifest:         review.Manifest,
		Enabled:          true,
		ApprovedBy:       actor,
	}
}

func (m *Manager) approve(ctx context.Context, review *Review, rec Record, digest string, permissions pluginsdk.Permissions, expect, action string) (*Record, error) {
	refuse := func(err error) (*Record, error) {
		if recErr := m.store.record(ctx, Event{PluginID: rec.ID, Action: ActionRefused, Version: rec.Version, Digest: rec.Digest, Actor: rec.ApprovedBy, Detail: err.Error()}); recErr != nil {
			log.Warn().Err(recErr).Str("plugin", rec.ID).Msg("Could not record a refused community plugin approval")
		}
		return nil, err
	}
	if err := matchesReview(review, digest, permissions); err != nil {
		return refuse(err)
	}
	if err := m.blocked(rec); err != nil {
		return refuse(err)
	}
	if err := m.checkAllowlist(ctx, rec.ID, rec.Digest, true); err != nil {
		return refuse(err)
	}
	source, digests, err := m.materialise(ctx, rec, true)
	if err != nil {
		return refuse(err)
	}
	rec.ToolsDigest, rec.TriggersDigest = digests.Tools, digests.Triggers
	ok, err := m.store.put(ctx, rec, Event{PluginID: rec.ID, Action: action, Version: rec.Version, Digest: rec.Digest, Actor: rec.ApprovedBy}, expect)
	if err != nil {
		return nil, err
	}
	if !ok {
		if expect == "" {
			return nil, fmt.Errorf("%w: %s was approved by someone else meanwhile", ErrExists, rec.ID)
		}
		return nil, fmt.Errorf("%w: %s was changed by someone else meanwhile; review it again", ErrChanged, rec.ID)
	}
	m.register(rec.ID, rec.Digest, source)
	stored, err := m.store.get(ctx, rec.ID)
	if err != nil || stored == nil {
		return &rec, err
	}
	return stored, nil
}

// Disable turns a plugin off without removing it: its pipelines are refused until it is updated.
func (m *Manager) Disable(ctx context.Context, id, reason, actor string) error {
	ok, err := m.store.disable(ctx, id, reason, Event{PluginID: id, Action: ActionDisabled, Actor: actor, Detail: reason})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s is not approved", ErrNotApproved, id)
	}
	m.unregister(id)
	return nil
}

// Remove takes a plugin away with every pipeline's allowances for it. The assets its pipelines wrote stay until those pipelines are deleted.
func (m *Manager) Remove(ctx context.Context, id, actor string) error {
	rec, err := m.store.get(ctx, id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("%w: %s is not approved", ErrNotApproved, id)
	}
	ok, err := m.store.remove(ctx, id, Event{PluginID: id, Action: ActionRemoved, Version: rec.Version, Digest: rec.Digest, Actor: actor})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s is not approved", ErrNotApproved, id)
	}
	m.unregister(id)
	return nil
}

func notApproved(id string, rec *Record) error {
	if rec != nil && !rec.Enabled {
		reason := rec.DisabledReason
		if reason == "" {
			reason = "an administrator disabled it"
		}
		return fmt.Errorf("%w: plugin %s is disabled (%s). An administrator can approve a version of it again in Settings, Plugins", ErrNotApproved, id, reason)
	}
	return fmt.Errorf("%w: plugin %s is not approved on this Marmot. An administrator approves it with marmot plugins install %s or in Settings, Plugins", ErrNotApproved, id, id)
}

// ApprovedPermissions returns the permissions approved for an enabled plugin. The run service holds every community plugin's run to them.
func (m *Manager) ApprovedPermissions(ctx context.Context, id string) (pluginsdk.Permissions, error) {
	if err := m.usable(); err != nil {
		return pluginsdk.Permissions{}, err
	}
	rec, err := m.store.get(ctx, id)
	if err != nil {
		return pluginsdk.Permissions{}, err
	}
	if rec == nil || !rec.Enabled {
		return pluginsdk.Permissions{}, notApproved(id, rec)
	}
	return rec.Permissions, nil
}

// Approved returns every enabled plugin, for runners that verify and run them themselves.
func (m *Manager) Approved(ctx context.Context) ([]Record, error) {
	if err := m.usable(); err != nil {
		return nil, err
	}
	all, err := m.store.list(ctx)
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, r := range all {
		if r.Enabled {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *Manager) lock(id string) func() {
	m.mu.Lock()
	l, ok := m.locks[id]
	if !ok {
		l = &sync.Mutex{}
		m.locks[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (m *Manager) register(id, digest string, source *plugin.CommunitySource) {
	m.cfg.Registry.Replace(source.Meta(), source)
	m.mu.Lock()
	m.loaded[id] = digest
	m.mu.Unlock()
}

func (m *Manager) unregister(id string) {
	stopSource(m.cfg.Registry, id)
	m.cfg.Registry.RemoveCommunity(id)
	m.mu.Lock()
	delete(m.loaded, id)
	m.mu.Unlock()
}

// EnsureCurrent makes this replica run exactly the version of a community plugin that is approved now, reading its record afresh, before a run uses it: a plugin that was removed or disabled is taken out, and one updated elsewhere is installed. It never moves a plugin to a version nobody approved. Any other plugin ID is left alone.
func (m *Manager) EnsureCurrent(ctx context.Context, id string) error {
	if !plugin.IsCommunityID(id) {
		return nil
	}
	if err := m.usable(); err != nil {
		m.unregister(id)
		return err
	}
	unlock := m.lock(id)
	defer unlock()
	rec, err := m.store.get(ctx, id)
	if err != nil {
		return err
	}
	if rec == nil || !rec.Enabled {
		m.unregister(id)
		return notApproved(id, rec)
	}
	if err := m.checkAllowlist(ctx, id, rec.Digest, false); err != nil {
		m.unregister(id)
		return err
	}
	if reason := blockFor(m.currentBlocks(), *rec); reason != "" {
		m.block(ctx, *rec, reason)
		return m.blocked(*rec)
	}
	m.mu.Lock()
	have := m.loaded[id]
	m.mu.Unlock()
	if have == rec.Digest {
		if entry, err := m.cfg.Registry.Get(id); err == nil {
			source, ok := entry.Source.(*plugin.CommunitySource)
			if !ok {
				return nil
			}
			// Hashed again before every run: a binary something changed after it was checked is refused, and the next run installs it afresh from the verified download.
			if err := source.CheckBinary(); err != nil {
				m.unregister(id)
				refusal := fmt.Errorf("community plugin %s@%s was not run: %w. Marmot writes it again from its checked download before the next run", id, rec.Version, err)
				if recErr := m.store.record(ctx, Event{PluginID: id, Action: ActionRefused, Version: rec.Version, Digest: rec.Digest, Actor: actorMarmot, Detail: refusal.Error()}); recErr != nil {
					log.Warn().Err(recErr).Str("plugin", id).Msg("Could not record a refused community plugin run")
				}
				return refusal
			}
			return nil
		}
	}
	installCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	source, _, err := m.Materialise(installCtx, *rec)
	if err != nil {
		return fmt.Errorf("installing %s@%s: %w", id, rec.Version, err)
	}
	m.register(id, rec.Digest, source)
	return nil
}

// follow is EnsureCurrent for one plugin among others, which its panic does not stop.
func (m *Manager) follow(ctx context.Context, id string) error {
	return fault.Try(fault.About{"plugin": id}, "Following a community plugin's approval failed", func() error { return m.EnsureCurrent(ctx, id) })
}

// Reconcile brings every community plugin on this replica in line with the approvals: approved ones installed at their version, removed and disabled ones taken out.
func (m *Manager) Reconcile(ctx context.Context) {
	defer fault.Caught(nil, "Keeping community plugins in line with their approvals failed")
	if m.usable() != nil {
		return
	}
	records, err := m.store.list(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to read community plugin approvals")
		return
	}
	approved := map[string]bool{}
	for _, r := range records {
		approved[r.ID] = true
		if err := m.follow(ctx, r.ID); err != nil && r.Enabled {
			log.Error().Err(err).Str("plugin", r.ID).Msg("Failed to load community plugin")
		}
	}
	m.mu.Lock()
	var gone []string
	for id := range m.loaded {
		if !approved[id] {
			gone = append(gone, id)
		}
	}
	m.mu.Unlock()
	for _, id := range gone {
		m.unregister(id)
	}
}

// Start keeps this replica in line with the approvals: at once, on every notification another replica sends and once a minute as a backstop.
func (m *Manager) Start(ctx context.Context) {
	if m.usable() != nil {
		return
	}
	m.Reconcile(ctx)
	go m.listen(ctx)
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.Reconcile(ctx)
			}
		}
	}()
}

func (m *Manager) listen(ctx context.Context) {
	for ctx.Err() == nil {
		err := fault.Try(nil, "Hearing of changed plugins failed", func() error { return m.listenOnce(ctx) })
		if ctx.Err() != nil {
			return
		}
		log.Warn().Err(err).Msg("Community plugin listener stopped, retrying")
		wait := 5*time.Second + rand.N(2*time.Second) //nolint:gosec // G404: retry jitter, not a secret
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// listenOnce listens on its own connection rather than one taken from the pool.
func (m *Manager) listenOnce(ctx context.Context) error {
	cfg := m.cfg.DB.Config().ConnConfig.Copy()
	if m.cfg.ListenDSN != "" {
		var err error
		if cfg, err = pgx.ParseConfig(m.cfg.ListenDSN); err != nil {
			return err
		}
	}
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer c.Close(context.Background())
	if _, err := c.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		return err
	}
	for {
		n, err := c.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if err := m.follow(ctx, n.Payload); err != nil && !errors.Is(err, ErrNotApproved) {
			log.Error().Err(err).Str("plugin", n.Payload).Msg("Failed to follow a community plugin change")
		}
	}
}

// Digests are the digests of the tool and trigger manifests a plugin binary reports.
type Digests struct {
	Tools    string
	Triggers string
}

// Materialise installs the approved version of a plugin and returns its source, ready to register. It reads the image by its approved digest, checks its signature against the recorded repository and account IDs and its manifest against the approved permissions, pulls the binary for this platform, and asks the binary in the sandbox, with no network, for its metadata: a binary whose ID or permissions differ from the approval, or whose tools or triggers changed since, is refused.
func (m *Manager) Materialise(ctx context.Context, rec Record) (*plugin.CommunitySource, Digests, error) {
	return m.materialise(ctx, rec, false)
}

// materialise is Materialise, learning the tool and trigger digests from the binary when learn is set, which only an approval does.
func (m *Manager) materialise(ctx context.Context, rec Record, learn bool) (*plugin.CommunitySource, Digests, error) {
	verifier, err := m.verifier()
	if err != nil {
		return nil, Digests{}, err
	}
	return materialise(ctx, MaterialiseEnv{Verifier: verifier, Options: m.opts, CacheDir: m.cfg.CacheDir, PlainHTTP: m.cfg.PlainHTTP, MaxBinaryBytes: m.maxBinary}, rec, learn)
}

// MaterialiseEnv is where and how a runner installs approved plugins.
type MaterialiseEnv struct {
	Verifier  *sigstore.Verifier
	Options   plugin.CommunityOptions
	CacheDir  string
	PlainHTTP bool
	// MaxBinaryBytes caps the binary downloaded; zero takes install.DefaultMaxBinaryBytes.
	MaxBinaryBytes int64
}

// Materialise is Manager.Materialise for a runner with no database, such as marmot ingest, which reads the approvals from the server. The binary's tools and triggers are always held to the approved digests, an empty one meaning none were approved.
func Materialise(ctx context.Context, env MaterialiseEnv, rec Record) (*plugin.CommunitySource, Digests, error) {
	return materialise(ctx, env, rec, false)
}

func materialise(ctx context.Context, env MaterialiseEnv, rec Record, learn bool) (*plugin.CommunitySource, Digests, error) {
	if err := plugin.ValidateID(rec.ID); err != nil || !plugin.IsCommunityID(rec.ID) {
		return nil, Digests{}, fmt.Errorf("%q is not a community plugin ID", rec.ID)
	}
	_, name, _ := strings.Cut(rec.ID, "/")
	repo, err := install.Repository(rec.OCIRepository, env.PlainHTTP)
	if err != nil {
		return nil, Digests{}, err
	}
	img, err := readImage(ctx, repo, rec.Digest)
	if err != nil {
		return nil, Digests{}, err
	}
	if img.digest != rec.Digest || img.version != rec.Version {
		return nil, Digests{}, fmt.Errorf("%w: %s@%s is version %s, not the approved %s", ErrChanged, rec.OCIRepository, rec.Digest, img.version, rec.Version)
	}
	manifest, _, err := ParseManifest(img.manifest)
	if err != nil {
		return nil, Digests{}, fmt.Errorf("the marmot-plugin.yaml of %s is not valid: %w", rec.ID, err)
	}
	if manifest.Name != name || !manifest.Permissions.Equal(rec.Permissions) {
		return nil, Digests{}, fmt.Errorf("%w: the image of %s declares other permissions than were approved", ErrChanged, rec.ID)
	}
	if _, err := env.Verifier.Verify(ctx, repo, rec.Digest, rec.Version, sigstore.Identity{Repository: rec.SourceRepository, Workflow: rec.SignerWorkflow, OwnerID: rec.OwnerID, RepositoryID: rec.RepositoryID}); err != nil {
		return nil, Digests{}, fmt.Errorf("the signature of %s@%s does not verify: %w", rec.ID, rec.Version, err)
	}
	cacheDir := env.CacheDir
	if cacheDir == "" {
		cacheDir = plugin.CacheDir()
	}
	short := strings.TrimPrefix(rec.Digest, "sha256:")[:12]
	dest := install.CachedPath(cacheDir, rec.OCIRepository, rec.ID, rec.Version+"-"+short)
	// The sum every later run is held to comes from the bytes the signed index names, never from whatever the cache holds.
	sum, err := install.PullVerifiedBinary(ctx, repo, rec.Digest, dest, install.VerifiedPull{MaxBytes: env.MaxBinaryBytes, Setting: maxBinarySetting})
	if err != nil {
		return nil, Digests{}, fmt.Errorf("downloading %s@%s: %w", rec.ID, rec.Version, err)
	}
	binary := plugin.Binary{Path: dest, SHA256: sum}
	opts := env.Options
	opts.Permissions = rec.Permissions
	meta, err := plugin.ReadCommunityMeta(ctx, binary, opts)
	if err != nil {
		return nil, Digests{}, fmt.Errorf("starting %s@%s in the sandbox: %w", rec.ID, rec.Version, err)
	}
	if meta.ID != name {
		return nil, Digests{}, fmt.Errorf("%w: the binary of %s says it is the plugin %q", ErrChanged, rec.ID, meta.ID)
	}
	if meta.Permissions == nil || !meta.Permissions.Equal(rec.Permissions) {
		return nil, Digests{}, fmt.Errorf("%w: the binary of %s@%s declares other permissions than its image shows, so it was refused", ErrChanged, rec.ID, rec.Version)
	}
	var digests Digests
	if len(meta.Tools) > 0 {
		digests.Tools = pluginsdk.ManifestDigest(meta.Tools)
	}
	if len(meta.Triggers) > 0 {
		digests.Triggers = pluginsdk.TriggersDigest(meta.Triggers)
	}
	if !learn {
		if err := heldToApproval(rec, digests); err != nil {
			return nil, Digests{}, err
		}
	}
	meta.ID = rec.ID
	markSignInsSensitive(&meta, rec.Permissions)
	opts.ToolsDigest, opts.TriggersDigest = digests.Tools, digests.Triggers
	return plugin.NewCommunitySource(binary, meta, opts), digests, nil
}

// heldToApproval refuses a binary whose tool or trigger manifest is not the one approved, an empty approved digest meaning none were approved.
func heldToApproval(rec Record, got Digests) error {
	if got.Tools != rec.ToolsDigest || got.Triggers != rec.TriggersDigest {
		return fmt.Errorf("%w: the binary of %s@%s offers other tools or triggers than were approved", ErrChanged, rec.ID, rec.Version)
	}
	return nil
}

// markSignInsSensitive marks the settings Marmot's sign-ins write into as sensitive whatever the plugin's own spec says, so the grant a connect leaves there is stored encrypted and shown masked: an oauth2 sign-in's token field, and the connection and token settings of the github sign-in. A setting the spec leaves out is added to it, hidden and sensitive, ahead of the plugin's own so no cap on the spec drops it.
func markSignInsSensitive(meta *pluginsdk.Meta, perms pluginsdk.Permissions) {
	spec := slices.Clone(meta.ConfigSpec)
	var missing []pluginsdk.ConfigField
	for _, path := range community.SignInSettings(perms) {
		if markSensitive(spec, strings.Split(path, ".")) {
			continue
		}
		top, _, _ := strings.Cut(path, ".")
		if !slices.ContainsFunc(missing, func(f pluginsdk.ConfigField) bool { return f.Name == top }) {
			missing = append(missing, pluginsdk.ConfigField{Name: top, Type: pluginsdk.FieldTypeString, Sensitive: true, Hidden: true})
		}
	}
	meta.ConfigSpec = slices.Concat(missing, spec)
}

// markSensitive marks the setting at path sensitive, or the object on the way to it when the spec says nothing of the rest, and reports whether the spec has a setting there.
func markSensitive(spec []pluginsdk.ConfigField, path []string) bool {
	i := slices.IndexFunc(spec, func(f pluginsdk.ConfigField) bool { return f.Name == path[0] })
	if i < 0 {
		return false
	}
	if len(path) == 1 || len(spec[i].Fields) == 0 {
		spec[i].Sensitive = true
		return true
	}
	spec[i].Fields = slices.Clone(spec[i].Fields)
	if !markSensitive(spec[i].Fields, path[1:]) {
		spec[i].Sensitive = true
	}
	return true
}
