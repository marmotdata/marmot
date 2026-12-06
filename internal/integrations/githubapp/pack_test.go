package githubapp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPackIDs(t *testing.T) {
	ids := []int64{900_000_001, 5, 5, 1_200_000_000, 42}
	got, err := unpackIDs(packIDs(ids))
	require.NoError(t, err)
	assert.Equal(t, []int64{5, 42, 900_000_001, 1_200_000_000}, got)

	empty, err := unpackIDs(packIDs(nil))
	require.NoError(t, err)
	assert.Empty(t, empty)

	_, err = unpackIDs([]byte{0x00})
	assert.Error(t, err, "zero delta")
	_, err = unpackIDs([]byte{0xff})
	assert.Error(t, err, "truncated varint")

	many := make([]int64, maxRepos+1)
	for i := range many {
		many[i] = int64(i + 1)
	}
	_, err = unpackIDs(packIDs(many))
	assert.Error(t, err, "over maxRepos")

	full := make([]int64, maxRepos)
	for i := range full {
		full[i] = int64(1_000_000_000 + i*2_000_003)
	}
	assert.Less(t, len(packIDs(full)), 2048, "500 ids stay small enough for a redirect URL")
}
