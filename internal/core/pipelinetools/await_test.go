package pipelinetools

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestACallWaitsForToolsThatStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var told []string
		tell := func(name string) { told = append(told, name) }
		// takes asks for tools that start after a while, and says how long the call was held and whether they were there.
		takes := func(ctx context.Context, start time.Duration) (held time.Duration, there bool) {
			began := time.Now()
			Started(ctx, func() (bool, string) {
				there = time.Since(began) >= start
				return !there, "GitHub"
			})
			return time.Since(began), there
		}
		held, there := takes(Await(t.Context(), 45*time.Second, tell), 17*time.Second)
		assert.True(t, there)
		assert.Equal(t, 17*time.Second, held)
		assert.Equal(t, []string{"GitHub"}, told, "said once")

		held, there = takes(Await(t.Context(), 45*time.Second, nil), time.Hour)
		assert.False(t, there)
		assert.Equal(t, 45*time.Second, held, "a sensible bound")

		one := Await(t.Context(), 45*time.Second, nil)
		_, _ = takes(one, 40*time.Second)
		held, _ = takes(one, time.Hour)
		assert.Equal(t, 5*time.Second, held, "over all of the call and not each pipeline")

		for name, ctx := range map[string]context.Context{"a page": t.Context(), "a list": NoWait(Await(t.Context(), time.Minute, nil))} {
			held, _ = takes(ctx, time.Hour)
			assert.Zero(t, held, name)
		}
		gone, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		held, _ = takes(Await(gone, 45*time.Second, nil), time.Hour)
		assert.Equal(t, time.Second, held, "nobody is there to hear it")
	})
}
