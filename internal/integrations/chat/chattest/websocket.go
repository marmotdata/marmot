// Package chattest is the kit for testing chat platforms without a network: a fake websocket, a fake web API, a Handler that records what it is given and a whole fake Platform for testing what stands on one.
package chattest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// patience is how long a test waits for something that should happen at once.
const patience = 5 * time.Second

// Conn is one fake websocket. The test plays the platform: it sends with Send and reads what the client wrote with Next.
type Conn struct {
	URL     string
	in      chan []byte
	out     chan []byte
	closed  chan struct{}
	once    sync.Once
	mu      sync.Mutex
	closeBy *chat.CloseError
	code    int
}

func newConn(url string) *Conn {
	return &Conn{URL: url, in: make(chan []byte, 64), out: make(chan []byte, 64), closed: make(chan struct{})}
}

// Read implements chat.Conn.
func (c *Conn) Read() ([]byte, error) {
	// What was sent before the close is still delivered.
	select {
	case b := <-c.in:
		return b, nil
	default:
	}
	select {
	case b := <-c.in:
		return b, nil
	case <-c.closed:
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closeBy != nil {
			return nil, c.closeBy
		}
		return nil, errors.New("closed")
	}
}

// Write implements chat.Conn.
func (c *Conn) Write(data []byte) error {
	select {
	case <-c.closed:
		return errors.New("closed")
	case c.out <- data:
		return nil
	}
}

// Close implements chat.Conn.
func (c *Conn) Close(code int) error {
	c.once.Do(func() {
		c.mu.Lock()
		c.code = code
		c.mu.Unlock()
		close(c.closed)
	})
	return nil
}

// Send delivers a message to the client.
func (c *Conn) Send(data string) { c.in <- []byte(data) }

// CloseWith closes from the platform's side with a code.
func (c *Conn) CloseWith(code int) {
	c.mu.Lock()
	c.closeBy = &chat.CloseError{Code: code}
	c.mu.Unlock()
	_ = c.Close(code)
}

// CloseCode waits for the connection to close and returns the code it closed with.
func (c *Conn) CloseCode() (int, error) {
	select {
	case <-c.closed:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.code, nil
	case <-time.After(patience):
		return 0, errors.New("the connection is still open")
	}
}

// Next returns what the client wrote next, or fails after a few seconds.
func (c *Conn) Next() ([]byte, error) {
	select {
	case b := <-c.out:
		return b, nil
	case <-time.After(patience):
		return nil, errors.New("nothing written")
	}
}

// Dialer hands out fake connections and records them.
type Dialer struct {
	Conns chan *Conn
}

// NewDialer returns a Dialer.
func NewDialer() *Dialer { return &Dialer{Conns: make(chan *Conn, 16)} }

// Dial implements chat.Dialer.
func (d *Dialer) Dial(_ context.Context, url string) (chat.Conn, error) {
	c := newConn(url)
	d.Conns <- c
	return c, nil
}

// Accept returns the next connection the client opened.
func (d *Dialer) Accept() (*Conn, error) {
	select {
	case c := <-d.Conns:
		return c, nil
	case <-time.After(patience):
		return nil, errors.New("no connection opened")
	}
}
