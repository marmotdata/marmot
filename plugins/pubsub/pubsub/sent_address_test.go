package pubsub

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPushEndpointIsSentWithoutSecrets(t *testing.T) {
	s := &Source{config: &Config{}}
	asset := s.subscriptionAsset(subscriptionInfo{ID: "orders", PushEndpoint: "https://u:p4ss@h.example.com:8443/x?t=p4ss"})
	assert.Equal(t, "https://h.example.com:8443/x", asset.Metadata["push_endpoint"])
}
