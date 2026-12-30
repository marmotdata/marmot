package proxmox

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A guest that is down is started and shut down by hand between two looks. It ran, and somebody asked for its end.
func TestAttackStartedAndStoppedBetweenTwoLooks(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve2", "qmstart", "103", "OK")
	s.ended("pve2", "qmshutdown", "103", "OK")
	assert.Empty(t, s.pass(30))

	// The same with the end only in the next look, while the list still lags behind.
	s = newStage(t, nil)
	s.ended("pve2", "qmstart", "103", "OK")
	assert.Zero(t, s.look())
	s.ended("pve2", "qmstop", "103", "OK")
	assert.Empty(t, s.pass(30))
}

// A stopall that was running before the start excuses nothing after it, and one that begins later does.
func TestAttackStopallAfterAStart(t *testing.T) {
	s := newStage(t, nil)
	s.ended("pve1", "qmstart", "101", "OK")
	assert.Zero(t, s.look())
	s.began("pve1", "stopall", "")
	assert.Zero(t, s.look())
	s.set(101, "stopped")
	assert.Empty(t, s.pass(30))
}

// Every call after the shutdown can fail in its own way. None may look stale, refused or as if nothing was done, and each says what became of the container.
func TestAttackEveryEndOfARestart(t *testing.T) {
	for name, tc := range map[string]struct {
		fail int
		exit string
		code codes.Code
	}{
		"not allowed":     {fail: 403, code: codes.Aborted},
		"locked or up":    {fail: 500, code: codes.Unknown},
		"node goes away":  {fail: 595, code: codes.Unknown},
		"answer is lost":  {fail: 599, code: codes.Unknown},
		"task that fails": {exit: "startup for container '102' failed", code: codes.Aborted},
	} {
		f := changeable(t)
		plan, err := planOf(t, f, toolRestart, "102")
		require.NoError(t, err, name)
		if tc.fail != 0 {
			f.fail[ctAt+"/status/start"] = tc.fail
		}
		f.afterPost = func(call string, state obj) {
			state["status"] = "stopped"
			if call == "start" {
				f.exit = tc.exit
			}
		}
		_, err = run(t, f, toolRestart, "102", plan.Precondition)
		require.ErrorContains(t, err, "was shut down for the restart", name)
		assert.Equal(t, tc.code, status.Code(err), "%s: %v", name, err)
	}
}

// The first call's answer is lost. The container may go down and nobody starts it, which has to be said.
func TestAttackRestartWhoseShutdownIsLost(t *testing.T) {
	f := changeable(t)
	plan, err := planOf(t, f, toolRestart, "102")
	require.NoError(t, err)
	f.fail[ctAt+"/status/shutdown"] = 599
	_, err = run(t, f, toolRestart, "102", plan.Precondition)
	require.Error(t, err)
	assert.Contains(t, []codes.Code{codes.Unknown, codes.Unavailable}, status.Code(err))
	assert.Contains(t, err.Error(), "stays down", "%v", err)
}

// The README says to hide a guest with NoAccess. If that is Marmot's, its number is right and must not be called wrong.
func TestAttackMarmotsGuestIsHidden(t *testing.T) {
	marmotAt(t, machine{})
	f := changeable(t)
	_, err := planOf(t, f, toolStop, "103", obj{"tools": obj{"token": toolsToken, "marmot_guest": "555"}})
	if err != nil {
		assert.NotContains(t, err.Error(), "Proxmox has none with that number")
	}
}
