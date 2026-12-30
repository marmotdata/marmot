//go:build linux

package localrunner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// heard is what one subscriber was told, by the file each event is about.
type heard struct {
	mu    sync.Mutex
	times map[string]int
	ended int
}

func (h *heard) add(ctx context.Context, ev pluginserve.VerifiedTriggerEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.times[ev.Target.Name]++
	if ctx.Err() != nil {
		h.ended++
	}
}

func (h *heard) of(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.times[name]
}

// watched is a pipeline whose trigger tells of each file added to a folder.
func (r *rig) watched(name string) (*runs.Schedule, string) {
	r.t.Helper()
	dir := filepath.Join(filepath.Dir(r.state), "events-"+name)
	require.NoError(r.t, os.Mkdir(dir, 0o700))
	s, err := r.schedules.CreateSchedule(r.ctx, name, "faketools", map[string]any{"state_file": r.state, "events_dir": dir}, "0 3 * * *", true, false, false, nil)
	require.NoError(r.t, err)
	return s, dir
}

func (r *rig) watch(runner *Runner, s *runs.Schedule, on bool) {
	r.t.Helper()
	triggers := map[string]pipelinetools.Trigger{}
	if on {
		triggers["file_added"] = pipelinetools.Trigger{}
	}
	_, err := runner.Tools().Set(r.ctx, s.ID, nil, triggers, nil)
	require.NoError(r.t, err)
	runner.sup.poke()
}

func (r *rig) happens(dir, name string) {
	r.t.Helper()
	require.NoError(r.t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
}

func (r *rig) hears(h *heard, name string) {
	r.t.Helper()
	require.Eventually(r.t, func() bool { return h.of(name) > 0 }, 60*time.Second, 10*time.Millisecond, name)
}

func TestOneSubscriptionFollowsTheRunnerForTheServersLife(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner := r.server("one", time.Millisecond)
	h, other := &heard{times: map[string]int{}}, &heard{times: map[string]int{}}
	// Before anything is switched on, so before there is a hub.
	require.Nil(t, runner.Hub())
	runner.SubscribeTriggers(nil, h.add)
	unsubscribe := runner.SubscribeTriggers(nil, other.add)

	s, dir := r.watched("p")
	r.happens(dir, "waiting-for-it")
	r.watch(runner, s, true)
	first := r.healthy(runner)
	r.hears(h, "waiting-for-it")
	r.hears(other, "waiting-for-it")
	unsubscribe()
	unsubscribe()

	require.NoError(t, syscall.Kill(first, syscall.SIGKILL))
	r.replaced(runner, first)
	r.happens(dir, "after-a-restart")
	r.hears(h, "after-a-restart")

	hub := runner.Hub()
	r.watch(runner, s, false)
	require.Eventually(t, func() bool { return runner.Hub() == nil }, 40*time.Second, 20*time.Millisecond)
	r.watch(runner, s, true)
	r.healthy(runner)
	require.NotSame(t, hub, runner.Hub())
	r.happens(dir, "after-off-and-on")
	r.hears(h, "after-off-and-on")

	runner.Stop()
	runner.SubscribeTriggers(nil, h.add)()
	for _, name := range []string{"waiting-for-it", "after-a-restart", "after-off-and-on"} {
		assert.Equal(t, 1, h.of(name), name)
	}
	assert.Len(t, other.times, 1, "it had unsubscribed")
	assert.Zero(t, h.ended)
}

func TestTriggersFollowTheRunnerToAnotherReplica(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s, dir := r.watched("p")
	one := r.server("one", 100*time.Millisecond)
	atOne, atTwo := &heard{times: map[string]int{}}, &heard{times: map[string]int{}}
	one.SubscribeTriggers(nil, atOne.add)
	r.watch(one, s, true)
	r.healthy(one)
	two := r.server("two", 100*time.Millisecond)
	two.SubscribeTriggers(nil, atTwo.add)
	r.happens(dir, "at-one")
	r.hears(atOne, "at-one")

	one.Stop()
	two.sup.poke()
	r.healthy(two)
	r.happens(dir, "at-two")
	r.hears(atTwo, "at-two")
	assert.Equal(t, []int{1, 0, 0, 1}, []int{atOne.of("at-one"), atOne.of("at-two"), atTwo.of("at-one"), atTwo.of("at-two")})
}

// A hub shared with runners outside Marmot carries the local runner's events too.
func TestASharedHubDeliversEachEventOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	runner := r.server("one", time.Millisecond)
	open := runner.opts.Open
	runner.Stop()
	serving, err := open(r.ctx)
	require.NoError(t, err)
	t.Cleanup(serving.Hub.Stop)
	runner = r.serverOpening("two", time.Millisecond, func(context.Context) (*Serving, error) {
		shared := *serving
		shared.Close = func() {}
		return &shared, nil
	})
	h := &heard{times: map[string]int{}}
	runner.SubscribeTriggers(serving.Hub, h.add)
	s, dir := r.watched("p")
	for i := range 2 {
		r.watch(runner, s, true)
		r.healthy(runner)
		name := fmt.Sprint("time-", i)
		r.happens(dir, name)
		r.hears(h, name)
		assert.Equal(t, 1, h.of(name))
		r.watch(runner, s, false)
		require.Eventually(t, func() bool { return runner.Hub() == nil }, 40*time.Second, 20*time.Millisecond)
	}
}
