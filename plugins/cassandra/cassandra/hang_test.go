package cassandra

import (
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

// The driver has no limit on the TLS handshake.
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

	for _, secure := range []bool{true, false} {
		t.Run(fmt.Sprintf("ssl %t", secure), func(t *testing.T) {
			start := time.Now()
			done := make(chan error, 1)
			go func() {
				_, err := connect(&Config{Hosts: []string{"127.0.0.1"}, Port: listener.Addr().(*net.TCPAddr).Port, SSL: secure, SSLSkipVerify: true, ConnectTimeoutSeconds: 1})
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
