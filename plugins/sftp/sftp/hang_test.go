package sftp

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// A run has a deadline of its own, minutes away, which must not become the limit of the handshake.
func TestAServerThatNeverAnswersEndsTheWait(t *testing.T) {
	defer func(limit time.Duration) { dialTimeout = limit }(dialTimeout)
	dialTimeout = time.Second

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
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_, err := connect(ctx, &Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "u", Password: "p"})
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
}
