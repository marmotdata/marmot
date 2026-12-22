package webhook

import (
	"errors"
	"net/http"
	"net/netip"
	"time"

	"github.com/marmotdata/marmot/internal/core/netpolicy"
)

// errDisallowedAddress is returned when a webhook connection would reach a loopback, private or otherwise internal address.
var errDisallowedAddress = errors.New("webhook destination address is not allowed")

// dialControl rejects connections to disallowed addresses after DNS resolution, which covers redirects and DNS rebinding as well as the stored URL.
var dialControl = netpolicy.DialControl(isDisallowedIP, errDisallowedAddress)

// isDisallowedIP reports whether ip is an address webhooks must never connect to.
func isDisallowedIP(ip netip.Addr) bool { return netpolicy.Internal(ip) }

// newDeliveryClient returns an HTTP client that only connects to public addresses, does not use environment proxies so the dial check sees the real destination and does not follow redirects.
func newDeliveryClient(timeout time.Duration) *http.Client {
	transport := netpolicy.Transport(isDisallowedIP, errDisallowedAddress)
	transport.Proxy = nil

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
