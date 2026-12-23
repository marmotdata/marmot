package proxmox

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// look moves the clock by half a minute and looks once.
func (s *stage) look() int {
	s.now = s.now.Add(30 * time.Second)
	return len(s.w.look(s.sc, s.now))
}

// Someone stops a guest and starts it again, and it dies while it boots. Nobody asked for that.
func TestAttackCrashSoonAfterARestartByHand(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve1", "qmstop", "101", "OK")
	s.set(101, "stopped")
	assert.Zero(t, s.look())
	s.ended("pve1", "qmstart", "101", "OK")
	s.set(101, "running")
	assert.Zero(t, s.look())
	s.set(101, "stopped")
	assert.Equal(t, []string{"101 stopped"}, s.pass(30))
}

// A guest hangs, someone gives up on the shutdown, stops it hard and starts it. Ten minutes later it crashes.
func TestAttackCrashAfterAFailedShutdownAndAStart(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve1", "qmshutdown", "101", "VM quit/powerdown failed - got timeout")
	assert.Zero(t, s.look())
	s.ended("pve1", "qmstop", "101", "OK")
	s.set(101, "stopped")
	assert.Zero(t, s.look())
	s.ended("pve1", "qmstart", "101", "OK")
	s.set(101, "running")
	assert.Empty(t, s.pass(10))
	s.set(101, "stopped")
	assert.Equal(t, []string{"101 stopped"}, s.pass(30))
}

// A node too busy to list its tasks now and then must not hide a guest that stays down for hours.
func TestAttackNodeThatFailsNowAndThen(t *testing.T) {
	s := newStage(t, nil)
	assert.Zero(t, s.look())
	s.set(101, "stopped")
	told := 0
	for i := range 240 {
		if list := s.sc.tasks["pve1"]; i%9 == 8 {
			delete(s.sc.tasks, "pve1")
			told += s.look()
			s.sc.tasks["pve1"] = list
			continue
		}
		told += s.look()
	}
	assert.Equal(t, 1, told, "down for two hours, seen down at eight looks of nine")
}

// The guest restarted within one look is up, and a requested stop seen late is still requested.
func TestAttackOrderOfWhatIsSeen(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve1", "qmshutdown", "101", "OK")
	assert.Zero(t, s.look(), "the list still says running")
	s.now = s.now.Add(2 * time.Minute)
	s.set(101, "stopped")
	assert.Empty(t, s.pass(30), "a look that took long")

	s = newStage(t, nil)
	s.ended("pve1", "qmstop", "101", "OK")
	s.ended("pve1", "qmstart", "101", "OK")
	assert.Empty(t, s.pass(30))
}

// A guest that moves while its tasks are on the node it left.
func TestAttackMigratedThenDown(t *testing.T) {
	s := newStage(t, nil)
	s.began("pve1", "qmigrate", "101")
	s.set(101, "stopped")
	assert.Empty(t, s.pass(20))
	s.sc.tasks["pve1"][len(s.sc.tasks["pve1"])-1].End = 9
	s.sc.tasks["pve1"][len(s.sc.tasks["pve1"])-1].Status = "OK"
	s.sc.resources[0].Node = "pve2"
	assert.Empty(t, s.pass(4))
	s.set(101, "running")
	assert.Empty(t, s.pass(10))
	s.ended("pve2", "qmshutdown", "101", "OK")
	s.set(101, "stopped")
	assert.Empty(t, s.pass(30))
}

// An event that breaks a rule of the SDK ends the watch, so no name may.
func TestAttackOddNamesInFacts(t *testing.T) {
	for _, name := range []string{"", "a\nb\x00c", "\u2028\u202eevil", string([]byte{0xff, 0xfe}), "é" + string(make([]rune, 400)), "ключ-" + string(rune(0x85))} {
		s := newStage(t, nil)
		s.sc.resources[0].Name = name
		s.set(101, "stopped")
		s.ended("pve1", "vzdump", "101", "job errors")
		assert.Len(t, s.pass(10), 2)
	}
}

// What is remembered stays bounded over months.
func TestAttackMemoryOfAWatch(t *testing.T) {
	s := newStage(t, nil)
	for i := range 5000 {
		s.sc.tasks["pve1"] = nil
		s.tasks = i * 10
		s.ended("pve1", "qmstop", "102", "OK")
		s.look()
	}
	assert.LessOrEqual(t, len(s.w.done["pve1"]), 1)
	assert.LessOrEqual(t, len(s.w.asked)+len(s.w.held)+len(s.w.askedInVain), 4)
}
