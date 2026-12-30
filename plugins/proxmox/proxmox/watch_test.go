package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stage is a small cluster under a watch whose clock the test moves.
type stage struct {
	t     *testing.T
	w     *watch
	now   time.Time
	sc    *scene
	tasks int
}

func newStage(t *testing.T, params map[string]any) *stage {
	guest := func(id number, name, node, status string) resource {
		return resource{Type: kindVM, VMID: id, Name: name, Node: node, Status: status}
	}
	s := &stage{t: t, w: newWatch(params), now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), sc: &scene{
		cluster: &cluster{nodes: []string{"pve1", "pve2"}, online: map[string]bool{"pve1": true, "pve2": true}, resources: []resource{guest(101, "docker", "pve1", "running"), guest(102, "dns", "pve1", "running"), guest(103, "old", "pve2", "stopped"), guest(104, "web", "pve2", "running")}},
		tasks:   map[string][]task{"pve1": {}, "pve2": {}},
	}}
	s.ended("pve1", "vzdump", "101", "job errors")
	assert.Empty(t, s.w.look(s.sc, s.now), "what was before is no news")
	return s
}

func (s *stage) set(id int, status string) { s.sc.resources[id-101].Status = status }

func (s *stage) began(node, kind, id string) *task {
	s.tasks++
	s.sc.tasks[node] = append(s.sc.tasks[node], task{UPID: fmt.Sprint("UPID:", s.tasks), Type: kind, ID: id, Start: number(s.tasks)})
	return &s.sc.tasks[node][len(s.sc.tasks[node])-1]
}

func (s *stage) ended(node, kind, id, status string) {
	t := s.began(node, kind, id)
	t.End, t.Status = 2, status
}

// pass moves the clock in steps of half a minute and returns what was told.
func (s *stage) pass(minutes int) []string {
	var told []string
	for range 2 * minutes {
		s.now = s.now.Add(30 * time.Second)
		for _, ev := range s.w.look(s.sc, s.now) {
			ev.Trigger = triggerTrouble
			_, err := pluginsdk.CheckTriggerEvent((&Source{}).Triggers()[0], ev)
			require.NoError(s.t, err)
			told = append(told, ev.Target.Name+" "+ev.Facts["condition"].(string))
		}
	}
	return told
}

func TestTriggersManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateTriggers((&Source{}).Triggers()))
}

func TestStoppedByItself(t *testing.T) {
	s := newStage(t, nil)
	assert.Empty(t, s.pass(10), "one that was down before is no news")
	s.set(101, "stopped")
	assert.Empty(t, s.pass(5), "not at once")
	assert.Equal(t, []string{"101 stopped"}, s.pass(30), "once")
	s.set(101, "running")
	assert.Empty(t, s.pass(1))
	s.set(101, "stopped")
	assert.Equal(t, []string{"101 stopped"}, s.pass(10), "again after it has run")
}

func TestStoppedByRequest(t *testing.T) {
	for _, kind := range stopTasks {
		s := newStage(t, nil)
		id := "101"
		if kind == "stopall" || kind == "suspendall" {
			id = ""
		}
		s.ended("pve1", kind, id, "OK")
		s.set(101, "stopped")
		assert.Empty(t, s.pass(30), kind)
	}

	// Asked for, and down only while the request still runs.
	s := newStage(t, nil)
	s.began("pve1", "qmshutdown", "101")
	assert.Empty(t, s.pass(2))
	s.set(101, "stopped")
	assert.Empty(t, s.pass(30))

	// Proxmox gave up on it, and the guest did it after all.
	s = newStage(t, nil)
	s.ended("pve1", "qmshutdown", "101", "got timeout")
	assert.Empty(t, s.pass(8))
	s.set(101, "stopped")
	assert.Empty(t, s.pass(30))

	// One that was stopped and started again, and then fails, is news.
	s = newStage(t, nil)
	s.ended("pve1", "qmstop", "101", "OK")
	s.set(101, "stopped")
	assert.Empty(t, s.pass(2))
	s.set(101, "running")
	assert.Empty(t, s.pass(3))
	s.set(101, "stopped")
	assert.Equal(t, []string{"101 stopped"}, s.pass(10))

	// So is one stopped and started again between two looks.
	s = newStage(t, nil)
	s.ended("pve1", "stopall", "", "OK")
	s.ended("pve1", "qmstart", "101", "OK")
	s.set(101, "stopped")
	assert.Equal(t, []string{"101 stopped"}, s.pass(10))

	// A start that failed excuses nothing and ends nothing.
	s = newStage(t, nil)
	s.ended("pve1", "qmstop", "101", "OK")
	s.ended("pve1", "qmstart", "101", "start failed")
	s.set(101, "stopped")
	assert.Empty(t, s.pass(30))

	// A request for another guest excuses nobody.
	s = newStage(t, nil)
	s.ended("pve1", "qmstop", "102", "OK")
	s.ended("pve2", "stopall", "", "OK")
	s.set(101, "stopped")
	assert.Equal(t, []string{"101 stopped"}, s.pass(10))
}

// A backup or restart takes a guest down for a while. Only when that is over and it stays down is it news.
func TestDownForATask(t *testing.T) {
	for _, tc := range [][2]string{{"vzdump", "101"}, {"vzdump", ""}, {"qmreboot", "101"}} {
		s := newStage(t, nil)
		running := s.began("pve1", tc[0], tc[1])
		s.set(101, "stopped")
		assert.Empty(t, s.pass(60), tc)
		running.End, running.Status = 9, "OK"
		assert.Empty(t, s.pass(4), "a full wait once it is over")
		assert.Equal(t, []string{"101 stopped"}, s.pass(5), tc)
	}
}

func TestNodeOrProxmoxAway(t *testing.T) {
	// The node loses power, and one guest doesn't start again with it.
	s := newStage(t, nil)
	delete(s.sc.tasks, "pve1")
	s.sc.online["pve1"] = false
	s.set(101, "unknown")
	s.set(102, "unknown")
	assert.Empty(t, s.pass(10))
	s.sc.tasks["pve1"] = nil
	s.sc.online["pve1"] = true
	s.set(101, "stopped")
	s.set(102, "running")
	assert.Empty(t, s.pass(30), "nobody saw how it went down")
	s.set(102, "stopped")
	assert.Equal(t, []string{"102 stopped"}, s.pass(10))

	// One that was already in trouble gets a full wait after a gap.
	s = newStage(t, nil)
	s.set(101, "stopped")
	assert.Empty(t, s.pass(4))
	s.w.lost()
	s.now = s.now.Add(time.Hour)
	assert.Empty(t, s.pass(5))
	assert.Equal(t, []string{"101 stopped"}, s.pass(2))
}

func TestFailedBackups(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve1", "vzdump", "102", "OK")
	s.ended("pve1", "vzdump", "", "WARNINGS: 1")
	assert.Empty(t, s.pass(1))
	s.ended("pve1", "vzdump", "102", "no space left "+canary)
	s.ended("pve2", "vzdump", "", "job errors")
	assert.Equal(t, []string{"102 backup_failed", "pve2 backup_failed"}, s.pass(10), "at once and once")

	// A long one that began before the watch.
	s = newStage(t, nil)
	running := s.began("pve1", "vzdump", "102")
	assert.Empty(t, s.pass(1))
	running.End, running.Status = 9, "job errors"
	assert.Equal(t, []string{"102 backup_failed"}, s.pass(1))

	// Tasks of a node that was away at the start are no news either.
	s = newStage(t, nil)
	delete(s.w.done, "pve2")
	s.ended("pve2", "vzdump", "", "job errors")
	assert.Empty(t, s.pass(2))
}

func TestWatchLimits(t *testing.T) {
	trouble := func(params map[string]any) []string {
		s := newStage(t, params)
		s.set(101, "stopped")
		s.set(104, "stopped")
		s.ended("pve1", "vzdump", "102", "job errors")
		s.ended("pve1", "vzdump", "", "job errors")
		return s.pass(10)
	}
	assert.Equal(t, []string{"102 backup_failed", "pve1 backup_failed", "101 stopped", "104 stopped"}, trouble(nil))
	assert.Equal(t, []string{"102 backup_failed", "104 stopped"}, trouble(map[string]any{"guests": []string{"102", " WEB "}}))
	assert.Equal(t, []string{"101 stopped", "104 stopped"}, trouble(map[string]any{"conditions": []string{conditionStopped}}))
	assert.Equal(t, []string{"102 backup_failed", "pve1 backup_failed"}, trouble(map[string]any{"for_minutes": int64(20)}))
}

func TestWatchReadsProxmox(t *testing.T) {
	old := lookEvery
	lookEvery = 5 * time.Millisecond
	t.Cleanup(func() { lookEvery = old })
	f := busy(t)
	for _, node := range []string{"pve1", "pve2"} {
		for i, one := range f.data["/nodes/"+node+"/tasks"].([]obj) {
			one["upid"] = fmt.Sprint(canary, i)
		}
	}
	looks := 0
	f.before = func(path string) {
		if path != "/nodes/pve1/tasks" {
			return
		}
		if looks++; looks == 3 {
			// Everything fails for a moment, which must not end the watch.
			f.fail["/cluster/status"] = 500
			go func() {
				time.Sleep(20 * time.Millisecond)
				f.mu.Lock()
				defer f.mu.Unlock()
				delete(f.fail, "/cluster/status")
				f.data["/nodes/pve1/tasks"] = append(f.data["/nodes/pve1/tasks"].([]obj), obj{"upid": "new", "type": "vzdump", "id": "101", "starttime": 5, "endtime": 6, "status": "no space left " + canary})
			}()
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got []pluginsdk.TriggerEvent
	err := (&Source{}).Watch(ctx, f.config(), triggerTrouble, nil, func(ev pluginsdk.TriggerEvent) error {
		got = append(got, ev)
		cancel()
		return nil
	})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, map[string]any{"condition": conditionBackup, "guest": "docker", "vmid": int64(101), "kind": typeVM, "node": "pve1", "problem": "a disk or storage is full"}, got[0].Facts)
	data, err := json.Marshal(got)
	require.NoError(t, err)
	assert.NotContains(t, string(data), canary)

	f.fail["/cluster/status"] = 401
	assert.ErrorContains(t, (&Source{}).Watch(t.Context(), f.config(), triggerTrouble, nil, nil), "doesn't accept the token")
}
