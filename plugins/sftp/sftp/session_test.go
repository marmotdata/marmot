package sftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// serveSSH starts an SSH server that lets everybody in and hands each channel to session.
func serveSSH(t *testing.T, session func(ssh.Channel)) *Config {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	require.NoError(t, err)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				_, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					c, requests, err := channel.Accept()
					if err != nil {
						return
					}
					go func() {
						for r := range requests {
							_ = r.Reply(true, nil)
						}
					}()
					go session(c)
				}
			}()
		}
	}()
	return &Config{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "u", Password: "p"}
}

func TestTheLimitCoversTheStartOfTheSession(t *testing.T) {
	defer func(limit time.Duration) { dialTimeout = limit }(dialTimeout)
	dialTimeout = 500 * time.Millisecond
	config := serveSSH(t, func(ssh.Channel) {})
	done := make(chan error, 1)
	go func() {
		_, err := connect(context.Background(), config)
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "starting sftp session")
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting after 10 s")
	}
}

func TestTheLimitEndsOnceTheSessionHasStarted(t *testing.T) {
	defer func(limit time.Duration) { dialTimeout = limit }(dialTimeout)
	dialTimeout = 500 * time.Millisecond
	config := serveSSH(t, func(c ssh.Channel) {
		defer c.Close()
		server, err := sftp.NewServer(c, sftp.ReadOnly())
		if err == nil {
			_ = server.Serve()
		}
	})
	conn, err := connect(context.Background(), config)
	require.NoError(t, err)
	defer conn.Close()
	time.Sleep(2 * dialTimeout)
	_, err = conn.client.ReadDir(t.TempDir())
	require.NoError(t, err)
}
