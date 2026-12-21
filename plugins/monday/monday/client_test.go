package monday

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComplexityBudgetIsWaitedOut(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
		wait   time.Duration
	}{
		{"retry_in_seconds", false, 7 * time.Second},
		{"legacy ComplexityException", true, 12 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.budget, f.legacyBudget = 2, tc.legacy
			var waits []time.Duration
			s := f.source()
			s.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
			r, err := s.Discover(context.Background(), pluginsdk.RawConfig{"token": testToken})
			require.NoError(t, err)
			assert.Len(t, r.Assets, 5)
			assert.Equal(t, []time.Duration{tc.wait, tc.wait}, waits)
		})
	}
}

func TestBudgetGivesUpAfterRetries(t *testing.T) {
	f := newFake(t)
	f.budget = maxRetries + 5
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken})
	assert.ErrorContains(t, err, "COMPLEXITY_BUDGET_EXHAUSTED")
}

func TestMutationRetriedOnlyForTheBudget(t *testing.T) {
	f := newFake(t)
	f.budget = 1
	c := newClient(context.Background(), f.srv.URL+"/v2", testToken, "test")
	c.sleep = func(context.Context, time.Duration) error { return nil }
	require.NoError(t, c.mutate(context.Background(), addUpdateMutation, map[string]any{"item": "5001", "body": "x"}, nil))
	assert.Equal(t, []string{"MarmotAddUpdate", "MarmotAddUpdate"}, f.ops(), "a mutation refused for the budget never ran, so it is sent again")

	f.failOp["MarmotAddUpdate"] = "Internal server error"
	err := c.mutate(context.Background(), addUpdateMutation, map[string]any{"item": "5001", "body": "x"}, nil)
	assert.ErrorContains(t, err, "Internal server error")
	assert.Len(t, f.ops(), 3, "any other failure is never retried")
}

func TestWaitFor(t *testing.T) {
	five := 5
	big := 600
	assert.Equal(t, 5*time.Second, waitFor(&five, "", nil))
	assert.Equal(t, 30*time.Second, waitFor(nil, "Complexity budget exhausted, reset in 30 seconds", nil))
	assert.Equal(t, defaultBackoff, waitFor(nil, "slow down", nil))
	assert.Zero(t, waitFor(&big, "", nil), "a wait over the cap is reported, not slept through")
}
