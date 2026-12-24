package webhook

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Azure's host agent answers on an address that looks public.
func TestReviewAWebhookReachesNoCloudsOwnAddress(t *testing.T) {
	for _, s := range []string{"169.254.169.254", "100.100.100.200", "192.0.0.192", "fd00:ec2::254", "168.63.129.16"} {
		assert.True(t, isDisallowedIP(netip.MustParseAddr(s)), s)
	}
}
