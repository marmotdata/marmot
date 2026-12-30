package athena

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/athena"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type noQueries struct{ fakeAthena }

func (f *noQueries) GetNamedQuery(context.Context, *athena.GetNamedQueryInput, ...func(*athena.Options)) (*athena.GetNamedQueryOutput, error) {
	return nil, errors.New("AccessDeniedException")
}

// A login that may list saved queries but not read them.
func TestTester_SavedQueriesThatAreListedAndCannotBeRead(t *testing.T) {
	count := func(r *pluginsdk.DiscoveryResult) (n int) {
		for _, a := range r.Assets {
			if a.Type == typeSavedQuery {
				n++
			}
		}
		return n
	}
	whole, err := newTestSource(t, seedAthena(), seedGlue(), pluginsdk.RawConfig{}).discover(t.Context())
	require.NoError(t, err)
	require.Positive(t, count(whole))
	f := &noQueries{*seedAthena()}
	f.batchErr = errors.New("AccessDeniedException")
	result, err := newTestSource(t, f, seedGlue(), pluginsdk.RawConfig{}).discover(t.Context())
	require.NoError(t, err)
	assert.True(t, count(result) == count(whole) || len(result.NotRead) > 0, "%d saved queries instead of %d and nothing named", count(result), count(whole))
}
