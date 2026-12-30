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

// refusingAthena stands in for a login that may list the catalogs and nothing else.
type refusingAthena struct{ fakeAthena }

func (f *refusingAthena) ListDatabases(context.Context, *athena.ListDatabasesInput, ...func(*athena.Options)) (*athena.ListDatabasesOutput, error) {
	return nil, errors.New("AccessDeniedException")
}

func (f *refusingAthena) ListWorkGroups(context.Context, *athena.ListWorkGroupsInput, ...func(*athena.Options)) (*athena.ListWorkGroupsOutput, error) {
	return nil, errors.New("AccessDeniedException")
}

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	s := newTestSource(t, seedAthena(), seedGlue(), pluginsdk.RawConfig{})
	whole, err := s.discover(t.Context())
	require.NoError(t, err)
	assert.Empty(t, whole.NotRead)

	s = newTestSource(t, &refusingAthena{*seedAthena()}, seedGlue(), pluginsdk.RawConfig{})
	result, err := s.discover(t.Context())
	require.NoError(t, err)
	kinds := map[string]bool{}
	for _, n := range result.NotRead {
		kinds[n.Type] = true
	}
	assert.True(t, kinds[typeWorkGroup] && kinds[typeSavedQuery], "%v", kinds)
	assert.True(t, kinds[typeDatabase], "%v", kinds)
}
