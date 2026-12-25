package postgresql

import (
	"io"
	"net"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// A server that can't start another process answers a request for TLS with an E and its reason, and one without TLS with an N.
func TestAnOverloadedServerDoesNotPassForOneWithoutTLS(t *testing.T) {
	for answer, says := range map[string]string{
		"Ecould not fork new process for connection: Cannot allocate memory\n\x00": errBeforeTLS.Error(),
		"N": "server refused TLS connection",
	} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				if _, err := io.ReadFull(conn, make([]byte, 8)); err == nil {
					_, _ = conn.Write([]byte(answer))
				}
				_ = conn.Close()
			}
		}()
		source := &Source{}
		_, err = source.Discover(t.Context(), pluginsdk.RawConfig{"host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port, "user": "marmot", "password": "canary-value", "ssl_mode": "require"})
		require.ErrorContains(t, err, says)
		require.NotContains(t, err.Error(), "allocate memory")
	}
}
