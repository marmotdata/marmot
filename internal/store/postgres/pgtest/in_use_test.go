package pgtest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The server gives up on copying a database after five seconds when somebody is connected to it.
func TestACopyWaitsForWhoIsConnected(t *testing.T) {
	source := EmptyDB(t)
	held, err := source.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	name := held.Conn().Config().Database
	go func() {
		time.Sleep(7 * time.Second)
		held.Release()
		source.Close()
	}()
	copied := newDB(t, " TEMPLATE "+pgx.Identifier{name}.Sanitize())
	if err := copied.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}
