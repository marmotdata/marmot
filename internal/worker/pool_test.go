package worker

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type job func()

func (job) ID() string { return "job-1" }

func (j job) Execute(context.Context) error {
	j()
	return nil
}

func TestAJobThatPanicsFreesItsWorkerAndIsLoggedWithoutItsWords(t *testing.T) {
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	p := NewPool(PoolConfig{Name: "x", MaxWorkers: 1})
	p.Start(context.Background())
	done := make(chan struct{})
	require.True(t, p.Submit(job(func() { panic("the row of Ada") })))
	require.True(t, p.Submit(job(func() { close(done) })))
	<-done
	p.semaphore <- struct{}{} // once the last job has let its worker go
	p.Stop()
	assert.Contains(t, logged.String(), `"job_id":"job-1"`)
	assert.Equal(t, 1, strings.Count(logged.String(), `"stack"`))
	assert.NotContains(t, logged.String(), "Ada")
}
