package modelconn

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhatNoConnectedModelMayReceive(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	is := func(want Stop, why string) {
		t.Helper()
		got, err := s.Stops(ctx)
		require.NoError(t, err)
		assert.Equal(t, want, got, why)
	}
	set := func(allowed, untraced string) {
		t.Helper()
		_, err := s.SetSensitiveData(ctx, SensitiveData{Allowed: allowed, Untraced: untraced}, "")
		require.NoError(t, err)
	}
	is(StopsNothing, "nothing is connected, which is told apart")
	in := ollamaInput("Hosted")
	_, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	is(StopsUntraced, "a model nobody declared the place of counts as external")
	set(AllowedLocalPrivate, UntracedAllowed)
	is(StopsSensitive, "")
	set(AllowedAny, UntracedSensitive)
	is(StopsNothing, "the rule is off")

	in.Name, in.Location = "Bedrock", LocationPrivate
	_, err = s.Create(ctx, in, "admin")
	require.NoError(t, err)
	set(AllowedLocal, UntracedSensitive)
	is(StopsUntraced, "only local models may")
	set(AllowedLocalPrivate, UntracedSensitive)
	is(StopsNothing, "one of them may")
}
