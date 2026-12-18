package community

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckWildcardsRefusesAnyPublicSuffix(t *testing.T) {
	for _, host := range []string{"*.co.uk", "*.herokuapp.com", "*.github.io", "*.ngrok-free.app", "*.workers.dev", "*.s3.amazonaws.com", "*.blogspot.com", "*.r2.dev", "*.compute.amazonaws.com"} {
		err := CheckWildcards(pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "db.example.com", Port: 443}, {Host: host, Port: 443}}})
		require.Error(t, err, host)
		assert.Contains(t, err.Error(), "permissions.network[1]")
		assert.Contains(t, err.Error(), "public suffix")
	}
	for _, host := range []string{"*.example.com", "*.snowflakecomputing.com", "*.eu.example.com", "*.orders.herokuapp.com", "*.amazonaws.com", "api.github.io"} {
		assert.NoError(t, CheckWildcards(pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: host, Port: 443}}}), host)
	}
}
