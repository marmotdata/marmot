package postgresql

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// Closing the pool waits for the connection still being made, which has a limit of its own only because the plugin sets one.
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

	for _, mode := range []string{"disable", "require"} {
		t.Run(mode, func(t *testing.T) {
			start := time.Now()
			done := make(chan error, 1)
			go func() {
				s := &Source{config: &Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, User: "u", Password: "p", SSLMode: mode}}
				done <- s.initConnection(context.Background(), "postgres")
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
