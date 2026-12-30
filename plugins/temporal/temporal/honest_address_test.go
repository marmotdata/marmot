package temporal

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"go.temporal.io/api/nexus/v1"
)

func TestNexusEndpointIsNamedAfterItsName(t *testing.T) {
	for _, address := range []string{"https://h/x?page=1", "https://h/ana@home#daily", "https://u:p4ss@h/x"} {
		b := &builder{config: &Config{}, result: &pluginsdk.DiscoveryResult{}, seen: map[string]string{}, edges: map[string]bool{}}
		b.addNexusEndpoint(&nexus.Endpoint{Spec: &nexus.EndpointSpec{Name: "shop", Target: &nexus.EndpointTarget{Variant: &nexus.EndpointTarget_External_{External: &nexus.EndpointTarget_External{Url: address}}}}})
		assert.Equal(t, b.config.AssetMRN(nexusEndpointType, provider, "shop"), *b.result.Assets[0].MRN, address)
	}
}
