//go:build linux

package localrunner

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// poolerInFront relays to the database like a connection pooler with a single client: every transaction reaches the same backend, but the process it named when the client connected is one it made up. mangle false relays everything as it is.
func poolerInFront(t *testing.T, target string, mangle bool) (host string, port int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = client.Close() }()
				db, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer func() { _ = db.Close() }()
				go func() { _, _ = io.Copy(db, client); _ = db.Close() }()
				header := make([]byte, 5)
				for {
					if _, err := io.ReadFull(db, header); err != nil {
						return
					}
					body := make([]byte, binary.BigEndian.Uint32(header[1:])-4)
					if _, err := io.ReadFull(db, body); err != nil {
						return
					}
					if mangle && header[0] == 'K' {
						binary.BigEndian.PutUint32(body, 0x5EED)
					}
					if _, err := client.Write(append(header[:5:5], body...)); err != nil {
						return
					}
				}
			}()
		}
	}()
	addr := l.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func TestTheLockIsNotTakenThroughAPooler(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.db.Config().ConnConfig
	target := net.JoinHostPort(c.Host, fmt.Sprint(c.Port))
	through := func(mangle bool) pgLocker {
		host, port := poolerInFront(t, target, mangle)
		return pgLocker{main: r.db, dsn: fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", c.User, c.Password, host, port, c.Database)}
	}

	_, err := through(true).TryLock(r.ctx)
	require.ErrorIs(t, err, errPooler)
	assert.Zero(t, r.lockHolder())

	// The same relay telling the truth is not taken for one.
	held, err := through(false).TryLock(r.ctx)
	require.NoError(t, err)
	require.NoError(t, held.Check(r.ctx))
	assert.NotZero(t, r.lockHolder())
	_, err = pgLocker{main: r.db, dsn: r.dsn()}.TryLock(r.ctx)
	require.ErrorIs(t, err, errHeld)

	var idle int
	require.NoError(t, held.(*pgLease).conn.QueryRow(r.ctx, `SELECT setting::int FROM pg_settings WHERE name = 'tcp_keepalives_idle'`).Scan(&idle))
	assert.Equal(t, 2, idle, "Postgres notices within seconds that this machine is gone")
	held.Release()
	assert.Eventually(t, func() bool { return r.lockHolder() == 0 }, 5*time.Second, 20*time.Millisecond)
}
