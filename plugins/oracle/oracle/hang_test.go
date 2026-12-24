package oracle

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// The driver starts TLS without a deadline, so a server that takes the connection and never answers would hold a test, a run or a query whatever the context says.
func TestAListenerThatNeverAnswersTheHandshakeEnds(t *testing.T) {
	hang := func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan struct{})
	config := listen(t, hang, hang)
	go func() {
		defer close(done)
		_, _ = openConnection(ctx, config)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting 20 s after its context of 1 s was over")
	}
}
