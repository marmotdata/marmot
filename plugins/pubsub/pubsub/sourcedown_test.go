package pubsub

import (
	"context"
	"net"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
)

// closedEndpoint returns an address nothing listens on, so every connection to it is refused.
func closedEndpoint(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return address
}

// An unreachable Pub/Sub must fail the run within the connection check's bound, not after the whole discovery deadline: gRPC retries Unavailable for as long as the context allows.
func TestDiscover_FailsFastWhenPubSubIsUnreachable(t *testing.T) {
	source := &Source{connectTimeout: time.Second}
	config := pluginsdk.RawConfig{
		"project_id":    "e2e-project",
		"emulator_host": closedEndpoint(t),
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := source.Discover(ctx, config)
		done <- err
	}()

	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("Discover was still running 15s after starting against an unreachable Pub/Sub, want an error once the 1s connection check expires")
	}
}
