package worker

import (
	"context"
	"testing"
	"time"
)

func TestABatchThatPanicsIsFollowedByTheNext(t *testing.T) {
	done := make(chan int, 1)
	b := NewBatchProcessor(BatchConfig[int]{Name: "x", BatchSize: 1, FlushInterval: time.Hour, ProcessFn: func(_ context.Context, items []int) error {
		if items[0] == 1 {
			panic("first")
		}
		done <- items[0]
		return nil
	}})
	b.Start(context.Background())
	defer b.Stop()
	b.Add(1)
	b.Add(2)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the next batch was not processed")
	}
}
