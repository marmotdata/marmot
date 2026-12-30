package cmd

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServeUntilFinishesRequestsThenStops(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	started, stopped := make(chan struct{}), false
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		time.Sleep(200 * time.Millisecond)
		assert.False(t, stopped, "nothing is stopped under a request")
		w.WriteHeader(http.StatusTeapot)
	})}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() {
		ended <- serveUntil(ctx, srv, func() error { return srv.Serve(l) }, func() { stopped = true })
	}()
	answer := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + l.Addr().String())
		if err != nil {
			answer <- 0
			return
		}
		_ = resp.Body.Close()
		answer <- resp.StatusCode
	}()
	<-started
	cancel()
	require.NoError(t, <-ended)
	assert.Equal(t, http.StatusTeapot, <-answer)
	assert.True(t, stopped)

	stopped = false
	err = serveUntil(context.Background(), srv, func() error { return errors.New("port in use") }, func() { stopped = true })
	require.ErrorContains(t, err, "port in use")
	assert.True(t, stopped, "what was started before listening failed is stopped too")
}

func TestIsLocalRunner(t *testing.T) {
	assert.True(t, isLocalRunner([]string{"marmot", "ingest", "local-runner"}))
	assert.False(t, isLocalRunner([]string{"marmot", "ingest"}))
	assert.False(t, isLocalRunner([]string{"marmot", "ingest", "local-runner", "--help"}))
	assert.False(t, isLocalRunner([]string{"marmot", "run"}))
}
