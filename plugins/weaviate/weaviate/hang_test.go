package weaviate

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// A read that timed out is not repeated, so the wait is one time limit and not four.
func TestAServerThatNeverAnswersEndsTheWait(t *testing.T) {
	defer func(limit time.Duration) { readTimeout = limit }(readTimeout)
	readTimeout = time.Second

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

	start := time.Now()
	done := make(chan error, 1)
	go func() {
		c := newClient(&http.Client{}, "http://"+listener.Addr().String(), auth{})
		done <- c.do(context.Background(), http.MethodGet, "/x", nil, nil, true, nil)
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error from a server that never answered")
		}
		if time.Since(start) < 500*time.Millisecond {
			t.Fatalf("it never got to waiting: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("still waiting after 3 s")
	}
}
