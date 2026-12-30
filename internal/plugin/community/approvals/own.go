package approvals

import (
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/pkg/config"
)

// OwnAddresses are the endpoints of this Marmot that no community plugin reaches, from its configuration: the database, the search backend, the address it listens on and its public root URL, as host:port, and the ports of its API and metrics, refused on every address of this machine. A database reached over a Unix socket gives the socket's directory instead, in dirs, which also holds the files with the server's own secrets.
func OwnAddresses(c *config.Config) (endpoints []string, ports []int, dirs []string) {
	if c == nil {
		return nil, nil, nil
	}
	add := func(host string, port int) {
		host = strings.Trim(host, "[]")
		if host == "" || port < 1 || port > 65535 {
			return
		}
		endpoint := net.JoinHostPort(strings.ToLower(strings.TrimSuffix(host, ".")), strconv.Itoa(port))
		if !slices.Contains(endpoints, endpoint) {
			endpoints = append(endpoints, endpoint)
		}
	}
	if host := c.Database.Host; strings.HasPrefix(host, "/") {
		dirs = append(dirs, filepath.Clean(host))
	} else {
		add(host, c.Database.Port)
	}
	for _, file := range c.SecretFiles() {
		if abs, err := filepath.Abs(file); err == nil {
			dirs = append(dirs, abs)
		}
	}
	if es := c.Search.Elasticsearch; es != nil {
		for _, address := range es.Addresses {
			if host, port, ok := urlEndpoint(address, 9200); ok {
				add(host, port)
			}
		}
	}
	add(c.Server.Host, c.Server.Port)
	if host, port, ok := urlEndpoint(c.Server.RootURL, 0); ok {
		add(host, port)
	}
	for _, port := range []int{c.Server.Port, c.Metrics.Port} {
		if port > 0 && port <= 65535 && !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}
	return endpoints, ports, dirs
}

// urlEndpoint reads the host and port of an address written as a URL, or as host:port; without a port it is the scheme's, or fallback when there is no scheme.
func urlEndpoint(address string, fallback int) (string, int, bool) {
	address = strings.TrimSpace(address)
	if address == "" {
		return "", 0, false
	}
	if !strings.Contains(address, "://") {
		address = "//" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return "", 0, false
	}
	if p := u.Port(); p != "" {
		port, err := strconv.Atoi(p)
		return u.Hostname(), port, err == nil
	}
	switch u.Scheme {
	case "https":
		return u.Hostname(), 443, true
	case "http":
		return u.Hostname(), 80, true
	}
	return u.Hostname(), fallback, fallback > 0
}

// runtimeSockets are the sockets and directories through which a process controls this machine's container runtimes, init system and message bus. No pipeline may allow one, and no plugin reaches them whatever was allowed.
var runtimeSockets = []string{
	"/run/docker.sock", "/var/run/docker.sock", "/run/docker", "/var/run/docker",
	"/run/containerd", "/var/run/containerd", "/run/k3s", "/var/run/k3s",
	"/run/crio", "/var/run/crio", "/run/podman", "/var/run/podman",
	"/run/dbus", "/var/run/dbus", "/run/systemd", "/var/run/systemd",
	"/run/user", "/var/run/user",
}

// runtimeDirs are directories so broad that allowing a socket in them would allow the runtime sockets beside it.
var runtimeDirs = []string{"/run", "/var/run", "/", "/var", "/tmp"}

// RuntimeSocket reports whether a Unix socket allowance names a container runtime's or the system's own socket or a directory holding them, which no pipeline may allow.
func RuntimeSocket(path string) bool {
	path = filepath.Clean(path)
	if slices.Contains(runtimeDirs, path) {
		return true
	}
	switch filepath.Base(path) {
	case "docker.sock", "containerd.sock", "podman.sock", "crio.sock", "dockershim.sock", "system_bus_socket":
		return true
	}
	for _, socket := range runtimeSockets {
		if path == socket || strings.HasPrefix(path, socket+"/") {
			return true
		}
	}
	return false
}

// egressProxyEndpoint is the egress proxy's host:port, which no plugin reaches directly.
func egressProxyEndpoint(proxy *url.URL) string {
	if proxy == nil {
		return ""
	}
	port := proxy.Port()
	if port == "" {
		port = "80"
		if proxy.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(strings.ToLower(proxy.Hostname()), port)
}
