package gcs

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/plugin-sdk"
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

// An unreachable endpoint must fail the run within the connection check's bound: the storage client retries a refused connection for as long as the context allows, and the host gives Discover no deadline of its own.
func TestDiscover_FailsFastWhenTheEndpointIsUnreachable(t *testing.T) {
	source := &Source{connectTimeout: time.Second}
	config := pluginsdk.RawConfig{
		"project_id":   "e2e-project",
		"endpoint":     "http://" + closedEndpoint(t) + "/storage/v1/",
		"disable_auth": true,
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
		t.Fatal("Discover was still running 15s after starting against an unreachable endpoint, want an error once the 1s connection check expires")
	}
}

// bucketServer lists one bucket, landing, and answers its object listing with objects.
func bucketServer(t *testing.T, objects http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/b/landing/o") {
			objects(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"kind":"storage#buckets","items":[{"name":"landing","location":"EU","timeCreated":"2026-01-01T00:00:00Z"}]}`))
	}))
	t.Cleanup(server.Close)
	return server.URL + "/storage/v1/"
}

func countConfig(endpoint string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"project_id": "e2e-project", "disable_auth": true, "endpoint": endpoint, "include_object_count": true}
}

// The fake's happy path counts landing's objects, so the failure tests below fail on the refused or slow call alone.
func TestDiscover_CountsTheBucketsObjects(t *testing.T) {
	endpoint := bucketServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"kind":"storage#objects","items":[{"name":"a.csv","bucket":"landing"},{"name":"b.csv","bucket":"landing"}]}`))
	})

	result, err := (&Source{}).Discover(t.Context(), countConfig(endpoint))
	require.NoError(t, err)
	require.Len(t, result.Assets, 1)
	require.EqualValues(t, 2, result.Assets[0].Metadata["object_count"])
}

// An object count that fails fails the run rather than writing the bucket without its count.
func TestDiscover_ObjectCountFailureFailsTheRun(t *testing.T) {
	endpoint := bucketServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"storage.objects.list denied"}}`))
	})

	_, err := (&Source{}).Discover(t.Context(), countConfig(endpoint))
	require.Error(t, err)
	require.Contains(t, err.Error(), "landing")
}

// A deadline that expires while objects are being counted fails the run.
func TestDiscover_DeadlineDuringTheObjectCountFailsTheRun(t *testing.T) {
	endpoint := bucketServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
		_, _ = w.Write([]byte(`{"kind":"storage#objects"}`))
	})

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := (&Source{}).Discover(ctx, countConfig(endpoint))
	require.Error(t, err)
}
