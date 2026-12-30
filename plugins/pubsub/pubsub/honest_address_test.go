package pubsub

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSubscriptionIsNamedAfterItsID(t *testing.T) {
	s := &Source{config: &Config{}}
	want := s.config.AssetMRN("Subscription", provider, "orders")
	for _, endpoint := range []string{"", "https://h/x?page=1", "https://h/ana@home#daily", "https://u:p4ss@h/x"} {
		assert.Equal(t, want, *s.subscriptionAsset(subscriptionInfo{ID: "orders", PushEndpoint: endpoint}).MRN, endpoint)
	}
}
