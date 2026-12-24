package netpolicy

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
)

// fec0::/10 was the private range of IPv6 before fc00::/7, and a network that still has it is as private.
func TestReviewSiteLocalAddressesAreInside(t *testing.T) {
	for _, s := range []string{"fec0::1", "feff::1"} {
		assert.True(t, Internal(netip.MustParseAddr(s)), s)
	}
}
