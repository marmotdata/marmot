// Package approvals holds which community plugins an administrator approved, at exactly which version, and what each pipeline's owner allowed them to reach. It resolves a plugin for review without running it, verifies its signature, installs and registers the approved version on every replica and on the command line, and refuses anything that differs from what was reviewed.
package approvals

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/pkg/config"
)

var sizePattern = regexp.MustCompile(`^([0-9]+)\s*(B|KiB|MiB|GiB|TiB)?$`)

// ParseSize reads a size written the way the limit settings take it, such as 8GiB, 512MiB or a number of bytes.
func ParseSize(setting, value string) (uint64, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	match := sizePattern.FindStringSubmatch(value)
	if match == nil {
		return 0, fmt.Errorf("%s is %q; write a size such as 8GiB, 512MiB or a number of bytes", setting, value)
	}
	n, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s is %q; write a size such as 8GiB, 512MiB or a number of bytes", setting, value)
	}
	shift := map[string]uint{"": 0, "B": 0, "KiB": 10, "MiB": 20, "GiB": 30, "TiB": 40}[match[2]]
	if n > (^uint64(0))>>shift {
		return 0, fmt.Errorf("%s is %q, which is too large", setting, value)
	}
	return n << shift, nil
}

// CommunityOptions turns the plugins.community settings into what every community plugin runs with. Permissions and digests are filled per plugin.
func CommunityOptions(cfg config.CommunityPluginsConfig) (plugin.CommunityOptions, error) {
	l := cfg.Limits
	memory, err := ParseSize("plugins.community.limits.memory", l.Memory)
	if err != nil {
		return plugin.CommunityOptions{}, err
	}
	maxMemory, err := ParseSize("plugins.community.limits.max_memory", l.MaxMemory)
	if err != nil {
		return plugin.CommunityOptions{}, err
	}
	scratch, err := ParseSize("plugins.community.limits.scratch", l.Scratch)
	if err != nil {
		return plugin.CommunityOptions{}, err
	}
	opts := plugin.CommunityOptions{
		MinimumLevel:     sandbox.Level(cfg.Sandbox.Minimum),
		Limits:           sandbox.Limits{ScratchBytes: int64(scratch), CPUs: l.CPUs}, //nolint:gosec // G115: a configured size, far below the int64 range
		Resources:        community.ResourceSettings{Memory: memory, Processes: l.Processes, MaxMemory: maxMemory, MaxProcesses: l.MaxProcesses},
		DenyPrivateHosts: !cfg.AllowPrivateHosts,
		AllowedPorts:     cfg.AllowedPorts,
		Output: community.Limits{
			MaxAssets:        l.MaxAssets,
			MaxLineage:       l.MaxLineage,
			MaxDocumentation: l.MaxDocumentation,
			MaxStatistics:    l.MaxStatistics,
			MaxRunHistory:    l.MaxRunHistory,
			MaxGlossaryTerms: l.MaxGlossaryTerms,
			MaxZoneBindings:  l.MaxZoneBindings,
			MaxStringBytes:   l.MaxStringBytes,
			MaxTextBytes:     l.MaxTextBytes,
			MaxMetadataKeys:  l.MaxMetadataKeys,
			MaxColumns:       l.MaxColumns,
			MaxQueryRows:     l.MaxQueryRows,
			MaxQueryBytes:    l.MaxQueryBytes,
			MaxResultBytes:   l.MaxResultBytes,
			RunTimeout:       time.Duration(l.RunTimeout) * time.Second,
			MinInterval:      time.Duration(l.MinInterval) * time.Second,
		},
	}
	if opts.MinimumLevel == "" {
		opts.MinimumLevel = sandbox.LevelRestricted
	}
	switch opts.MinimumLevel {
	case sandbox.LevelRestricted, sandbox.LevelNamespaces:
	default:
		return plugin.CommunityOptions{}, fmt.Errorf("plugins.community.sandbox.minimum is %q; it is restricted or namespaces", cfg.Sandbox.Minimum)
	}
	for _, port := range cfg.AllowedPorts {
		if port < 1 || port > 65535 {
			return plugin.CommunityOptions{}, fmt.Errorf("plugins.community.allowed_ports holds %d, which is not a TCP port", port)
		}
	}
	if cfg.EgressProxy != "" {
		proxy, err := url.Parse(cfg.EgressProxy)
		if err != nil || proxy.Host == "" || (proxy.Scheme != "http" && proxy.Scheme != "https") {
			return plugin.CommunityOptions{}, fmt.Errorf("plugins.community.egress_proxy is %q; write it as http://host:port", cfg.EgressProxy)
		}
		opts.EgressProxy = proxy
		// A plugin reaches the proxy only through the broker, which asks it for a tunnel to an address it checked.
		opts.OwnEndpoints = append(opts.OwnEndpoints, egressProxyEndpoint(proxy))
	}
	opts.ProtectedDirs = append(opts.ProtectedDirs, runtimeSockets...)
	return opts, nil
}

// MaxBinaryBytes reads plugins.community.limits.max_binary_bytes, the largest plugin binary Marmot downloads, defaulting to install.DefaultMaxBinaryBytes.
func MaxBinaryBytes(cfg config.CommunityPluginsConfig) (int64, error) {
	n, err := ParseSize(maxBinarySetting, cfg.Limits.MaxBinaryBytes)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return install.DefaultMaxBinaryBytes, nil
	}
	if n > 1<<62 {
		return 0, fmt.Errorf("%s is %q, which is too large", maxBinarySetting, cfg.Limits.MaxBinaryBytes)
	}
	return int64(n), nil
}

const maxBinarySetting = "plugins.community.limits.max_binary_bytes"

// SandboxReady reports whether this machine can run community plugins at the minimum level, and if not, why, in words an operator can act on.
func SandboxReady(status sandbox.Status, minimum sandbox.Level) error {
	if minimum == "" {
		minimum = sandbox.LevelRestricted
	}
	if status.Level == sandbox.LevelUnavailable || !status.Level.AtLeast(minimum) {
		reason := status.Reason
		if reason == "" {
			reason = "the sandbox self-test did not pass"
		}
		return fmt.Errorf("%w: this machine can only sandbox plugins at level %q, below plugins.community.sandbox.minimum (%s): %s", ErrSandbox, status.Level, minimum, reason)
	}
	return nil
}

// maxAllowlistBytes caps an allowlist file or download.
const maxAllowlistBytes = 4 << 20

var allowlistLine = regexp.MustCompile(`^([a-z0-9][a-z0-9-]{0,38}/[a-z0-9][a-z0-9-]{1,38})@(sha256:[a-f0-9]{64})$`)

// Allowlist is the plugin versions an operator lets administrators approve, as namespace/name@sha256:<digest> lines. A nil Allowlist allows every version.
type Allowlist map[string]bool

// Allows reports whether the version of plugin id with digest may be approved.
func (a Allowlist) Allows(id, digest string) bool {
	return a == nil || a[id+"@"+digest]
}

// LoadAllowlist reads the allowlist at source, a file or an https:// URL; empty means none. Blank lines and lines starting with # are ignored, and any other line that is not namespace/name@sha256:<digest> is an error, so a typing mistake never widens what is allowed.
func LoadAllowlist(ctx context.Context, source string, client *http.Client) (Allowlist, error) {
	if source == "" {
		return nil, nil
	}
	if strings.HasPrefix(source, "http://") {
		return nil, fmt.Errorf("plugins.community.allowlist is %s; an allowlist is fetched over https:// only, or read from a file", source)
	}
	var data []byte
	if strings.HasPrefix(source, "https://") {
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return nil, fmt.Errorf("plugins.community.allowlist: %w", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("plugins.community.allowlist: fetching %s: %w", source, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("plugins.community.allowlist: fetching %s: %s", source, resp.Status)
		}
		if data, err = io.ReadAll(io.LimitReader(resp.Body, maxAllowlistBytes+1)); err != nil {
			return nil, fmt.Errorf("plugins.community.allowlist: reading %s: %w", source, err)
		}
	} else {
		var err error
		if data, err = os.ReadFile(source); err != nil { //nolint:gosec // G304: the operator's own setting
			return nil, fmt.Errorf("plugins.community.allowlist: reading %s: %w", source, err)
		}
	}
	if len(data) > maxAllowlistBytes {
		return nil, fmt.Errorf("plugins.community.allowlist: %s is larger than %d bytes", source, maxAllowlistBytes)
	}
	list := Allowlist{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !allowlistLine.MatchString(line) {
			return nil, fmt.Errorf("plugins.community.allowlist: line %d of %s is %q; each line is namespace/name@sha256:<digest>", n, source, line)
		}
		list[line] = true
	}
	return list, scanner.Err()
}
