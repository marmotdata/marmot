package mariadb

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listen counts who connects to a local port and hangs up on them.
func listen(t *testing.T) (port int, calls *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	calls = new(atomic.Int32)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			calls.Add(1)
			_ = conn.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, calls
}

func TestOpen_ConnectsOnlyToItsHost(t *testing.T) {
	port, calls := listen(t)
	other, otherCalls := listen(t)
	elsewhere := fmt.Sprintf("x@tcp(127.0.0.1:%d)/shop?allowCleartextPasswords=true&a=", other)

	for _, tc := range []struct{ user, password, database string }{
		{"marmot", "pw", elsewhere},
		{elsewhere, "pw", "shop"},
		{"marmot", elsewhere, "shop"},
	} {
		calls.Store(0)
		config := &Config{Host: "127.0.0.1", Port: port, User: tc.user, Password: tc.password, TLS: "false"}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		db, err := config.open(ctx, tc.database)
		require.NoError(t, err)
		require.Error(t, db.PingContext(ctx))
		_ = db.Close()
		cancel()

		assert.Positive(t, calls.Load())
		assert.Zero(t, otherCalls.Load())
	}
}

func TestDriverConfig_KeepsUnusualNamesAndPasswords(t *testing.T) {
	const odd = "a:b@c/d?e#f%41 g"
	cfg := (&Config{Host: "db.internal", Port: 3306, User: odd, Password: odd, TLS: "true"}).driverConfig(odd)

	assert.Equal(t, []string{odd, odd, odd}, []string{cfg.User, cfg.Passwd, cfg.DBName})
	assert.Equal(t, "db.internal:3306", cfg.Addr)
	assert.Equal(t, "true", cfg.TLSConfig)
	assert.False(t, cfg.AllowCleartextPasswords)
	assert.True(t, cfg.ParseTime)
}
