package firehose

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/firehose/types"
	"github.com/stretchr/testify/assert"
)

func TestDestinationsAreSentWithoutSecrets(t *testing.T) {
	address := "https://u:p4ss@h.example.com:8443/x?t=p4ss"
	assert.Equal(t, "https://h.example.com:8443", splunkDestination(&types.SplunkDestinationDescription{HECEndpoint: &address}).Settings["hec_endpoint"])
	assert.Equal(t, "https://h.example.com:8443", httpEndpointDestination(&types.HttpEndpointDestinationDescription{EndpointConfiguration: &types.HttpEndpointDescription{Url: &address}}).Settings["url"])
	assert.Equal(t, "h.example.com:8443", hostPortFromURL(address, "443"))
}
