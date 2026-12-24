package neo4j

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// The driver waits for the first answer for as long as its context allows, and a run has no deadline.
func TestAServerThatNeverAnswersEndsTheWait(t *testing.T) {
	defer func(limit time.Duration) { connectTimeout = limit }(connectTimeout)
	connectTimeout = time.Second

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c) }()
		}
	}()

	for _, scheme := range []string{"bolt", "bolt+ssc", "neo4j"} {
		t.Run(scheme, func(t *testing.T) {
			start := time.Now()
			done := make(chan error, 1)
			go func() {
				_, err := dial(context.Background(), &Config{URI: scheme + "://" + listener.Addr().String(), Username: "u", Password: "p"})
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("no error from a server that never answered")
				}
				if time.Since(start) < 500*time.Millisecond {
					t.Fatalf("it never got to waiting: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("still waiting after 10 s")
			}
		})
	}
}
