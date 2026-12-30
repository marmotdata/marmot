package azureblob

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpoint_OnlyTheEndpointSettingLeavesAzure(t *testing.T) {
	for _, name := range []string{"other.example/", "other.example#", "me@other.example", "a?b", "a.b", ""} {
		_, err := (&Config{AccountName: name}).endpoint()
		require.ErrorContains(t, err, "account_name", name)
	}
	for _, name := range []string{"shopdata1", "shopdata1-secondary"} {
		got, err := (&Config{AccountName: name}).endpoint()
		require.NoError(t, err)
		assert.Equal(t, "https://"+name+".blob.core.windows.net/", got)
	}
	got, err := (&Config{AccountName: "devstoreaccount1", Endpoint: "http://127.0.0.1:10000/devstoreaccount1"}).endpoint()
	require.NoError(t, err)
	assert.Equal(t, "http://127.0.0.1:10000/devstoreaccount1", got)
}
