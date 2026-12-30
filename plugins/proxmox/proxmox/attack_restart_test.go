package proxmox

import (
	"context"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const ctAt = "/nodes/pve1/lxc/102"

// Marmot stops, or gives up, while the container shuts down. Proxmox goes on with the shutdown, so without the second call the restart leaves it down.
func TestAttackRestartGivenUpDuringTheShutdown(t *testing.T) {
	f := changeable(t)
	plan, err := planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.afterPost = func(call string, state obj) {
		if call == "start" {
			state["status"] = "running"
			return
		}
		state["status"] = "stopped"
		time.AfterFunc(50*time.Millisecond, cancel)
	}
	f.before = func(path string) {
		if strings.Contains(path, "/tasks/UPID") && len(f.posts) == 1 {
			time.Sleep(200 * time.Millisecond)
		}
	}
	_, err = (&Source{}).ExecuteTool(ctx, f.config(obj{"tools": obj{"token": toolsToken}}), pluginsdk.ToolRequest{
		Tool: toolRestart, Params: obj{"name": "102"}, Precondition: plan.Precondition, Identity: "user:me@example.com", Origin: "task_run:1",
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(t, []string{ctAt + "/status/shutdown", ctAt + "/status/start"}, f.posts, "it ended with: %v", err)
}

// Someone else starts the container between the two calls. Proxmox refuses the second with "already running", and the container is up.
func TestAttackStartedByAnotherBetweenTheCalls(t *testing.T) {
	f := changeable(t)
	plan, err := planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	f.fail[ctAt+"/status/start"] = 500
	f.afterPost = func(_ string, state obj) { state["status"], state["uptime"] = "running", 0 }
	res, err := run(t, f, toolRestart, "102", plan.Precondition)
	if err != nil {
		assert.NotContains(t, err.Error(), "start it:", "it runs")
		return
	}
	assert.Contains(t, res.Summary, "runs")
}

// The answer to the start is late. Whether it started is not known, so it is neither told nor coded as a start that failed.
func TestAttackStartWithoutAnAnswer(t *testing.T) {
	f := changeable(t)
	plan, err := planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	f.afterPost = func(call string, state obj) {
		if state["status"] = "stopped"; call == "start" {
			time.Sleep(toolTimeout + time.Second)
			state["status"] = "running"
		}
	}
	res, err := run(t, f, toolRestart, "102", plan.Precondition)
	if err == nil {
		// The late start is seen to have worked.
		assert.Contains(t, res.Summary, "runs")
		return
	}
	assert.NotEqual(t, codes.Aborted, status.Code(err), "%v", err)
	assert.NotContains(t, err.Error(), "did not work")
	assert.Contains(t, err.Error(), "shut down")
}

// When the shutdown fails, nothing is started.
func TestAttackNoStartAfterAFailedShutdown(t *testing.T) {
	f := changeable(t)
	f.exit = "container did not stop"
	f.afterPost = func(string, obj) {}
	plan, err := planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	_, err = run(t, f, toolRestart, "102", plan.Precondition)
	require.ErrorContains(t, err, "stays down until someone starts it")
	assert.Equal(t, codes.Aborted, status.Code(err))
	assert.Len(t, f.posts, 1)
}

// QEMU refused the request at once, which Proxmox writes without "got timeout".
func TestAttackPowerdownRefusedAtOnce(t *testing.T) {
	f := changeable(t)
	f.exit = "VM quit/powerdown failed"
	f.afterPost = func(string, obj) {}
	plan, err := planOf(t, f, toolStop, "101")
	require.NoError(t, err)
	_, err = run(t, f, toolStop, "101", plan.Precondition)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "within about a minute")
}

// Stop all works through a node for a while. One guest is started again meanwhile, and crashes as it ends.
func TestAttackStartDuringAStopall(t *testing.T) {
	s := newStage(t, nil)
	s.began("pve1", "stopall", "")
	s.set(101, "stopped")
	assert.Zero(t, s.look())
	s.ended("pve1", "qmstart", "101", "OK")
	s.set(101, "running")
	assert.Zero(t, s.look())
	for i := range s.sc.tasks["pve1"] {
		if one := &s.sc.tasks["pve1"][i]; one.Type == "stopall" {
			one.End, one.Status = 9, "OK"
		}
	}
	assert.Zero(t, s.look())
	s.set(101, "stopped")
	assert.Equal(t, []string{"101 stopped"}, s.pass(30))
}

// A guest that was stopped by hand is started, and dies before the next look sees it run.
func TestAttackStartThatDiesBetweenTwoLooks(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve1", "qmstop", "101", "OK")
	s.set(101, "stopped")
	assert.Empty(t, s.pass(10))
	s.ended("pve1", "qmstart", "101", "OK")
	assert.Equal(t, []string{"101 stopped"}, s.pass(30))
}

// Two tasks of the same second, listed newest first as Proxmox does.
func TestAttackTasksOfTheSameSecond(t *testing.T) {
	for name, tc := range map[string]struct {
		older, newer string
		told         int
	}{"stopped, then started": {"qmstop", "qmstart", 1}, "started, then stopped": {"qmstart", "qmstop", 0}} {
		s := newStage(t, nil)
		s.ended("pve1", tc.newer, "101", "OK")
		s.ended("pve1", tc.older, "101", "OK")
		list := s.sc.tasks["pve1"]
		list[len(list)-1].Start, list[len(list)-2].Start = 50, 50
		s.set(101, "stopped")
		assert.Len(t, s.pass(10), tc.told, name)
	}
}

// A start still running when the stop before it is excused is no end of the excuse, and no alarm while it works.
func TestAttackStartStillRunning(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve1", "qmstop", "101", "OK")
	s.began("pve1", "qmstart", "101")
	s.set(101, "stopped")
	assert.Empty(t, s.pass(20))
}

// To back up a machine that is down, Proxmox starts it paused and the list says prelaunch. That is no run.
func TestAttackBackupOfAStoppedMachine(t *testing.T) {
	s := newStage(t, nil)
	s.began("pve2", "vzdump", "103")
	s.set(103, "prelaunch")
	assert.Empty(t, s.pass(3))
	list := s.sc.tasks["pve2"]
	list[len(list)-1].End, list[len(list)-1].Status = 9, "OK"
	s.set(103, "stopped")
	assert.Empty(t, s.pass(30))
}
