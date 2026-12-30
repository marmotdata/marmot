package couchbase

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// Closing the cluster waits for the TLS handshakes under way, which a server that never answers does not end.
func TestAServerThatNeverAnswersEndsTheWait(t *testing.T) {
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

	for _, scheme := range []string{"couchbase", "couchbases"} {
		t.Run(scheme, func(t *testing.T) {
			start := time.Now()
			done := make(chan error, 1)
			go func() {
				s := &Source{config: &Config{ConnectionString: scheme + "://" + listener.Addr().String(), Username: "u", Password: "p", ConnectTimeoutSeconds: 1, SSLSkipVerify: true}}
				done <- s.connect(context.Background())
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
