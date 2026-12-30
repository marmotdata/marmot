package land

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/plugin"
)

func TestTheRefresherWorksWhenARunEndsAndLeavesRestBetween(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var passes atomic.Int32
		var took atomic.Int64
		var small atomic.Bool
		r := &Refresher{every: time.Minute, growing: func(context.Context) bool { return small.Load() }, wake: make(chan struct{}, 1), refresh: func(context.Context) error {
			passes.Add(1)
			time.Sleep(time.Duration(took.Load()))
			if passes.Load() == 1 {
				panic("the first pass breaks")
			}
			return nil
		}}
		r.Start(t.Context())
		synctest.Wait()
		assert.EqualValues(t, 1, passes.Load(), "what changed while no server ran")
		r.IngestionFinished(t.Context(), &plugin.Run{})
		r.IngestionFinished(t.Context(), &plugin.Run{})
		synctest.Wait()
		assert.EqualValues(t, 1, passes.Load(), "a minute is left between two")
		time.Sleep(61 * time.Second)
		synctest.Wait()
		assert.EqualValues(t, 2, passes.Load(), "two runs that end together make one pass")
		took.Store(int64(time.Minute))
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		assert.EqualValues(t, 3, passes.Load())
		time.Sleep(8 * time.Minute)
		synctest.Wait()
		assert.EqualValues(t, 3, passes.Load(), "ten times as long as it took is left")
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		assert.EqualValues(t, 4, passes.Load())
		small.Store(true)
		time.Sleep(12 * time.Minute)
		synctest.Wait()
		before := passes.Load()
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		assert.GreaterOrEqual(t, passes.Load(), before+2, "a land that has only begun isn't kept waiting")
		r.Stop()
		r.Stop()
		var none *Refresher
		none.Stop()
	})
}
