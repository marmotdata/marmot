package pluginserve

import (
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/yamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// killed ends hub as SIGKILL would: what it held is gone and its session's row stays, as fresh as it was.
func (h *harness) killed(hub *Hub, on *toolServer) {
	h.t.Helper()
	h.killedAt(hub, on, hub.cfg.ReplicaAddress)
}

// killedAt is killed with the address its session's row names.
func (h *harness) killedAt(hub *Hub, on *toolServer, address string) {
	h.t.Helper()
	s := h.sessionFor(hub, on.principal, on.source)
	on.stop()
	<-on.stopped
	hub.Stop()
	// It waits when the session is being closed already. The row is under an id of its own, since the hub may still delete its own as it winds down.
	hub.closeSession(s)
	require.NoError(h.t, h.store.upsertSession(h.ctx, s.enrolment.ID, uuid.NewString(), address))
}

func (h *harness) sessionRows(address string) (n int) {
	h.t.Helper()
	require.NoError(h.t, h.pool.QueryRow(h.ctx, `SELECT count(*) FROM plugin_serve_sessions WHERE replica_address = $1`, address).Scan(&n))
	return n
}

func connectedTo(t *testing.T, h *harness, hub *Hub, source string) bool {
	t.Helper()
	served, connected, err := hub.ServedTools(h.ctx, source)
	require.NoError(t, err)
	require.NotEmpty(t, served.Manifest, "what it served stays known")
	return connected
}

func TestAKilledServersSessionIsNotTakenForALiveOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dead, asking := h.startHub(), h.startHub()
	on := h.serveTools(dead, true, scalePolicy)
	require.True(t, connectedTo(t, h, asking, on.source), "control: it is while the server runs")
	h.killed(dead, on)

	assert.False(t, connectedTo(t, h, asking, on.source))
}

func TestAServerThatComesBackDropsTheSessionsItHadAtItsAddress(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dead, asking := h.startHub(), h.startHub()
	on, elsewhere := h.serveTools(dead, true, scalePolicy), h.serveTools(asking, true, scalePolicy)
	h.killed(dead, on)
	address := dead.cfg.ReplicaAddress
	require.Equal(t, 1, h.sessionRows(address))

	back := NewHub(h.keyring, h.store, h.owners, h.checker, HubConfig{ListenAddress: address, ReplicaAddress: address})
	require.NoError(t, back.Start())
	t.Cleanup(back.Stop)
	assert.Zero(t, h.sessionRows(address))
	assert.True(t, connectedTo(t, h, asking, elsewhere.source), "nobody else's are touched")
	assert.False(t, connectedTo(t, h, asking, on.source))
}

// A call can be on its way to a server that was replaced at the same address. The one there now says it has nothing, so the caller knows that nothing ran and asks the next.
func TestAForwardToAReplicaThatWasReplacedIsKnownNotToHaveRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dead, now, asking := h.startHub(), h.startHub(), h.startHub()
	on := h.serveTools(dead, true, scalePolicy)
	call := on.approvedScale(t, asking)
	h.killedAt(dead, on, now.cfg.ReplicaAddress)

	_, receipt, err := asking.ExecuteTool(h.ctx, call)
	assert.Nil(t, receipt)
	require.ErrorIs(t, err, ErrNotConnected)
	require.ErrorIs(t, h.planWorks(asking, on.source), ErrNotConnected)
}

// A server with no address for the others leaves a session nobody can be sent to, whether another server asks or the same one after it was started again.
func TestASessionWithoutAnAddressCountsOnlyWhereItIsHeld(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dead, asking := h.startHub(), h.startHub()
	dead.cfg.ReplicaAddress, asking.cfg.ReplicaAddress = "", ""
	on := h.serveTools(dead, true, scalePolicy)
	assert.True(t, connectedTo(t, h, dead, on.source))
	h.killed(dead, on)
	assert.False(t, connectedTo(t, h, asking, on.source))
}

// A runner whose machine went away closes nothing, so its connection looks open until its keepalive fails.
func TestASessionHeldHereCountsOnlyWhileItsRunnerAnswers(t *testing.T) {
	near, far := net.Pipe()
	t.Cleanup(func() { _, _ = near.Close(), far.Close() })
	mux, err := yamux.Client(near, serveMuxConfig())
	require.NoError(t, err)
	t.Cleanup(func() { _ = mux.Close() })
	s := &session{mux: mux}
	began := time.Now()
	assert.False(t, s.answers(t.Context(), 200*time.Millisecond))
	assert.Less(t, time.Since(began), 2*time.Second)

	runner, err := yamux.Server(far, serveMuxConfig())
	require.NoError(t, err)
	t.Cleanup(func() { _ = runner.Close() })
	assert.True(t, s.answers(t.Context(), 5*time.Second))
}

// A server's first sweep, fifteen seconds after it started, closes no connection to another server while the keys are the same, since a call on its way over one would be cut off.
func TestASweepKeepsTheConnectionsToOtherServers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	holding, asking := h.startHub(), h.startHub()
	on := h.serveTools(holding, true, scalePolicy)
	require.True(t, connectedTo(t, h, asking, on.source))
	conn, err := asking.peerConn(holding.cfg.ReplicaAddress)
	require.NoError(t, err)
	asking.sweep()
	again, err := asking.peerConn(holding.cfg.ReplicaAddress)
	require.NoError(t, err)
	assert.Same(t, conn, again)

	require.NoError(t, h.keyring.Rotate(h.ctx, KeyConfig{}, false))
	asking.sweep()
	again, err = asking.peerConn(holding.cfg.ReplicaAddress)
	require.NoError(t, err)
	assert.NotSame(t, conn, again, "control: other keys do have it dial again")
}
