package temporal

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"go.temporal.io/api/nexus/v1"
)

func TestNexusTargetIsSentWithoutSecrets(t *testing.T) {
	b := &builder{config: &Config{}, result: &pluginsdk.DiscoveryResult{}, seen: map[string]string{}, edges: map[string]bool{}}
	b.addNexusEndpoint(&nexus.Endpoint{Spec: &nexus.EndpointSpec{Name: "shop", Target: &nexus.EndpointTarget{Variant: &nexus.EndpointTarget_External_{External: &nexus.EndpointTarget_External{Url: "https://u:p4ss@h.example.com:8443/x?t=p4ss"}}}}})
	assert.Equal(t, "https://h.example.com:8443/x", b.result.Assets[0].Metadata["target_url"])
}
