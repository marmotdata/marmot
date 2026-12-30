package pluginserve

import (
	"context"
	"errors"
	"io"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// slowWork stands in for work a plugin takes its time over: it says when it began, waits to be let go and notes when it was cut off instead.
type slowWork struct {
	began chan struct{}
	let   chan struct{}
	cut   atomic.Bool
}

func newSlowWork() *slowWork {
	return &slowWork{began: make(chan struct{}, 1), let: make(chan struct{})}
}

func (w *slowWork) do(ctx context.Context) {
	w.began <- struct{}{}
	select {
	case <-w.let:
	case <-ctx.Done():
		w.cut.Store(true)
	}
}

// slowQuerier answers the statement SLOW only once its work is let go.
type slowQuerier struct {
	fakeQuerier
	work *slowWork
	// fail is how the work ends once it is let go, and slow counts how often it was asked for.
	fail error
	slow atomic.Int32
}

func (q *slowQuerier) hold(ctx context.Context, statement string) error {
	if statement != "SLOW" {
		return nil
	}
	q.slow.Add(1)
	q.work.do(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	return q.fail
}

func (q *slowQuerier) PlanQuery(ctx context.Context, id string, config map[string]any, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if err := q.hold(ctx, req.Statement); err != nil {
		return nil, err
	}
	return q.fakeQuerier.PlanQuery(ctx, id, config, req)
}

func (q *slowQuerier) ExecuteQuery(ctx context.Context, id string, config map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	if err := q.hold(ctx, req.Statement); err != nil {
		return nil, err
	}
	return q.fakeQuerier.ExecuteQuery(ctx, id, config, req)
}

// renewing is a serving process whose certificate lasts twelve seconds, so it is replaced after six, and which runs a slow change, read or query.
type renewing struct {
	*toolServer
	h    *harness
	hub  *Hub
	work *slowWork
	q    *slowQuerier
	// quick has tools answer at once from now on.
	quick atomic.Bool
}

const renewingLifetime = 12 * time.Second

func (h *harness) renewingServer(hub *Hub, more ...func(*ServeOptions)) *renewing {
	h.t.Helper()
	r := &renewing{h: h, hub: hub, work: newSlowWork()}
	enroller := h.enroller(hub)
	enroller.lifetime = renewingLifetime
	r.q = &slowQuerier{fakeQuerier: fakeQuerier{rows: 1}, work: r.work}
	r.toolServer = h.serveToolsFrom(enroller, hub, `
sources:
  SOURCE:
    query: true
    tools:
      scale: {}
      read_status: {}
`+approvalsYAML(), testToolManifest(), append([]func(*ServeOptions){func(o *ServeOptions) { o.Querier = r.q }}, more...)...)
	r.runner.during = func(ctx context.Context, tool string) {
		if !r.quick.Load() {
			r.work.do(ctx)
		}
	}
	return r
}

// slowEnd is how a slow call ended.
type slowEnd struct {
	err      error
	verified bool
}

// start runs one slow call and returns once the plugin is in the middle of it.
func (r *renewing) start(kind string) <-chan slowEnd {
	r.h.t.Helper()
	ended := make(chan slowEnd, 1)
	switch kind {
	case "query plan":
		go func() {
			_, err := r.hub.PlanQuery(r.h.ctx, r.source, "", pluginsdk.QueryRequest{Statement: "SLOW", MaxRows: 10})
			ended <- slowEnd{err: err}
		}()
	case "query":
		go func() {
			stream, err := r.hub.ExecuteQuery(r.h.ctx, r.source, "", "", pluginsdk.QueryRequest{Statement: "SLOW", MaxRows: 10})
			if err != nil {
				ended <- slowEnd{err: err}
				return
			}
			defer func() { _ = stream.Close() }()
			for {
				if _, err = stream.Recv(); err != nil {
					break
				}
			}
			if errors.Is(err, io.EOF) {
				err = nil
			}
			receipt := stream.(*resultStream).Receipt()
			ended <- slowEnd{err: err, verified: receipt != nil && receipt.Status == dataquery.ReceiptVerified}
		}()
	case "change", "read":
		call := r.call("read_status", map[string]any{"namespace": "payments"})
		if kind == "change" {
			call = r.call("scale", map[string]any{"namespace": "payments", "replicas": 5})
			call.Request.Precondition = "0"
			call.Approval = approve(r.h.t, r.hub, call, 5*time.Minute, alice)
		}
		go func() {
			_, receipt, err := r.hub.ExecuteTool(r.h.ctx, call)
			ended <- slowEnd{err: err, verified: receipt != nil && receipt.Verified()}
		}()
	}
	select {
	case <-r.work.began:
	case end := <-ended:
		require.FailNow(r.h.t, "it ended before it began", "%v", end.err)
	case <-time.After(5 * time.Second):
		require.FailNow(r.h.t, "it never began")
	}
	return ended
}

func (r *renewing) sessions(hubs ...*Hub) map[string]*session {
	all := map[string]*session{}
	for _, hub := range hubs {
		hub.mu.Lock()
		for id, s := range hub.sessions {
			all[id] = s
		}
		hub.mu.Unlock()
	}
	return all
}

// renewed waits until a second enrolment has connected, and returns it.
func (r *renewing) renewed(first string, hubs ...*Hub) *session {
	r.h.t.Helper()
	var next *session
	require.Eventually(r.h.t, func() bool {
		for id, s := range r.sessions(hubs...) {
			if id != first {
				next = s
				return true
			}
		}
		return false
	}, 10*time.Second, 10*time.Millisecond, "the process renews at half-life")
	return next
}

func (r *renewing) quickQuery(hub *Hub) error {
	stream, err := hub.ExecuteQuery(r.h.ctx, r.source, "", "", pluginsdk.QueryRequest{Statement: "SELECT 1", MaxRows: 10})
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	for {
		if _, err := stream.Recv(); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// A renewal never ends what is running: it finishes on the connection it started on, with a receipt that verifies, while everything new goes to the new connection, and the old one closes once nothing is left on it.
func TestRenewalLetsRunningCallsFinish(t *testing.T) {
	for _, kind := range []string{"change", "read", "query"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			hub := h.startHub()
			r := h.renewingServer(hub)
			first := h.sessionFor(hub, r.principal, r.source).enrolment.ID

			ended := r.start(kind)
			next := r.renewed(first, hub)
			// Long enough for the old connection to have been closed, and short of its certificate running out.
			for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
				require.NoError(t, r.quickQuery(hub), "new calls are answered while the old one runs")
				require.Same(t, next, h.sessionFor(hub, r.principal, r.source), "new calls go to the new connection at once")
			}
			require.False(t, r.work.cut.Load(), "the renewal cut the call off")
			assert.Len(t, r.sessions(hub), 2, "the old connection stays while its call runs")

			close(r.work.let)
			end := <-ended
			require.NoError(t, end.err)
			assert.True(t, end.verified, "its receipt verifies")
			require.Eventually(t, func() bool { return r.sessions(hub)[first] == nil }, 2*time.Second, 10*time.Millisecond, "the old connection closes after its last call")
		})
	}
}

// quickPlan plans a change that is not held up.
func (r *renewing) quickPlan(hub *Hub) error {
	r.quick.Store(true)
	_, receipt, err := hub.PlanTool(r.h.ctx, r.call("scale", map[string]any{"namespace": "payments", "replicas": 5}))
	if err == nil && !receipt.Verified() {
		return errors.New(receipt.Problem)
	}
	return err
}

// With several replicas a renewal may land on another one. Nothing asked of either is refused at any point of the change-over, and what runs on the first finishes there.
func TestRenewalOntoAnotherReplicaLosesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	one, two := h.startHub(), h.startHub()
	var enrolments atomic.Int32
	r := h.renewingServer(one, func(o *ServeOptions) {
		enrol := o.Enrol
		o.Enrol = func(ctx context.Context, in EnrolInput) (*EnrolResult, error) {
			res, err := enrol(ctx, in)
			if err == nil && enrolments.Add(1) > 1 {
				res.Address = two.Addr().String()
			}
			return res, err
		}
	})
	first := h.sessionFor(one, r.principal, r.source).enrolment.ID
	ended := r.start("change")

	stop := make(chan struct{})
	failures := make(chan error, 2)
	for _, hub := range []*Hub{one, two} {
		go func() {
			for {
				select {
				case <-stop:
					failures <- nil
					return
				default:
				}
				if err := errors.Join(r.quickPlan(hub), h.planWorks(hub, r.source), r.quickQuery(hub)); err != nil {
					failures <- err
					return
				}
			}
		}()
	}

	next := r.renewed(first, one, two)
	assert.Same(t, next, h.sessionFor(two, r.principal, r.source))
	require.Eventually(t, func() bool { return h.sessionFor(one, r.principal, r.source) == nil }, 2*time.Second, 5*time.Millisecond, "the first replica sends nothing new to the old connection")
	time.Sleep(time.Second)
	close(stop)
	require.NoError(t, <-failures)
	require.NoError(t, <-failures)

	require.False(t, r.work.cut.Load())
	assert.Contains(t, r.sessions(one), first, "the old connection stays while its call runs")
	close(r.work.let)
	end := <-ended
	require.NoError(t, end.err)
	assert.True(t, end.verified)
}

// A call that never ends does not keep its connection for ever: Marmot closes it when its certificate runs out, and the process has nothing left of it.
func TestAReplacedConnectionEndsWithItsCertificate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	r := h.renewingServer(hub)
	first := h.sessionFor(hub, r.principal, r.source)
	ended := r.start("change")
	r.renewed(first.enrolment.ID, hub)

	select {
	case end := <-ended:
		require.Error(t, end.err)
		assert.False(t, IsNotSent(end.err), "nobody can say whether it ran")
		assert.WithinDuration(t, first.enrolment.ExpiresAt, time.Now(), 2*time.Second)
	case <-time.After(2 * renewingLifetime):
		t.Fatal("the call outlived its certificate")
	}
	require.Eventually(t, r.work.cut.Load, 2*time.Second, 10*time.Millisecond, "the plugin is told to stop")
	assert.NoError(t, r.quickQuery(hub), "the new connection is untouched")
}

// The overlap has to be at least as long as a tool may take, or a renewal could still cut one off.
func TestACertificateOutlivesATool(t *testing.T) {
	assert.GreaterOrEqual(t, CertLifetime/2, ToolTimeout)
}

// Taking away the right to serve ends what is running, on the connection that replaced it and on the replaced one alike.
func TestRevokingEndsARunningCall(t *testing.T) {
	for name, renew := range map[string]bool{"on the only connection": false, "on a replaced connection": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			hub := h.startHub()
			r := h.renewingServer(hub)
			first := h.sessionFor(hub, r.principal, r.source).enrolment.ID
			ended := r.start("change")
			if renew {
				r.renewed(first, hub)
				time.Sleep(500 * time.Millisecond)
				require.False(t, r.work.cut.Load())
			}
			h.checker.deny(r.principal.ID())
			hub.sweep()
			select {
			case end := <-ended:
				require.Error(t, end.err)
			case <-time.After(2 * time.Second):
				t.Fatal("the call went on")
			}
			require.Eventually(t, r.work.cut.Load, 2*time.Second, 10*time.Millisecond, "the plugin is told to stop")
			assert.Empty(t, r.sessions(hub))
		})
	}
}

// A process asked to stop takes nothing new, lets what is running finish for as long as Drain says, also on a connection a renewal replaced, and is gone once that is done.
func TestStoppingLetsRunningCallsFinish(t *testing.T) {
	cutOff := make(chan struct{})
	close(cutOff)
	for name, tc := range map[string]struct {
		drain    time.Duration
		cutOff   chan struct{}
		renew    bool
		finishes bool
	}{
		"with time to finish":                       {drain: 20 * time.Second, finishes: true},
		"on a replaced connection":                  {drain: 20 * time.Second, renew: true, finishes: true},
		"when the time runs out":                    {drain: time.Second},
		"when told to stop at once":                 {drain: 20 * time.Second, cutOff: cutOff},
		"without any time":                          {},
		"without any time on a replaced connection": {renew: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			hub := h.startHub()
			r := h.renewingServer(hub, func(o *ServeOptions) { o.Drain, o.CutOff = tc.drain, tc.cutOff })
			first := h.sessionFor(hub, r.principal, r.source).enrolment.ID
			ended := r.start("change")
			if tc.renew {
				r.renewed(first, hub)
			}
			r.stop()

			if tc.finishes {
				require.Eventually(t, func() bool { return h.sessionFor(hub, r.principal, r.source) == nil }, 2*time.Second, 10*time.Millisecond)
				require.ErrorIs(t, r.quickPlan(hub), ErrNotConnected, "nothing new is taken, and it is known that nothing was sent")
				time.Sleep(500 * time.Millisecond)
				require.False(t, r.work.cut.Load())
				close(r.work.let)
				end := <-ended
				require.NoError(t, end.err)
				assert.True(t, end.verified)
			} else {
				require.Error(t, (<-ended).err)
				require.Eventually(t, r.work.cut.Load, 2*time.Second, 10*time.Millisecond)
			}
			select {
			case <-r.stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("the process did not stop")
			}
		})
	}
}

// Only a call that found no connection is sent again. One the plugin answered with the same code has run, however its connection is ending.
func TestAnAnswerFromAnEndingConnectionIsNotSentAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	r := h.renewingServer(hub)
	r.q.fail = status.Error(codes.Unavailable, "the database went away")
	s := h.sessionFor(hub, r.principal, r.source)
	ended := r.start("query plan")
	r.renewed(s.enrolment.ID, hub)
	require.Eventually(t, s.draining.Load, 5*time.Second, 10*time.Millisecond)
	close(r.work.let)
	require.Equal(t, codes.Unavailable, status.Code((<-ended).err))
	time.Sleep(200 * time.Millisecond)
	assert.EqualValues(t, 1, r.q.slow.Load())
}

// A replica whose connection has just ended may still be listed as holding one. It says it has none, and the next one is asked.
func TestAForwardGoesOnToTheReplicaThatHasTheSource(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	holder, former, asking := h.startHub(), h.startHub(), h.startHub()
	r := h.renewingServer(holder)
	enrolment := h.sessionFor(holder, r.principal, r.source).enrolment.ID
	require.NoError(t, h.store.upsertSession(h.ctx, enrolment, former.replicaID, former.cfg.ReplicaAddress))

	require.NoError(t, r.quickPlan(asking))
	require.NoError(t, h.planWorks(asking, r.source))
	require.NoError(t, r.quickQuery(asking))

	holder.closeSession(h.sessionFor(holder, r.principal, r.source))
	require.NoError(t, h.store.upsertSession(h.ctx, enrolment, former.replicaID, former.cfg.ReplicaAddress))
	r.stop()
	<-r.stopped
	require.ErrorIs(t, r.quickPlan(asking), ErrNotConnected, "it gives up once nobody has it")
	require.ErrorIs(t, r.quickQuery(asking), ErrNotConnected)
}

// The connection that replaces one on another replica may come here while a call is on its way there, so a refusal there leads back here.
func TestACallComesBackToTheReplicaTheConnectionMovedTo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	former, here := h.startHub(), h.startHub()
	r := h.renewingServer(former)
	s := h.sessionFor(former, r.principal, r.source)
	owner := Owner{Type: s.enrolment.PrincipalType, ID: s.enrolment.PrincipalID}
	fq, err := forwarded(pb.Operation_OPERATION_PLAN, r.source, "", "", pluginsdk.QueryRequest{Statement: "SELECT 1", MaxRows: 1})
	require.NoError(t, err)

	var went []string
	require.NoError(t, here.route(h.ctx, fq, owner, true, func(*session) (bool, error) {
		went = append(went, "here")
		return false, nil
	}, func(peer *replicaConn, _ *pb.SignedForward) (bool, error) {
		went = append(went, peer.id)
		here.mu.Lock()
		here.sessions["moved"] = &session{enrolment: s.enrolment, number: 1}
		here.mu.Unlock()
		return true, nil
	}))
	here.mu.Lock()
	delete(here.sessions, "moved")
	here.mu.Unlock()
	assert.Equal(t, []string{former.replicaID, "here"}, went)
}

// Between a renewal's new connection and the end of the old one a process has two, and the newest is the one to use.
func TestTheNewestConnectionIsUsed(t *testing.T) {
	e := func(id string, sources ...string) *Enrolment {
		return &Enrolment{ID: id, PrincipalType: "user", PrincipalID: "1", Sources: sources, ExpiresAt: time.Now().Add(time.Minute)}
	}
	hub := &Hub{sessions: map[string]*session{}}
	for i := range 20 {
		id := strconv.Itoa(i)
		hub.sessions[id] = &session{enrolment: e(id, "orders"), number: uint64(i + 1)}
	}
	hub.sessions["other"] = &session{enrolment: e("other", "payments"), number: 99}
	owner := Owner{Type: "user", ID: "1"}
	assert.Equal(t, "19", hub.localSession("orders", owner).enrolment.ID)
	hub.sessions["19"].draining.Store(true)
	assert.Equal(t, "18", hub.localSession("orders", owner).enrolment.ID)
}
