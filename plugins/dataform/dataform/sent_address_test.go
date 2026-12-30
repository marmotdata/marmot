package dataform

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitRemoteIsSentWithoutSecrets(t *testing.T) {
	var repo repository
	require.NoError(t, json.Unmarshal([]byte(`{"gitRemoteSettings":{"url":"https://u:p4ss@h.example.com:8443/x?t=p4ss"}}`), &repo))
	assert.Equal(t, "https://h.example.com:8443/x", repositoryMetadata(&Config{}, repo, nil)["git_remote_url"])
}
