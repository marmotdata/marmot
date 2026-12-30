package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/plugin/community"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// Community plugins are binaries Marmot does not trust. Each call runs the binary in the sandbox, with no network or filesystem access of its own: connections and name lookups go through a broker that holds the plugin to the permissions an administrator approved, and it sees only the local paths the pipeline's owner confirmed.

// CommunityOptions is what the host decides for one community plugin, beyond the binary itself.
type CommunityOptions struct {
	// Permissions are the permissions an administrator approved. The plugin is held to these, whatever its binary says.
	Permissions pluginsdk.Permissions
	// MinimumLevel is the weakest sandbox level to run the plugin at; empty means sandbox.LevelRestricted.
	MinimumLevel sandbox.Level
	// ForceLevel runs the plugin at this level although a stronger one is available, never below MinimumLevel.
	ForceLevel sandbox.Level
	// Limits bound each plugin process's scratch directory, open files and CPU; its memory and processes come from Resources.
	Limits sandbox.Limits
	// Resources are the operator's memory and process settings, which the plugin's declaration and the pipeline's override are resolved against.
	Resources community.ResourceSettings
	// CallTimeout caps one call; zero means none.
	CallTimeout time.Duration
	// Output caps what one run returns, how large one message from the plugin may be, how long a run takes and how often a pipeline may run.
	Output community.Limits
	// ToolsDigest and TriggersDigest are the digests of the tool and trigger manifests an administrator approved, from pluginsdk.ManifestDigest and pluginsdk.TriggersDigest. A process whose manifest has another digest is refused.
	ToolsDigest    string
	TriggersDigest string
	// DenyPrivateHosts refuses private, local and loopback addresses whatever a pipeline allows, and AllowedPorts, when not empty, are the only ports a plugin may connect to.
	DenyPrivateHosts bool
	AllowedPorts     []int
	// OwnEndpoints are the host:port addresses of Marmot's own API, database and search backend, and OwnPorts the ports this Marmot listens on. No plugin reaches them.
	OwnEndpoints []string
	OwnPorts     []int
	// ProtectedDirs are directories no plugin is ever given, added to Marmot's own plugin and configuration directories.
	ProtectedDirs []string
	// EgressProxy, when set, is the HTTP proxy connections to public addresses are opened through.
	EgressProxy *url.URL
	// Resolver and DialContext replace the DNS and the network, for tests.
	Resolver    sandbox.NameResolver
	DialContext func(ctx context.Context, network, address string) (net.Conn, error)
}

// CommunitySource adapts a community plugin binary to the Source interface. Like ExternalSource it starts a process per call; unlike it, the process is confined and brokered.
type CommunitySource struct {
	binary Binary
	meta   pluginsdk.Meta
	opts   CommunityOptions
	// pacer keeps the minimum interval between the runs of each of the plugin's pipelines; the registry holds one source per plugin.
	pacer community.Pacer

	// live are the processes running now, so Stop can end them; once stopped no other starts.
	mu      sync.Mutex
	live    map[*communityProcess]struct{}
	stopped bool
}

// Stop ends every process of this version of the plugin that is running now and refuses any later start, for a plugin that was blocked, disabled or removed: a run in progress fails rather than finishing with a version nobody may run any more.
func (s *CommunitySource) Stop() {
	s.mu.Lock()
	s.stopped = true
	live := make([]*communityProcess, 0, len(s.live))
	for p := range s.live {
		live = append(live, p)
	}
	s.mu.Unlock()
	for _, p := range live {
		p.process.Kill()
	}
}

// track records a started process, or refuses it when the source was stopped meanwhile.
func (s *CommunitySource) track(p *communityProcess) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return false
	}
	if s.live == nil {
		s.live = map[*communityProcess]struct{}{}
	}
	s.live[p] = struct{}{}
	return true
}

func (s *CommunitySource) untrack(p *communityProcess) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, p)
}

func (s *CommunitySource) stoppedErr() error {
	return fmt.Errorf("plugin %s was stopped: it was blocked, disabled or removed on this Marmot", s.meta.ID)
}

// NewCommunitySource returns the source of a community plugin. binary is pinned to the checksum that was approved and meta is what the binary reported when it was approved; its text is cleaned and cut to length, since it is shown to people and models as the plugin wrote it.
func NewCommunitySource(binary Binary, meta pluginsdk.Meta, opts CommunityOptions) *CommunitySource {
	return &CommunitySource{binary: binary, meta: community.CleanMeta(meta), opts: opts}
}

// Meta returns the metadata the plugin was approved with.
func (s *CommunitySource) Meta() pluginsdk.Meta {
	return s.meta
}

// OfferedSignIn returns the ways to sign in that work with what the plugin was approved for: Marmot's identity is refused to a plugin without the capability.
func (s *CommunitySource) OfferedSignIn() []pluginsdk.SignInMethod {
	if s.opts.Permissions.HasCapability(pluginsdk.CapabilityWorkloadIdentity) {
		return s.meta.SignIn
	}
	return slices.DeleteFunc(slices.Clone(s.meta.SignIn), func(m pluginsdk.SignInMethod) bool {
		return m.Identity == pluginsdk.SignInIdentityMarmot
	})
}

// CheckBinary hashes the plugin binary on disk again and refuses one that is no longer the binary approved, so a run is refused before anything starts rather than trusting a file something else could change. Every launch checks it once more as it copies the binary into memory.
func (s *CommunitySource) CheckBinary() error {
	f, err := os.Open(s.binary.Path)
	if err != nil {
		return fmt.Errorf("%w: reading %s: %w", sandbox.ErrBinaryChanged, s.binary.Path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("%w: reading %s: %w", sandbox.ErrBinaryChanged, s.binary.Path, err)
	}
	if !bytes.Equal(h.Sum(nil), s.binary.SHA256) {
		return fmt.Errorf("%w: %s changed on disk after Marmot checked it against the plugin's signed image", sandbox.ErrBinaryChanged, s.binary.Path)
	}
	return nil
}

// SandboxStatus reports how strongly this machine can confine community plugins.
func SandboxStatus() sandbox.Status {
	return sandbox.Probe()
}

// protectedDirs are Marmot's own directories: where its plugins, their cache and its configuration live.
func (s *CommunitySource) protectedDirs() []string {
	dirs := append([]string{PluginsDir(), CacheDir()}, s.opts.ProtectedDirs...)
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".marmot"))
	}
	if config, err := os.UserConfigDir(); err == nil {
		dirs = append(dirs, filepath.Join(config, "marmot"))
	}
	return dirs
}

// communityProcess is one confined plugin process and what must be undone after it.
type communityProcess struct {
	process *pluginsdk.PluginProcess
	launch  *sandbox.Launch
	source  *CommunitySource
}

func (p *communityProcess) close() {
	p.process.Kill()
	p.launch.Close()
	p.source.untrack(p)
}

// open starts the plugin confined for one call on config. run carries the pipeline's allowances and record; nil means none. mint, when not nil, mints the pipeline's identity tokens, which the plugin gets only as sandbox.NewIdentityHandler allows.
func (s *CommunitySource) open(ctx context.Context, run *sandbox.Run, config RawPluginConfig, mint pluginsdk.IdentityMinter) (*communityProcess, error) {
	if !slices.Contains(s.meta.HostCapabilities, pluginsdk.HostCapabilityBrokeredNet) {
		return nil, fmt.Errorf("plugin %s was built with a plugin SDK that cannot run sandboxed; its author needs to rebuild it with a current github.com/marmotdata/plugin-sdk", s.meta.ID)
	}
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return nil, s.stoppedErr()
	}
	if run == nil {
		run = sandbox.NewRun("")
	}
	// A private endpoint or local path the pipeline's owner has not allowed fails the call here, before the plugin starts, rather than at its first connection.
	if err := sandbox.Preflight(ctx, s.opts.Permissions, pluginsdk.RawConfig(config), run, s.opts.Resolver, s.opts.DenyPrivateHosts); err != nil {
		return nil, err
	}
	files, err := sandbox.ResolveFiles(s.opts.Permissions, pluginsdk.RawConfig(config), run, s.protectedDirs())
	if err != nil {
		return nil, err
	}
	launch, err := sandbox.Prepare(sandbox.Spec{
		Binary:  s.binary.Path,
		SHA256:  s.binary.SHA256,
		Files:   files,
		Limits:  s.resourceLimits(run),
		Minimum: s.opts.MinimumLevel,
		Force:   s.opts.ForceLevel,
	})
	if err != nil {
		return nil, err
	}
	broker := sandbox.NewBroker(sandbox.BrokerConfig{
		Permissions:   s.opts.Permissions,
		Config:        pluginsdk.RawConfig(config),
		Run:           run,
		DenyPrivate:   s.opts.DenyPrivateHosts,
		AllowedPorts:  s.opts.AllowedPorts,
		OwnEndpoints:  s.opts.OwnEndpoints,
		OwnPorts:      s.opts.OwnPorts,
		ProtectedDirs: s.protectedDirs(),
		EgressProxy:   s.opts.EgressProxy,
		Resolver:      s.opts.Resolver,
		DialContext:   s.opts.DialContext,
	})
	var identity pluginsdk.IdentityHandler
	if pluginsdk.Federated(pluginsdk.RawConfig(config)) {
		if !slices.Contains(s.meta.HostCapabilities, pluginsdk.HostCapabilityIdentity) {
			launch.Close()
			return nil, fmt.Errorf("plugin %s was built with a plugin SDK that cannot sign in with Marmot's identity while sandboxed; its author needs to rebuild it with a current github.com/marmotdata/plugin-sdk", s.meta.ID)
		}
		identity = sandbox.NewIdentityHandler(sandbox.IdentityConfig{Permissions: s.opts.Permissions, SignIn: s.meta.SignIn, Config: pluginsdk.RawConfig(config), Run: run, Mint: mint})
	}
	maxResult := s.opts.Output.WithDefaults().MaxResultBytes
	process, err := pluginsdk.OpenWithOptions(s.binary.Path, nil, launch.Logger(), pluginsdk.OpenOptions{
		Cmd:             launch.Cmd,
		DialHandler:     broker.Dial,
		UnixDialHandler: broker.DialUnix,
		Resolver:        broker,
		IdentityHandler: identity,
		MaxResultBytes:  maxResult,
		CallTimeout:     s.opts.CallTimeout,
	})
	if err != nil {
		launch.Close()
		return nil, launch.Explain(err)
	}
	p := &communityProcess{process: process, launch: launch, source: s}
	if !s.track(p) {
		process.Kill()
		launch.Close()
		return nil, s.stoppedErr()
	}
	return p, nil
}

// Validate checks a config with no pipeline's allowances, so a config that points the plugin at a private endpoint or a local path fails; runs call ValidateContext with the pipeline's run.
func (s *CommunitySource) Validate(config RawPluginConfig) (RawPluginConfig, error) {
	return s.ValidateContext(context.Background(), config)
}

// ValidateContext checks a config in the sandbox. The run attached to ctx with sandbox.WithRun supplies the pipeline's allowances, as for Discover. It returns config itself with only the defaults community.TrustedConfig keeps, never the plugin's rewrite of it.
func (s *CommunitySource) ValidateContext(ctx context.Context, config RawPluginConfig) (RawPluginConfig, error) {
	config, err := settle(s.meta, config)
	if err != nil {
		return nil, err
	}
	p, err := s.open(ctx, sandbox.RunFrom(ctx), config, nil)
	if err != nil {
		return nil, err
	}
	defer p.close()

	validated, err := p.process.Source.Validate(ctx, pluginsdk.RawConfig(config))
	if err != nil {
		return nil, p.launch.Explain(err)
	}
	// The plugin's answer is a yes or no: what it runs with, reaches and signs in as comes from the config it was given.
	return RawPluginConfig(community.TrustedConfig(config, validated, s.opts.Permissions, s.meta.SignIn)), nil
}

// Discover runs discovery in the sandbox. The run attached to ctx with sandbox.WithRun supplies the pipeline's allowances and receives the record of what the plugin connected to, and the minter attached with WithIdentityMinter mints the pipeline's identity tokens for a config that signs in with Marmot's identity.
//
// What comes back is held to the approved capabilities and the output limits: a result past any cap fails the run as a whole, its text is cleaned of characters a reader cannot see, and only zone bindings for hosts the plugin reached in this run are kept.
func (s *CommunitySource) Discover(ctx context.Context, config RawPluginConfig) (*DiscoveryResult, error) {
	config, err := settle(s.meta, config)
	if err != nil {
		return nil, err
	}
	limits := s.opts.Output.WithDefaults()
	run := sandbox.RunFrom(ctx)
	if run == nil {
		run = sandbox.NewRun("")
	}
	if run.Pipeline != "" {
		if err := s.pacer.Begin(fmt.Sprintf("pipeline %s of plugin %s", run.Pipeline, s.meta.ID), limits.MinInterval, time.Now()); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limits.RunTimeout)
	defer cancel()
	mint, _ := IdentityMinterFrom(ctx)
	p, err := s.open(ctx, run, config, mint)
	if err != nil {
		return nil, err
	}
	defer p.close()

	sdkResult, err := p.process.Source.Discover(ctx, pluginsdk.RawConfig(config))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: plugin %s ran for longer than the %s one run may take and was stopped. If the source really needs longer, an administrator can raise plugins.community.limits.run_timeout (now %s)", community.ErrOverLimit, s.meta.ID, limits.RunTimeout, limits.RunTimeout)
		}
		if status.Code(err) == codes.ResourceExhausted {
			return nil, fmt.Errorf("%w: plugin %s returned a result larger than the %d MiB one message may hold, so the run was refused as a whole. If the source really is that large, an administrator can raise plugins.community.limits.max_result_bytes (now %d)", community.ErrOverLimit, s.meta.ID, limits.MaxResultBytes>>20, limits.MaxResultBytes)
		}
		return nil, s.explainLimit(p.launch.Explain(err), run)
	}
	if err := s.checkSections(sdkResult); err != nil {
		return nil, err
	}
	community.CleanDiscovery(sdkResult)
	if err := community.CheckDiscovery(s.meta.ID, sdkResult, limits); err != nil {
		return nil, err
	}
	if dropped := community.KeepReachedZoneBindings(sdkResult, run.ReachedHosts()); len(dropped) > 0 {
		hosts := make([]string, len(dropped))
		for i, b := range dropped {
			hosts[i] = b.Host
		}
		log.Warn().Str("plugin", s.meta.ID).Strs("hosts", hosts).Msg("Dropped zone bindings for hosts the community plugin did not connect to in this run")
	}
	community.KeepReachedAnswers(sdkResult, run.ReachedHosts())
	return convertDiscoveryResult(sdkResult)
}

// checkSections refuses a result that carries a section the approved permissions do not declare. The SDK checks the same inside the plugin, but the plugin is not what is trusted here.
func (s *CommunitySource) checkSections(result *pluginsdk.DiscoveryResult) error {
	if result == nil {
		return nil
	}
	for _, section := range []struct {
		capability pluginsdk.Capability
		count      int
	}{
		{pluginsdk.CapabilityDocumentation, len(result.Documentation)},
		{pluginsdk.CapabilityStatistics, len(result.Statistics)},
		{pluginsdk.CapabilityRunHistory, len(result.RunHistory)},
		{pluginsdk.CapabilityGlossary, len(result.GlossaryTerms)},
		{pluginsdk.CapabilityZoneBindings, len(result.ZoneBindings)},
	} {
		if section.count > 0 && !s.opts.Permissions.HasCapability(section.capability) {
			return fmt.Errorf("plugin %s returned %s, which it was not approved for: the run was refused as a whole. Its author declares the %s capability in marmot-plugin.yaml, and an administrator approves the new version", s.meta.ID, strings.ReplaceAll(string(section.capability), "_", " "), section.capability)
		}
	}
	return nil
}

// ErrCapabilityNotApproved is returned, wrapped, for a call to a community plugin that an administrator did not approve it for, or that the plugin does not offer.
var ErrCapabilityNotApproved = errors.New("community plugin not approved for this call")

// allows refuses a use of the plugin an administrator did not approve, or one the plugin does not offer, before any process is started.
func (s *CommunitySource) allows(use pluginsdk.Capability) error {
	offered := map[pluginsdk.Capability]bool{
		pluginsdk.CapabilityQuery:    s.meta.SupportsQuery,
		pluginsdk.CapabilityTools:    s.meta.SupportsTools,
		pluginsdk.CapabilityTriggers: s.meta.SupportsTriggers,
	}
	what := strings.ReplaceAll(string(use), "_", " ")
	if use == pluginsdk.CapabilityDataPreview {
		return fmt.Errorf("%w: Marmot does not ask a community plugin such as %s for a data preview", ErrCapabilityNotApproved, s.meta.ID)
	}
	if !s.opts.Permissions.HasCapability(use) {
		return fmt.Errorf("%w: plugin %s was not approved for %s. Its author declares the %s capability in marmot-plugin.yaml, and an administrator approves the new version", ErrCapabilityNotApproved, s.meta.ID, what, use)
	}
	if !offered[use] {
		return fmt.Errorf("%w: plugin %s does not offer %s", ErrCapabilityNotApproved, s.meta.ID, what)
	}
	return nil
}

// instanceKey is the key a long-lived process of this plugin is kept under: one per config, since a confined process's network and file rules are resolved against the config it was started with.
func (s *CommunitySource) instanceKey(key string, config map[string]any) string {
	data, _ := json.Marshal(config)
	sum := sha256.Sum256(data)
	return key + "#" + hex.EncodeToString(sum[:8])
}

// startInstance starts a confined process for use on config, kept by the instance manager for queries, tools or triggers. It returns the process and what must be undone once it is killed.
func (s *CommunitySource) startInstance(config map[string]any, use pluginsdk.Capability) (*pluginsdk.PluginProcess, func(), error) {
	if err := s.allows(use); err != nil {
		return nil, nil, err
	}
	config, err := settle(s.meta, config)
	if err != nil {
		return nil, nil, err
	}
	p, err := s.open(context.Background(), sandbox.NewRun(""), RawPluginConfig(config), nil)
	if err != nil {
		return nil, nil, err
	}
	return p.process, func() { p.launch.Close(); s.untrack(p) }, nil
}

// limitQuery holds a query or preview stream from the plugin to the output limits.
func (s *CommunitySource) limitQuery(stream pluginsdk.QueryStream) pluginsdk.QueryStream {
	limits := s.opts.Output.WithDefaults()
	return community.LimitStream(stream, s.meta.ID, limits.MaxQueryRows, limits.MaxQueryBytes, "max_query_rows", "max_query_bytes")
}

// declaredResources is what the plugin's manifest asks for, from the permissions it was approved with.
func (s *CommunitySource) declaredResources() community.ResourceRequest {
	return community.Declared(s.opts.Permissions.Resources)
}

// resolvedResources are the memory and process limits of the plugin's processes in run, with where each came from.
func (s *CommunitySource) resolvedResources(run *sandbox.Run) (memory, processes community.ResourceLimit) {
	var pipeline community.ResourceRequest
	if run != nil {
		pipeline = community.ResourceRequest{Memory: run.MemoryBytes, Processes: run.Processes}
	}
	return community.ResolveResources(s.opts.Resources, s.declaredResources(), pipeline)
}

// resourceLimits are the limits each process of the plugin runs with in run.
func (s *CommunitySource) resourceLimits(run *sandbox.Run) sandbox.Limits {
	limits := s.opts.Limits
	memory, processes := s.resolvedResources(run)
	limits.MemoryBytes, limits.Processes = memory.Value, processes.Value
	return limits
}

// explainLimit turns the error of a plugin that reached a resource limit into one that says which limit, how it was held to it and the setting that raises it, with its value now.
func (s *CommunitySource) explainLimit(err error, run *sandbox.Run) error {
	var limit *sandbox.LimitError
	if !errors.As(err, &limit) {
		return err
	}
	memory, processes := s.resolvedResources(run)
	setting, now := "plugins.community.limits.scratch", sandbox.FormatBytes(limit.Limit)
	switch limit.Resource {
	case sandbox.ResourceMemory:
		setting = memory.Source
	case sandbox.ResourceProcesses:
		setting, now = processes.Source, strconv.FormatUint(limit.Limit, 10)
	}
	return fmt.Errorf("%w: plugin %s: %w (held by the %s). If it really needs more, raise %s (now %s)", community.ErrOverLimit, s.meta.ID, limit, limit.By, setting, now)
}

// ContextValidator is a source whose config check takes the run's context, as a community plugin's does: its allowances come with the run.
type ContextValidator interface {
	ValidateContext(ctx context.Context, config RawPluginConfig) (RawPluginConfig, error)
}

// ValidateConfig checks config with source, passing ctx to a source that takes one.
func ValidateConfig(ctx context.Context, source Source, config RawPluginConfig) (RawPluginConfig, error) {
	if v, ok := source.(ContextValidator); ok {
		return v.ValidateContext(ctx, config)
	}
	return source.Validate(config)
}

// ReadCommunityMeta asks a community plugin binary for its metadata, running it in the sandbox with no network, no files and no allowances, so nothing it does while answering reaches anything. binary must already be pinned to the checksum that was verified.
func ReadCommunityMeta(ctx context.Context, binary Binary, opts CommunityOptions) (pluginsdk.Meta, error) {
	launch, err := sandbox.Prepare(sandbox.Spec{
		Binary:  binary.Path,
		SHA256:  binary.SHA256,
		Limits:  opts.Limits,
		Minimum: opts.MinimumLevel,
		Force:   opts.ForceLevel,
	})
	if err != nil {
		return pluginsdk.Meta{}, err
	}
	defer launch.Close()
	broker := sandbox.NewBroker(sandbox.BrokerConfig{Run: sandbox.NewRun(""), DenyPrivate: true})
	process, err := pluginsdk.OpenWithOptions(binary.Path, nil, launch.Logger(), pluginsdk.OpenOptions{
		Cmd:             launch.Cmd,
		DialHandler:     broker.Dial,
		UnixDialHandler: broker.DialUnix,
		Resolver:        broker,
		MaxResultBytes:  opts.Output.WithDefaults().MaxResultBytes,
		CallTimeout:     time.Minute,
	})
	if err != nil {
		return pluginsdk.Meta{}, launch.Explain(err)
	}
	defer process.Kill()
	meta, err := process.Source.GetMeta(ctx)
	if err != nil {
		return pluginsdk.Meta{}, launch.Explain(err)
	}
	return *meta, nil
}
