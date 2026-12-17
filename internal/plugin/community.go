package plugin

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// Community plugins are binaries Marmot does not trust. Each call runs the binary in the sandbox, with no network or filesystem access of its own: connections and name lookups go through a broker that holds the plugin to the permissions an administrator approved, and it sees only the local paths the pipeline's owner confirmed.

// DefaultCommunityResultBytes caps one message from a community plugin, such as a whole discovery result, unless CommunityOptions says otherwise.
const DefaultCommunityResultBytes = 64 << 20

// CommunityOptions is what the host decides for one community plugin, beyond the binary itself.
type CommunityOptions struct {
	// Permissions are the permissions an administrator approved. The plugin is held to these, whatever its binary says.
	Permissions pluginsdk.Permissions
	// MinimumLevel is the weakest sandbox level to run the plugin at; empty means sandbox.LevelRestricted.
	MinimumLevel sandbox.Level
	// ForceLevel runs the plugin at this level although a stronger one is available, never below MinimumLevel.
	ForceLevel sandbox.Level
	// Limits bound each plugin process.
	Limits sandbox.Limits
	// MaxResultBytes caps one message from the plugin and CallTimeout one call; zero means DefaultCommunityResultBytes and no timeout.
	MaxResultBytes int
	CallTimeout    time.Duration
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
}

// NewCommunitySource returns the source of a community plugin. binary is pinned to the checksum that was approved and meta is what the binary reported when it was approved.
func NewCommunitySource(binary Binary, meta pluginsdk.Meta, opts CommunityOptions) *CommunitySource {
	return &CommunitySource{binary: binary, meta: meta, opts: opts}
}

// Meta returns the metadata the plugin was approved with.
func (s *CommunitySource) Meta() pluginsdk.Meta {
	return s.meta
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
}

func (p *communityProcess) close() {
	p.process.Kill()
	p.launch.Close()
}

// open starts the plugin confined for one call on config. run carries the pipeline's allowances and record; nil means none. mint, when not nil, mints the pipeline's identity tokens, which the plugin gets only as sandbox.NewIdentityHandler allows.
func (s *CommunitySource) open(run *sandbox.Run, config RawPluginConfig, mint pluginsdk.IdentityMinter) (*communityProcess, error) {
	if !slices.Contains(s.meta.HostCapabilities, pluginsdk.HostCapabilityBrokeredNet) {
		return nil, fmt.Errorf("plugin %s was built with a plugin SDK that cannot run sandboxed; its author needs to rebuild it with a current github.com/marmotdata/plugin-sdk", s.meta.ID)
	}
	if run == nil {
		run = sandbox.NewRun("")
	}
	files, err := sandbox.ResolveFiles(s.opts.Permissions, pluginsdk.RawConfig(config), run, s.protectedDirs())
	if err != nil {
		return nil, err
	}
	launch, err := sandbox.Prepare(sandbox.Spec{
		Binary:  s.binary.Path,
		SHA256:  s.binary.SHA256,
		Files:   files,
		Limits:  s.opts.Limits,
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
	maxResult := s.opts.MaxResultBytes
	if maxResult <= 0 {
		maxResult = DefaultCommunityResultBytes
	}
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
	return &communityProcess{process: process, launch: launch}, nil
}

func (s *CommunitySource) Validate(config RawPluginConfig) (RawPluginConfig, error) {
	if err := checkFiles(s.meta, config); err != nil {
		return nil, err
	}
	p, err := s.open(nil, config, nil)
	if err != nil {
		return nil, err
	}
	defer p.close()

	validated, err := p.process.Source.Validate(context.Background(), pluginsdk.RawConfig(config))
	if err != nil {
		return nil, p.launch.Explain(err)
	}
	return RawPluginConfig(validated), nil
}

// Discover runs discovery in the sandbox. The run attached to ctx with sandbox.WithRun supplies the pipeline's allowances and receives the record of what the plugin connected to, and the minter attached with WithIdentityMinter mints the pipeline's identity tokens for a config that signs in with Marmot's identity.
func (s *CommunitySource) Discover(ctx context.Context, config RawPluginConfig) (*DiscoveryResult, error) {
	if err := checkFiles(s.meta, config); err != nil {
		return nil, err
	}
	mint, _ := IdentityMinterFrom(ctx)
	p, err := s.open(sandbox.RunFrom(ctx), config, mint)
	if err != nil {
		return nil, err
	}
	defer p.close()

	sdkResult, err := p.process.Source.Discover(ctx, pluginsdk.RawConfig(config))
	if err != nil {
		return nil, p.launch.Explain(err)
	}
	if err := s.checkSections(sdkResult); err != nil {
		return nil, err
	}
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
