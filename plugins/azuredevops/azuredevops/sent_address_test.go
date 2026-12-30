package azuredevops

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepositoryIsSentWithoutSecrets(t *testing.T) {
	b := &builder{config: &Config{Organization: "me"}, result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]bool{}, repoByID: map[string]string{}, repoByKey: map[string]string{}}
	_, err := b.addRepository(t.Context(), nil, &project{Name: "shop"}, &repository{Name: "app", RemoteURL: "https://u:p4ss@h.example.com:8443/x?t=p4ss"}, "")
	require.NoError(t, err)
	assert.Equal(t, "https://h.example.com:8443/x", b.result.Assets[0].Metadata["remote_url"])
}
