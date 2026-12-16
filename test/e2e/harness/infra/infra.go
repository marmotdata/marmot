// Package infra tells an infrastructure failure (the Docker daemon, an image pull, a container that could not be started, a download that could not reach the network) from a failure of what is under test, so only the first is reported as SKIP-INFRA. It has no build tag so the runner and the tests share it.
package infra

import "strings"

// patterns are lowercase fragments of the messages Docker, docker compose and the Go toolchain print when the daemon, a registry or the network failed rather than the fixture or Marmot.
var patterns = []string{
	"cannot connect to the docker daemon",
	"is the docker daemon running",
	"pull access denied",
	"manifest unknown",
	"toomanyrequests",
	"failed to resolve reference",
	"error pulling image",
	"failed to copy: httpreadseeker",
	"port is already allocated",
	"address already in use",
	"no space left on device",
	"oci runtime create failed",
	"failed to create shim",
	"failed to create task",
	"error response from daemon: conflict",
	"tls handshake timeout",
	"i/o timeout",
	"no such host",
	"connection reset by peer",
	"temporary failure in name resolution",
	"proxy.golang.org",
	"network is unreachable",
	"error response from daemon: get ",
}

// Is reports whether output (from docker compose up, a pull or go build) shows a daemon, registry, network or container-start failure. A container that started and then exited, a failed health check or a compile error is not infrastructure.
func Is(output string) bool {
	low := strings.ToLower(output)
	for _, p := range patterns {
		if strings.Contains(low, p) {
			return true
		}
	}
	// docker compose reports a failed pull as "Image <ref> Error <reason>".
	for _, line := range strings.Split(output, "\n") {
		if l := strings.TrimSpace(line); strings.HasPrefix(l, "Image ") && strings.Contains(l, " Error") {
			return true
		}
	}
	return false
}
