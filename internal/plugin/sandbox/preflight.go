package sandbox

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Kinds of allowance a pipeline's owner gives.
const (
	NeedHost = "host"
	NeedPath = "path"
)

// Need is one thing a pipeline's settings point a plugin at that its owner has to allow first: a private, local or loopback endpoint as "host:port", a Unix socket as "unix:<path>", or a local path.
type Need struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
	// Write is set for a path the plugin may change.
	Write bool `json:"write,omitempty"`
}

// preflightLookupTimeout bounds the lookups made to tell a private endpoint from a public one.
const preflightLookupTimeout = 10 * time.Second

// Named lists every endpoint, Unix socket and local path config points the plugin at under its permissions, without asking the DNS: everything an allowance could be given for. Endpoints are written as host:port, sockets as unix: and their path. An endpoint takes the port the broker allows it on: the rule's port, then its port setting, then the port in the value, then the usual port of the value's URL scheme and last the rule's default port.
func Named(permissions pluginsdk.Permissions, config pluginsdk.RawConfig) []Need {
	var named []Need
	add := func(n Need) {
		if !slices.Contains(named, n) {
			named = append(named, n)
		}
	}
	for _, rule := range permissions.Network {
		if rule.FromConfig == "" {
			continue
		}
		for _, raw := range settingStrings(pluginsdk.SettingAt(config, rule.FromConfig)) {
			if socket, ok := socketPath(raw); ok {
				add(Need{Kind: NeedHost, Value: "unix:" + socket})
				continue
			}
			host, port, ok := endpointOf(raw)
			if !ok {
				continue
			}
			switch {
			case rule.Port != 0:
				port = rule.Port
			case rule.PortFromConfig != "":
				if configured, ok := intSetting(pluginsdk.SettingAt(config, rule.PortFromConfig)); ok {
					port = configured
				}
			}
			if port == 0 {
				port = rule.DefaultPort
			}
			if port != 0 {
				add(Need{Kind: NeedHost, Value: net.JoinHostPort(host, strconv.Itoa(port))})
			}
		}
	}
	for _, rule := range permissions.Files {
		for _, value := range settingPaths(pluginsdk.SettingAt(config, rule.FromConfig)) {
			if filepath.IsAbs(value) {
				add(Need{Kind: NeedPath, Value: filepath.Clean(value), Write: rule.Writable()})
			}
		}
	}
	return named
}

// Needs lists every allowance config calls for under the plugin's permissions, confirmed or not: each endpoint Named finds that is a Unix socket or resolves to a private, local or loopback address, and each path. A name that does not resolve is left out, since the broker refuses to connect to it anyway, and so is an address no plugin may ever reach.
func Needs(ctx context.Context, permissions pluginsdk.Permissions, config pluginsdk.RawConfig, resolver NameResolver) []Need {
	if resolver == nil {
		resolver = &net.Resolver{PreferGo: true}
	}
	var needs []Need
	for _, n := range Named(permissions, config) {
		if n.Kind == NeedHost && !strings.HasPrefix(n.Value, "unix:") {
			host, _, err := net.SplitHostPort(n.Value)
			if err != nil || !private(ctx, resolver, host) {
				continue
			}
		}
		needs = append(needs, n)
	}
	return needs
}

// Unconfirmed returns the needs run's allowances do not cover.
func Unconfirmed(needs []Need, run *Run) []Need {
	if run == nil {
		run = NewRun("")
	}
	var missing []Need
	for _, n := range needs {
		if !run.Covers(n) {
			missing = append(missing, n)
		}
	}
	return missing
}

// Covers reports whether the run's allowances cover one need, compared the way the broker and the file rules compare them.
func (r *Run) Covers(n Need) bool {
	switch n.Kind {
	case NeedPath:
		resolved, err := filepath.EvalSymlinks(n.Value)
		if err != nil {
			resolved = n.Value
		}
		return pathConfirmed(r.AllowedPaths, n.Value, resolved)
	case NeedHost:
		if socket, ok := strings.CutPrefix(n.Value, "unix:"); ok {
			for _, allowed := range r.AllowedPrivateHosts {
				confirmed, ok := strings.CutPrefix(strings.TrimSpace(allowed), "unix:")
				if ok && filepath.IsAbs(confirmed) && filepath.Clean(confirmed) == filepath.Clean(socket) {
					return true
				}
			}
			return false
		}
		host, portText, err := net.SplitHostPort(n.Value)
		port, _ := strconv.Atoi(portText)
		return err == nil && r.allowsPrivate(host, port)
	}
	return false
}

// Preflight refuses, before the plugin starts, a run whose settings point the plugin at a private endpoint, Unix socket or local path the pipeline's owner has not allowed. The error is an ApprovalError that names the allowance and how to give it. With denyPrivate no endpoint is checked, since the broker refuses every private one whatever is allowed.
func Preflight(ctx context.Context, permissions pluginsdk.Permissions, config pluginsdk.RawConfig, run *Run, resolver NameResolver, denyPrivate bool) error {
	if run == nil {
		run = NewRun("")
	}
	for _, n := range Unconfirmed(Needs(ctx, permissions, config, resolver), run) {
		if n.Kind == NeedHost && denyPrivate {
			continue
		}
		return ApprovalFor(run.Pipeline, n)
	}
	return nil
}

// ApprovalFor returns the refusal of a run of pipeline that lacks the allowance n.
func ApprovalFor(pipeline string, n Need) *ApprovalError {
	run := NewRun(pipeline)
	label := upperFirst(run.pipelineLabel())
	if n.Kind == NeedPath {
		verb := "read"
		if n.Write {
			verb = "change"
		}
		return &ApprovalError{Approve: n.Value, message: fmt.Sprintf(`%s needs approval to %s %s: allow it when saving the pipeline, with "--allow-path %s" on marmot ingest, or with "allow: {paths: [%q]}" in the pipeline file`, label, verb, n.Value, n.Value, n.Value)}
	}
	return &ApprovalError{Approve: n.Value, message: fmt.Sprintf("%s needs approval to connect to %s: %s", label, n.Value, approvalAdvice(n.Value))}
}

// private reports whether host is, or resolves to, a private, local or loopback address that a pipeline's owner has to allow.
func private(ctx context.Context, resolver NameResolver, host string) bool {
	t, err := parseTarget(host)
	if err != nil {
		return false
	}
	var addrs []netip.Addr
	if t.isAddr() {
		addrs = []netip.Addr{t.addr}
	} else {
		ctx, cancel := context.WithTimeout(ctx, preflightLookupTimeout)
		defer cancel()
		if addrs, err = resolver.LookupNetIP(ctx, "ip", t.name); err != nil {
			return false
		}
	}
	for _, addr := range addrs {
		if classify(addr.Unmap()) == addrPrivate {
			return true
		}
	}
	return false
}

// settingStrings reads the endpoints a setting holds: one, several separated by commas, or a list.
func settingStrings(value any) []string {
	var raw []string
	switch typed := value.(type) {
	case string:
		raw = strings.Split(typed, ",")
	case []string:
		raw = typed
	case []any:
		for _, item := range typed {
			if s, ok := item.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	out := raw[:0]
	for _, s := range raw {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// socketPath reads a Unix socket from a setting written as an absolute path, with or without a "unix:" prefix.
func socketPath(value string) (string, bool) {
	text := strings.TrimPrefix(value, "unix:")
	text = strings.TrimPrefix(text, "//")
	if !filepath.IsAbs(text) || strings.ContainsRune(text, 0) {
		return "", false
	}
	return filepath.Clean(text), true
}

// schemePorts are the ports of the URL schemes whose port is commonly left out.
var schemePorts = map[string]int{"https": 443, "http": 80, "wss": 443, "ws": 80}

// endpointOf reads a host, and the port written next to it if any, the way the plugin SDK's from_config rules read them.
func endpointOf(value string) (string, int, bool) {
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil || u.Hostname() == "" {
			return "", 0, false
		}
		port := schemePorts[strings.ToLower(u.Scheme)]
		if u.Port() != "" {
			if port, err = strconv.Atoi(u.Port()); err != nil {
				return "", 0, false
			}
		}
		return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), port, true
	}
	if strings.ContainsAny(value, "/@?# ") {
		return "", 0, false
	}
	if host, portText, err := net.SplitHostPort(value); err == nil {
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 || host == "" {
			return "", 0, false
		}
		return strings.ToLower(strings.TrimSuffix(host, ".")), port, true
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(value, "[]"), ".")), 0, true
}

func intSetting(value any) (int, bool) {
	var port int
	switch typed := value.(type) {
	case int:
		port = typed
	case int64:
		port = int(typed)
	case float64:
		port = int(typed)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0, false
		}
		port = parsed
	default:
		return 0, false
	}
	return port, port > 0 && port < 65536
}
