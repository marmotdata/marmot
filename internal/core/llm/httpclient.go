package llm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"

	"github.com/marmotdata/marmot/internal/core/netpolicy"
)

// ErrRefusedAddress is returned when a model's address is, or resolves to, a link-local or cloud metadata address. No model runs there; loopback and private addresses are fine, since many do.
var ErrRefusedAddress = errors.New("link-local and cloud metadata addresses are not allowed for a model")

// ErrNotThisMachine is returned when Docker's name for the machine under a container leads to a public address.
var ErrNotThisMachine = fmt.Errorf("%w: host.docker.internal leads to a public address", ErrRefusedAddress)

// RedirectError is returned when a model's server sends a request on to another server, which is not followed because the API key was given for the first.
type RedirectError struct {
	// To is the scheme and host the server named.
	To string
}

func (e *RedirectError) Error() string {
	return "the server redirects to " + e.To + ", which Marmot does not follow"
}

// RefusedHost reports whether a URL's host is itself an address models may not have. A name is checked once it is resolved, when Marmot connects.
func RefusedHost(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && netpolicy.LinkLocalOrMetadata(ip)
}

// modelHTTPClient makes every request to a model's server, so connections are shared between the models built for each conversation.
var modelHTTPClient = sync.OnceValue(func() *http.Client {
	base := netpolicy.Transport(netpolicy.LinkLocalOrMetadata, ErrRefusedAddress)
	keepDockerHostNear(base)
	return &http.Client{
		Transport:     &modelTransport{base: base},
		CheckRedirect: checkRedirect,
	}
})

// dockerHost is Docker's name for the machine a container runs on. Outside a container it is a name like any other.
const dockerHost = "host.docker.internal"

// keepDockerHostNear makes requests to dockerHost go straight there, with no proxy, and refuses a public address behind it.
func keepDockerHostNear(t *http.Transport) {
	named := func(host string) bool { return strings.EqualFold(strings.TrimSuffix(host, "."), dockerHost) }
	proxy, dial := t.Proxy, t.DialContext
	t.Proxy = func(req *http.Request) (*url.URL, error) {
		if proxy == nil || named(req.URL.Hostname()) {
			return nil, nil
		}
		return proxy(req)
	}
	near := netpolicy.Transport(func(ip netip.Addr) bool { return !netpolicy.Internal(ip) || netpolicy.LinkLocalOrMetadata(ip) }, ErrNotThisMachine).DialContext
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if host, _, err := net.SplitHostPort(address); err == nil && named(host) {
			return near(ctx, network, address)
		}
		return dial(ctx, network, address)
	}
}

// modelTransport checks the destination of a request that goes through a proxy, which the dialler never sees; the dialler checks every other one.
type modelTransport struct {
	base *http.Transport
}

func (t *modelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.refused(req) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrRefusedAddress
	}
	return t.base.RoundTrip(req)
}

func (t *modelTransport) refused(req *http.Request) bool {
	host := req.URL.Hostname()
	if RefusedHost(host) {
		return true
	}
	if t.base.Proxy == nil {
		return false
	}
	if proxy, err := t.base.Proxy(req); err != nil || proxy == nil {
		return false
	}
	// A name only the proxy can resolve is left to the proxy
	ips, err := net.DefaultResolver.LookupNetIP(req.Context(), "ip", host)
	if err != nil {
		return false
	}
	for _, ip := range ips {
		if netpolicy.LinkLocalOrMetadata(ip) {
			return true
		}
	}
	return false
}

// checkRedirect follows a redirect only within the server the request was for, or to the same host over HTTPS.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("the server redirects too many times")
	}
	if from := via[0].URL; !sameServer(from, req.URL) {
		return &RedirectError{To: req.URL.Scheme + "://" + req.URL.Host}
	}
	return nil
}

func sameServer(from, to *url.URL) bool {
	if !strings.EqualFold(from.Hostname(), to.Hostname()) {
		return false
	}
	if from.Scheme == to.Scheme {
		return port(from) == port(to)
	}
	return from.Scheme == "http" && to.Scheme == "https" && port(from) == "80" && port(to) == "443"
}

func port(u *url.URL) string {
	switch {
	case u.Port() != "":
		return u.Port()
	case u.Scheme == "https":
		return "443"
	}
	return "80"
}
