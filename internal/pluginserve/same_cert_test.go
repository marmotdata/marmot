package pluginserve

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	gproto "google.golang.org/protobuf/proto"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// twin is a serving process's end of one of several connections made with the same certificate. Its trigger stream stays open, and send puts an event on it.
type twin struct {
	pb.UnimplementedPluginServer
	source string
	signer receiptSigner
	mux    *yamux.Session
	events chan string
	// opened says that Marmot has opened the trigger stream.
	opened atomic.Bool
}

func (w *twin) WatchTriggers(signed *pb.SignedQuery, out grpc.ServerStreamingServer[pb.SignedTriggerEvent]) error {
	var q pb.Query
	if err := gproto.Unmarshal(signed.Query, &q); err != nil {
		return err
	}
	w.opened.Store(true)
	for sequence := uint64(1); ; sequence++ {
		select {
		case <-out.Context().Done():
			return nil
		case pod := <-w.events:
			ev, _, err := (&pluginService{signer: w.signer}).signTriggerEvent(&q, pendingEvent{source: w.source, digest: pluginsdk.TriggersDigest([]pluginsdk.TriggerSpec{testTriggerSpec()}), ev: crashEvent(pod)}, sequence)
			if err != nil {
				return err
			}
			if err := out.Send(ev); err != nil {
				return err
			}
		}
	}
}

func dialTwin(t *testing.T, hub *Hub, cfg *tls.Config, source string) *twin {
	t.Helper()
	conn, err := tls.Dial("tcp", hub.Addr().String(), cfg)
	require.NoError(t, err)
	mux, err := yamux.Server(conn, serveMuxConfig())
	require.NoError(t, err)
	cert := cfg.Certificates[0]
	w := &twin{source: source, signer: receiptSigner{key: cert.PrivateKey.(*ecdsa.PrivateKey), leaf: cert.Certificate[0]}, mux: mux, events: make(chan string, 4)}
	state := conn.ConnectionState()
	server := grpc.NewServer(grpc.Creds(establishedTLS{state: &state}))
	pb.RegisterPluginServer(server, w)
	go func() { _ = server.Serve(newMuxListener(mux)) }()
	t.Cleanup(func() { server.Stop(); _ = mux.Close() })
	return w
}

// A certificate may have one connection to a server, however many are made with it and however close together. Marmot looks after that one alone, so another that stayed open would keep the right to serve after it was taken away.
func TestOneCertificateKeepsOneConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	received := make(chan string, 16)
	defer hub.SubscribeTriggers(func(_ context.Context, ev VerifiedTriggerEvent) { received <- ev.Facts["pod"].(string) })()

	// The enrolment with a trigger is made like that of a real process, which has done its part then
	a := &toolServer{source: newSourceName(), principal: servePrincipal(), runner: newFakePluginTools()}
	watcher := newFakeWatcher()
	audit, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.log"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = audit.Close() })
	policy := loadApprovalsPolicy(t, strings.ReplaceAll(triggerPolicy, "SOURCE", a.source))
	stop, stopped := h.serveWith(h.enroller(hub), hub, a.principal, sessionCredential, a.source, &fakeQuerier{}, func(o *ServeOptions) {
		o.AllowTools, o.PluginTools, o.Watcher, o.Policy, o.AuditLog = true, a.runner, watcher, policy, audit
	})
	<-watcher.started
	real := h.sessionFor(hub, a.principal, a.source).enrolment.ID
	stop()
	<-stopped
	rows := func() (n int) {
		require.NoError(t, h.pool.QueryRow(h.ctx, `SELECT count(*) FROM plugin_serve_sessions`).Scan(&n))
		return n
	}
	require.Eventually(t, func() bool { return h.sessionFor(hub, a.principal, a.source) == nil && rows() == 0 }, 5*time.Second, 20*time.Millisecond)
	cfg, res, _ := h.enrolledCert(hub, a.principal)
	_, err = h.pool.Exec(h.ctx, `UPDATE plugin_serve_enrolments SET (sources, served_tools) = (SELECT sources, served_tools FROM plugin_serve_enrolments WHERE id = $2) WHERE id = $1`, res.EnrolmentID, real)
	require.NoError(t, err)

	// Two arrive while neither can be recorded
	tx, err := h.pool.Begin(h.ctx)
	require.NoError(t, err)
	_, err = tx.Exec(h.ctx, `LOCK TABLE plugin_serve_sessions IN SHARE MODE`)
	require.NoError(t, err)
	twins := []*twin{dialTwin(t, hub, cfg, a.source), dialTwin(t, hub, cfg, a.source)}
	require.Eventually(t, func() bool {
		var waiting int
		err := tx.QueryRow(h.ctx, `SELECT count(*) FROM pg_locks WHERE NOT granted AND relation = 'plugin_serve_sessions'::regclass AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&waiting)
		return err == nil && waiting == 2
	}, 5*time.Second, 10*time.Millisecond, "both wait to be recorded")
	require.NoError(t, tx.Rollback(h.ctx))

	open := func() (n int) {
		for _, w := range twins {
			if !w.mux.IsClosed() {
				n++
			}
		}
		return n
	}
	// accepted sends an event on every connection and returns whose came through
	round := 0
	accepted := func() (from []string) {
		round++
		for i, w := range twins {
			w.events <- strconv.Itoa(i) + " in round " + strconv.Itoa(round)
		}
		for {
			select {
			case pod := <-received:
				from = append(from, pod)
			case <-time.After(time.Second):
				return from
			}
		}
	}
	settled := func(what string) {
		assert.Eventually(t, func() bool { return open() == 1 && rows() == 1 }, 3*time.Second, 20*time.Millisecond, what)
		require.Eventually(t, func() bool {
			for _, w := range twins {
				if !w.mux.IsClosed() && w.opened.Load() {
					return true
				}
			}
			return false
		}, 3*time.Second, 20*time.Millisecond, "Marmot listens to the one that is left")
		assert.Len(t, accepted(), 1, what)
	}
	settled("one of two that came at once is left, and recorded")

	// One that has been listened to is replaced by another
	twins = append(twins, dialTwin(t, hub, cfg, a.source))
	require.Eventually(t, twins[2].opened.Load, 5*time.Second, 10*time.Millisecond)
	settled("the last to come is left, and recorded")
	assert.False(t, twins[2].mux.IsClosed())

	h.checker.deny(a.principal.ID())
	hub.sweep()
	assert.Eventually(t, func() bool { return open() == 0 && rows() == 0 }, 3*time.Second, 20*time.Millisecond, "none keeps the right to serve once it is taken away")
	assert.Empty(t, accepted())
}
