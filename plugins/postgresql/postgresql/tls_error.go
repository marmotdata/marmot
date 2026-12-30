package postgresql

import (
	"bytes"
	"context"
	"errors"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
)

// errBeforeTLS is what a server means that answers a request for TLS with an error, as PostgreSQL does when it can't start another process. What it says is left out, as nothing vouches for it yet.
var errBeforeTLS = errors.New("the server answered with an error before TLS was agreed, which can mean that it is overloaded")

// tellErrorFromNoTLS keeps a server in trouble from passing for one without TLS, which pgx takes every answer but yes for.
func tellErrorFromNoTLS(config *pgconn.Config) {
	dial := config.DialFunc
	config.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &asksForTLS{Conn: conn}, nil
	}
}

// sslRequest is the message with which a client asks for TLS.
var sslRequest = []byte{0, 0, 0, 8, 4, 210, 22, 47}

type asksForTLS struct {
	net.Conn
	asked bool
}

func (c *asksForTLS) Write(b []byte) (int, error) {
	c.asked = bytes.Equal(b, sslRequest)
	return c.Conn.Write(b)
}

func (c *asksForTLS) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if c.asked && n > 0 {
		c.asked = false
		if b[0] == 'E' {
			return 0, errBeforeTLS
		}
	}
	return n, err
}
