package sandbox

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// NameResolver is the part of net.Resolver the broker uses. Tests replace it.
type NameResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// BrokerConfig is everything the broker of one plugin process decides by.
type BrokerConfig struct {
	// Permissions are the approved permissions of the plugin and Config the validated config of the call, which from_config rules read.
	Permissions pluginsdk.Permissions
	Config      pluginsdk.RawConfig
	// Run carries the pipeline's allowances, its caps and its record. Nil means a run with no allowances.
	Run *Run
	// DenyPrivate refuses every private, local and loopback address whatever the pipeline allows, for an operator who lets no plugin into the network Marmot runs in.
	DenyPrivate bool
	// AllowedPorts, when not empty, are the only ports any plugin may connect to.
	AllowedPorts []int
	// OwnEndpoints are the host:port addresses of Marmot's own API, database and search backend, which no plugin reaches. OwnPorts are the ports this Marmot listens on, refused on every address of this machine.
	OwnEndpoints []string
	OwnPorts     []int
	// ProtectedDirs are directories no Unix socket may be reached in: Marmot's own.
	ProtectedDirs []string
	// EgressProxy, when set, is an HTTP proxy every connection to a public address is opened through with CONNECT, to the address the broker checked.
	EgressProxy *url.URL
	// Resolver and DialContext default to a resolver that asks the DNS itself and to a plain dialer.
	Resolver    NameResolver
	DialContext func(ctx context.Context, network, address string) (net.Conn, error)
}

// Broker opens connections and answers lookups for one plugin process, holding it to its approved permissions. Its Dial and DialUnix methods are the plugin SDK's handlers, and it is the SDK's Resolver.
type Broker struct {
	cfg BrokerConfig
	run *Run

	ownOnce sync.Once
	own     map[netip.AddrPort]bool
	ownName map[string]bool
}

// connectTimeout bounds one attempt to connect.
const connectTimeout = 30 * time.Second

// NewBroker returns a broker for one plugin process.
func NewBroker(cfg BrokerConfig) *Broker {
	if cfg.Run == nil {
		cfg.Run = NewRun("")
	}
	if cfg.Resolver == nil {
		// The Go resolver is used on purpose: the C library would also accept spellings of addresses that are not names.
		cfg.Resolver = &net.Resolver{PreferGo: true}
	}
	if cfg.DialContext == nil {
		cfg.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
	}
	return &Broker{cfg: cfg, run: cfg.Run}
}

// refuse records a refusal and returns it as the status the plugin is given.
func (b *Broker) refuse(kind, target, approve, format string, args ...any) error {
	reason := fmt.Sprintf(format, args...)
	b.run.record(Event{Kind: kind, Target: target, Reason: reason, Approve: approve})
	return status.Error(codes.PermissionDenied, reason)
}

// networkLine is the manifest line that would allow a connection, as the author writes it.
func networkLine(t target, port int) string {
	if t.isAddr() {
		return fmt.Sprintf(`"- {from_config: <setting>, port: %d}", where <setting> is the config setting that holds %s`, port, t.name)
	}
	return fmt.Sprintf(`"- {host: %s, port: %d}"`, t.name, port)
}

// approvalAdvice says how the owner of a pipeline allows a private endpoint.
func approvalAdvice(allowance string) string {
	return fmt.Sprintf(`allow it when saving the pipeline, with "--allow-host %s" on marmot ingest, or with "allow: {hosts: [%q]}" in the pipeline file`, allowance, allowance)
}

// Dial opens one TCP connection for the plugin. It is a pluginsdk.DialHandler.
func (b *Broker) Dial(ctx context.Context, host string, port int) (net.Conn, error) {
	shown := strings.ReplaceAll(strconv.QuoteToASCII(host), `"`, "") + ":" + strconv.Itoa(port)
	t, err := parseTarget(host)
	if err != nil {
		return nil, b.refuse(EventDial, shown, "", "refused to connect: %v", err)
	}
	hostPort := net.JoinHostPort(t.name, strconv.Itoa(port))
	if port < 1 || port > 65535 {
		return nil, b.refuse(EventDial, hostPort, "", "refused to connect to %s: %d is not a TCP port", hostPort, port)
	}
	// A host no rule names may still be reached through an any_public_host rule; filterDial holds its private addresses to the pipeline's allowance as for any other host.
	if !b.cfg.Permissions.Allows(b.cfg.Config, t.name, port) && !b.run.knowsSRV(t.name, port) && !b.cfg.Permissions.AllowsAnyPublicHost(port) {
		return nil, b.refuse(EventDial, hostPort, "", "this plugin is not allowed to connect to %s. Its author allows it by adding %s under permissions.network in marmot-plugin.yaml; if the address comes from the pipeline's settings, check the setting the plugin's from_config rule reads", hostPort, networkLine(t, port))
	}
	if len(b.cfg.AllowedPorts) > 0 && !slices.Contains(b.cfg.AllowedPorts, port) {
		return nil, b.refuse(EventDial, hostPort, "", "refused to connect to %s: the operator of this Marmot lets plugins connect only to ports %s (plugins.community.allowed_ports)", hostPort, joinInts(b.cfg.AllowedPorts))
	}
	if b.ownEndpointName(t.name, port) {
		return nil, b.refuse(EventDial, hostPort, "", "refused to connect to %s: it is one of Marmot's own endpoints (its API, database or search backend), which no plugin may reach", hostPort)
	}

	addrs, err := b.resolveTarget(ctx, t)
	if err != nil {
		b.run.record(Event{Kind: EventDial, Target: hostPort, Reason: err.Error()})
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	allowed, err := b.filterDial(t, port, addrs)
	if err != nil {
		return nil, err
	}

	if err := b.run.takeConnection(); err != nil {
		return nil, b.refuse(EventDial, hostPort, "", "refused to connect to %s: %v", hostPort, err)
	}
	var lastErr error
	for _, addr := range allowed {
		conn, err := b.connect(ctx, netip.AddrPortFrom(addr, uint16(port))) //nolint:gosec // G115: port was checked against 65535 above
		if err != nil {
			lastErr = err
			continue
		}
		b.run.record(Event{Kind: EventDial, Target: hostPort, Address: addr.String(), Allowed: true})
		b.run.rememberReached(hostPort)
		return &countedConn{Conn: conn, run: b.run}, nil
	}
	b.run.releaseConnection()
	reason := fmt.Sprintf("could not connect to %s: %v", hostPort, lastErr)
	b.run.record(Event{Kind: EventDial, Target: hostPort, Reason: reason})
	return nil, status.Error(codes.Unavailable, reason)
}

// resolveTarget returns the addresses of a target: the address itself, or what the DNS says the name has now. The broker connects to these very addresses, so a name that resolves differently a moment later changes nothing.
func (b *Broker) resolveTarget(ctx context.Context, t target) ([]netip.Addr, error) {
	if t.isAddr() {
		return []netip.Addr{t.addr.Unmap()}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	addrs, err := b.cfg.Resolver.LookupNetIP(ctx, "ip", t.name)
	if err != nil {
		return nil, fmt.Errorf("could not resolve %s: %w", t.name, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("could not resolve %s: the name has no addresses", t.name)
	}
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
	}
	return addrs, nil
}

// filterDial decides which of a name's addresses may be connected to. One address that is never allowed refuses the name outright, and so does a private one without the pipeline's allowance, even beside public ones: an answer that mixes them is how a name is made to point somewhere it should not.
func (b *Broker) filterDial(t target, port int, addrs []netip.Addr) ([]netip.Addr, error) {
	hostPort := net.JoinHostPort(t.name, strconv.Itoa(port))
	for _, addr := range addrs {
		if classify(addr) == addrNever {
			return nil, b.refuse(EventDial, hostPort, "", "refused to connect to %s: it resolves to %s, a link-local, metadata or otherwise unroutable address that no plugin may reach. A plugin gets credentials from its own settings, never from the machine's metadata service", hostPort, addr)
		}
		if b.ownAddr(netip.AddrPortFrom(addr, uint16(port))) { //nolint:gosec // G115: port was checked by the caller
			return nil, b.refuse(EventDial, hostPort, "", "refused to connect to %s: %s is one of Marmot's own endpoints (its API, database or search backend), which no plugin may reach", hostPort, net.JoinHostPort(addr.String(), strconv.Itoa(port)))
		}
	}
	for _, addr := range addrs {
		if classify(addr) != addrPrivate {
			continue
		}
		if b.cfg.DenyPrivate {
			return nil, b.refuse(EventDial, hostPort, "", "refused to connect to %s: it resolves to %s, on a private or local network, and the operator of this Marmot lets no plugin reach those (plugins.community.allow_private_hosts)", hostPort, addr)
		}
		if !b.run.allowsPrivate(t.name, port) {
			allowance := net.JoinHostPort(t.name, strconv.Itoa(port))
			return nil, b.refuse(EventDial, hostPort, allowance, "%s needs approval to connect to %s, which is on a private or local network (%s): %s", upperFirst(b.run.pipelineLabel()), hostPort, addr, approvalAdvice(allowance))
		}
	}
	return addrs, nil
}

// connect opens the connection to one checked address, through the egress proxy when one is set and the address is public.
func (b *Broker) connect(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if b.cfg.EgressProxy == nil || classify(addr.Addr()) != addrPublic {
		return b.cfg.DialContext(ctx, "tcp", addr.String())
	}
	return b.connectThroughProxy(ctx, addr)
}

// connectThroughProxy asks the egress proxy for a tunnel to the address the broker checked, never to a name the proxy would resolve again.
func (b *Broker) connectThroughProxy(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	proxy := b.cfg.EgressProxy
	proxyAddr := proxy.Host
	if proxy.Port() == "" {
		port := "80"
		if proxy.Scheme == "https" {
			port = "443"
		}
		proxyAddr = net.JoinHostPort(proxy.Hostname(), port)
	}
	conn, err := b.cfg.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("connecting to the egress proxy: %w", err)
	}
	if proxy.Scheme == "https" {
		conn = tls.Client(conn, &tls.Config{ServerName: proxy.Hostname(), MinVersion: tls.VersionTLS12})
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr.String()}, Host: addr.String(), Header: http.Header{}}
	if proxy.User != nil {
		password, _ := proxy.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(proxy.User.Username()+":"+password)))
	}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("asking the egress proxy for a tunnel: %w", err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("reading the egress proxy's answer: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("the egress proxy refused the tunnel to %s: %s", addr, resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	if reader.Buffered() > 0 {
		return &bufferedConn{Conn: conn, reader: reader}, nil
	}
	return conn, nil
}

// bufferedConn reads what the proxy sent right behind its answer before reading the connection.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// countedConn counts a connection's bytes against the run and ends it when the run is over its cap.
type countedConn struct {
	net.Conn
	run  *Run
	once sync.Once
}

var errByteCap = errors.New("this run has moved more data over the network than one run may; the connection was closed")

func (c *countedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && !c.run.addBytes(n) {
		_ = c.Close()
		return n, status.Error(codes.ResourceExhausted, errByteCap.Error())
	}
	return n, err
}

func (c *countedConn) Write(p []byte) (int, error) {
	if !c.run.addBytes(len(p)) {
		_ = c.Close()
		return 0, status.Error(codes.ResourceExhausted, errByteCap.Error())
	}
	return c.Conn.Write(p)
}

func (c *countedConn) Close() error {
	c.once.Do(c.run.releaseConnection)
	return c.Conn.Close()
}

// resolveOwn turns Marmot's own endpoints into addresses once, so a plugin cannot reach them under another name.
func (b *Broker) resolveOwn() {
	b.ownOnce.Do(func() {
		b.own = map[netip.AddrPort]bool{}
		b.ownName = map[string]bool{}
		for _, endpoint := range b.cfg.OwnEndpoints {
			host, portText, err := net.SplitHostPort(endpoint)
			port, convErr := strconv.ParseUint(portText, 10, 16)
			if err != nil || convErr != nil {
				continue
			}
			host = strings.ToLower(strings.TrimSuffix(host, "."))
			b.ownName[net.JoinHostPort(host, portText)] = true
			if addr, err := netip.ParseAddr(host); err == nil {
				b.own[netip.AddrPortFrom(addr.Unmap(), uint16(port))] = true
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			addrs, _ := b.cfg.Resolver.LookupNetIP(ctx, "ip", host)
			cancel()
			for _, addr := range addrs {
				b.own[netip.AddrPortFrom(addr.Unmap(), uint16(port))] = true
			}
		}
	})
}

func (b *Broker) ownEndpointName(host string, port int) bool {
	b.resolveOwn()
	return b.ownName[net.JoinHostPort(host, strconv.Itoa(port))]
}

// ownAddr reports whether an address is one of Marmot's own endpoints, or one of this machine's addresses on a port Marmot listens on.
func (b *Broker) ownAddr(addr netip.AddrPort) bool {
	b.resolveOwn()
	if b.own[addr] {
		return true
	}
	if !slices.Contains(b.cfg.OwnPorts, int(addr.Port())) {
		return false
	}
	if addr.Addr().IsLoopback() {
		return true
	}
	local, _ := net.InterfaceAddrs()
	for _, candidate := range local {
		if ipNet, ok := candidate.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipNet.IP); ok && ip.Unmap() == addr.Addr() {
				return true
			}
		}
	}
	return false
}

// DialUnix opens one connection to a Unix socket on this machine for the plugin. It is a pluginsdk.UnixDialHandler. The socket must be the one a from_config rule's setting names, the pipeline's owner must have confirmed it, and it must not be one of Marmot's own.
func (b *Broker) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	shown := strings.ReplaceAll(strconv.QuoteToASCII(path), `"`, "")
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return nil, b.refuse(EventDialUnix, shown, "", "refused to connect to the Unix socket %s: a socket is named by its absolute path", shown)
	}
	path = filepath.Clean(path)
	if !b.cfg.Permissions.AllowsUnix(b.cfg.Config, path) {
		return nil, b.refuse(EventDialUnix, path, "", `this plugin is not allowed to connect to the Unix socket %s. Its author allows it by adding "- {from_config: <setting>, default_port: <port>}" under permissions.network in marmot-plugin.yaml, where <setting> is the config setting that holds the socket or its directory`, path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		reason := fmt.Sprintf("could not connect to the Unix socket %s: it does not exist or cannot be reached", path)
		b.run.record(Event{Kind: EventDialUnix, Target: path, Reason: reason})
		return nil, status.Error(codes.Unavailable, reason)
	}
	if dir := protectedBy(resolved, b.cfg.ProtectedDirs); dir != "" {
		return nil, b.refuse(EventDialUnix, path, "", "refused to connect to the Unix socket %s: it is inside %s, which belongs to Marmot itself and is never open to a plugin", path, dir)
	}
	if b.cfg.DenyPrivate {
		return nil, b.refuse(EventDialUnix, path, "", "refused to connect to the Unix socket %s: the operator of this Marmot lets no plugin reach this machine or its private network (plugins.community.allow_private_hosts)", path)
	}
	if !b.unixAllowed(path, resolved) {
		allowance := "unix:" + path
		return nil, b.refuse(EventDialUnix, path, allowance, "%s needs approval to connect to the Unix socket %s on this machine: %s", upperFirst(b.run.pipelineLabel()), path, approvalAdvice(allowance))
	}
	if err := b.run.takeConnection(); err != nil {
		return nil, b.refuse(EventDialUnix, path, "", "refused to connect to the Unix socket %s: %v", path, err)
	}
	conn, err := dialSocketFile(ctx, resolved)
	if err != nil {
		b.run.releaseConnection()
		reason := fmt.Sprintf("could not connect to the Unix socket %s: %v", path, err)
		b.run.record(Event{Kind: EventDialUnix, Target: path, Reason: reason})
		return nil, status.Error(codes.Unavailable, reason)
	}
	b.run.record(Event{Kind: EventDialUnix, Target: path, Address: resolved, Allowed: true})
	return &countedConn{Conn: conn, run: b.run}, nil
}

// unixAllowed reports whether the pipeline's owner confirmed the socket, or the directory it is in, comparing the places the paths really lead to.
func (b *Broker) unixAllowed(path, resolved string) bool {
	for _, allowed := range b.run.AllowedPrivateHosts {
		confirmed, ok := strings.CutPrefix(strings.TrimSpace(allowed), "unix:")
		if !ok || !filepath.IsAbs(confirmed) {
			continue
		}
		confirmed = filepath.Clean(confirmed)
		if real, err := filepath.EvalSymlinks(confirmed); err == nil {
			confirmed = real
		}
		if confirmed == resolved || confirmed == filepath.Dir(resolved) || confirmed == path {
			return true
		}
	}
	return false
}

func joinInts(values []int) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ", ")
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
