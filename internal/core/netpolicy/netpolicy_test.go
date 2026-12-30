package netpolicy

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLinkLocalOrMetadata(t *testing.T) {
	for _, s := range []string{
		"169.254.169.254", "169.254.170.2", "::ffff:169.254.169.254", "64:ff9b::a9fe:a9fe",
		"fe80::1", "fe80::1%eth0", "fd00:ec2::254", "fd20:ce::254",
		"100.100.100.200", "168.63.129.16", "192.0.0.192", "224.0.0.1", "ff02::1",
	} {
		assert.True(t, LinkLocalOrMetadata(netip.MustParseAddr(s)), s)
	}
	for _, s := range []string{
		"127.0.0.1", "::1", "0.0.0.0", "10.0.0.5", "172.17.0.1", "192.168.1.20", "fd12:3456::1", "::ffff:192.168.1.20",
		"100.64.0.10", "1.1.1.1", "2606:4700:4700::1111", "64:ff9b::101:101",
	} {
		assert.False(t, LinkLocalOrMetadata(netip.MustParseAddr(s)), s)
	}
	assert.True(t, LinkLocalOrMetadata(netip.Addr{}), "an address that could not be read is refused")
}
