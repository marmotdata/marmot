package pluginserve

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// stretch is a way to an address that can be frozen, so that everything sent is taken and nothing arrives, as with a machine that hangs.
type stretch struct {
	net.Listener
	frozen atomic.Bool
	mu     sync.Mutex
	conns  []net.Conn
}

func (h *harness) wayTo(address string) *stretch {
	h.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(h.t, err)
	w := &stretch{Listener: l}
	keep := func(c net.Conn) {
		w.mu.Lock()
		w.conns = append(w.conns, c)
		w.mu.Unlock()
	}
	pass := func(to, from net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := from.Read(buf)
			if !w.frozen.Load() && n > 0 {
				_, _ = to.Write(buf[:n])
			}
			if err != nil {
				if !w.frozen.Load() {
					_ = to.Close()
				}
				return
			}
		}
	}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			keep(in)
			if w.frozen.Load() {
				go func() { _, _ = io.Copy(io.Discard, in) }()
				continue
			}
			out, err := net.Dial("tcp", address)
			if err != nil {
				_ = in.Close()
				continue
			}
			keep(out)
			go pass(out, in)
			go pass(in, out)
		}
	}()
	h.t.Cleanup(func() {
		_ = l.Close()
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, c := range w.conns {
			_ = c.Close()
		}
	})
	return w
}

func (h *harness) sleepyHub() (*Hub, *stretch) {
	hub := h.startHub()
	way := h.wayTo(hub.Addr().String())
	hub.cfg.ReplicaAddress = way.Addr().String()
	return hub, way
}

// Many ask at once while the server that holds the session hangs. Everyone has an answer within the limit.
func TestAServerThatHangsBeforeItIsAskedDoesNotCount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	holding, way := h.sleepyHub()
	asking := h.startHub()
	on := h.serveTools(holding, true, scalePolicy)
	way.frozen.Store(true)
	began := time.Now()
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			_, connected, err := asking.ServedTools(h.ctx, on.source)
			assert.NoError(t, err)
			assert.False(t, connected)
		})
	}
	wg.Wait()
	assert.Less(t, time.Since(began), peerDialTimeout+2*time.Second)
}

// The connection to a server that hangs stays open, so that it was up says nothing.
func TestAServerThatHangsAfterItWasAskedDoesNotCount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	holding, way := h.sleepyHub()
	asking := h.startHub()
	on := h.serveTools(holding, true, scalePolicy)
	require.True(t, connectedTo(t, h, asking, on.source))
	way.frozen.Store(true)
	assert.False(t, connectedTo(t, h, asking, on.source))
}

// A runner that hangs is as gone for a server that would have to pass a call on as for the one that holds its connection.
func TestARunnerThatHangsCountsForNoServer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	holding, asking := h.startHub(), h.startHub()
	way := h.wayTo(holding.Addr().String())
	on := h.serveToolsFrom(NewEnroller(h.keyring, h.store, h.schedules, way.Addr().String(), ""), holding, scalePolicy, testToolManifest())
	require.True(t, connectedTo(t, h, holding, on.source))
	require.True(t, connectedTo(t, h, asking, on.source))
	way.frozen.Store(true)
	assert.False(t, connectedTo(t, h, holding, on.source), "for the one that holds it")
	assert.False(t, connectedTo(t, h, asking, on.source), "for another")
}

// Two servers may be given one address by mistake, or for a moment while one takes over from the other. The first still runs and holds its session, so the others go on finding it, at the latest after its next heartbeat.
func TestAServerThatStartsAtTheAddressOfALiveOneLeavesItsSessionFindable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first, asking := h.startHub(), h.startHub()
	on := h.serveTools(first, true, scalePolicy)
	plan := func() error {
		_, _, err := asking.PlanTool(h.ctx, on.call("scale", map[string]any{"namespace": "payments", "replicas": 3}))
		return err
	}
	require.NoError(t, plan())
	second := NewHub(h.keyring, h.store, h.owners, h.checker, HubConfig{ListenAddress: "127.0.0.1:0", ReplicaAddress: first.cfg.ReplicaAddress})
	require.NoError(t, second.Start())
	t.Cleanup(second.Stop)
	first.sweep()
	assert.True(t, connectedTo(t, h, asking, on.source))
	require.NoError(t, plan())
}

// While a connection is replaced by the next one the runner counts all along.
func TestARunnerCountsAllThroughARenewal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub, asking := h.startHub(), h.startHub()
	r := h.renewingServer(hub)
	r.quick.Store(true)
	for until, n := time.Now().Add(renewingLifetime+3*time.Second), 0; time.Now().Before(until); n++ {
		require.True(t, connectedTo(t, h, hub, r.source), "where it is held, asked %d times", n)
		require.True(t, connectedTo(t, h, asking, r.source), "from another, asked %d times", n)
	}
}

// wording is a runner that runs what it is sent and then words its answer as a refusal of Marmot's own.
type wording struct {
	pb.PluginClient
	says *status.Status
}

func (w wording) ExecuteTool(ctx context.Context, in *pb.SignedQuery, opts ...grpc.CallOption) (*pb.ToolResponse, error) {
	if _, err := w.PluginClient.ExecuteTool(ctx, in, opts...); err != nil {
		return nil, err
	}
	return nil, w.says.Err()
}

// Nothing a runner can say has a call that it ran sent to another runner of the same source.
func TestARunnerCannotHaveACallItRanSentToAnother(t *testing.T) {
	t.Parallel()
	for name, says := range map[string]*status.Status{
		"as a server that was replaced":     status.New(codes.PermissionDenied, errOtherReplica.Error()),
		"as a server that lost the session": status.New(codes.Unavailable, ErrNotConnected.Error()),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			one, two, asking := h.startHub(), h.startHub(), h.startHub()
			first := h.serveTools(one, true, scalePolicy)
			second := newFakePluginTools()
			h.serveWith(h.enroller(two), two, first.principal, sessionCredential, first.source, &fakeQuerier{}, func(o *ServeOptions) {
				audit, err := OpenAuditLog(t.TempDir() + "/audit.log")
				require.NoError(t, err)
				t.Cleanup(func() { _ = audit.Close() })
				o.AllowTools, o.PluginTools, o.AuditLog = true, second, audit
				o.Policy = &Policy{Approvals: &ApprovalsPolicy{Trust: ApprovalTrustMarmot}, Sources: map[string]SourcePolicy{first.source: {Tools: map[string]ToolPolicy{"scale": {}}}}}
				require.NoError(t, o.Policy.load())
			})
			call := first.call("scale", map[string]any{"namespace": "payments", "replicas": 3})
			call.Request.Precondition = "0"
			call.Approval = approve(t, asking, call, 5*time.Minute, alice)
			for _, hub := range []*Hub{one, two} {
				s := h.sessionFor(hub, first.principal, first.source)
				hub.mu.Lock()
				hub.sessions[s.enrolment.ID] = &session{enrolment: s.enrolment, leaf: s.leaf, audience: s.audience, binding: s.binding, client: wording{s.client, says}, grpcConn: s.grpcConn, mux: s.mux, done: make(chan struct{}), number: s.number}
				hub.mu.Unlock()
			}
			_, _, err := asking.ExecuteTool(h.ctx, call)
			require.Error(t, err)
			_, ran := second.calls()
			assert.Equal(t, 1, first.executed()+ran, "it ran on one of them, once")
			assert.False(t, IsNotSent(err), "%v", err)
			assert.NotErrorIs(t, err, ErrNotConnected, "nobody is told that nothing ran")
		})
	}
}

// A failure that the plugin words as if nothing had been sent is not believed either.
func TestAFailureWordedAsNotSentIsNotTakenForOne(t *testing.T) {
	assert.False(t, IsNotSent(runnerSaid(failure(codes.Unavailable, notSentPrefix+"nothing ran", nil))))
	assert.False(t, saysNotConnected(runnerSaid(failure(codes.Unavailable, ErrNotConnected.Error(), nil))))
	plain := failure(codes.Unavailable, "the cluster is away", nil)
	assert.Equal(t, plain, runnerSaid(plain), "control: another failure is left as it is")
}

// While an upgrade runs, a server from before it could be asked counts as it did before.
func TestAServerFromBeforeItCouldBeAskedCounts(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	old := grpc.NewServer()
	pb.RegisterReplicaServer(old, pb.UnimplementedReplicaServer{})
	go func() { _ = old.Serve(l) }()
	conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	assert.True(t, peerAnswers(t.Context(), conn, "a source"))
	old.Stop()
	assert.False(t, peerAnswers(t.Context(), conn, "a source"), "control: one that is gone does not")
}
