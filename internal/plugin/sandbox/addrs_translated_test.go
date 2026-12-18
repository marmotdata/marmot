package sandbox

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
)

// An IPv4 address written as an IPv4-mapped or IPv4-translated IPv6 address is never public: the IPv4 address it carries decides, and a public one reached that way is still private.
func TestIPv4InsideIPv6IsNeverPublic(t *testing.T) {
	for addr, want := range map[string]addrClass{
		"::ffff:127.0.0.1":         addrPrivate,
		"::ffff:10.0.0.1":          addrPrivate,
		"::ffff:169.254.169.254":   addrNever,
		"::ffff:0:127.0.0.1":       addrPrivate,
		"::ffff:0:10.0.0.1":        addrPrivate,
		"::ffff:0:169.254.169.254": addrNever,
		"::ffff:0:93.184.216.34":   addrPrivate,
		"::ffff:0:0:0":             addrNever,
	} {
		assert.Equal(t, want, classify(netip.MustParseAddr(addr)), addr)
	}
}
