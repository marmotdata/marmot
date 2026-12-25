package pluginserve

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testLog keeps what the package's tests log, beside printing it.
type testLog struct {
	mu   sync.Mutex
	kept bytes.Buffer
}

var logged testLog

func (l *testLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept.Write(p)
	return os.Stderr.Write(p)
}

func (l *testLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.kept.String()
}

// Not parallel, so that nobody else logs meanwhile.
func TestARefusedServingProcessComesBackCalmlyAndHealsSoon(t *testing.T) {
	earlier := len(logged.String())
	h := newHarness(t)
	hub := h.startHub()
	principal, source := servePrincipal(), newSourceName()
	var enrolled atomic.Int32
	stop, stopped := h.serveWith(h.enroller(hub), hub, principal, sessionCredential, source, &fakeQuerier{rows: 1}, func(o *ServeOptions) {
		enrol := o.Enrol
		o.Enrol = func(ctx context.Context, in EnrolInput) (*EnrolResult, error) {
			enrolled.Add(1)
			return enrol(ctx, in)
		}
	})

	h.checker.deny(principal.ID())
	before := enrolled.Load()
	hub.sweep()
	time.Sleep(6 * time.Second)
	// At once, and then after half a second to one, one to two and two to four
	tries := enrolled.Load() - before
	assert.GreaterOrEqual(t, tries, int32(3))
	assert.LessOrEqual(t, tries, int32(5))

	h.checker.allow(principal.ID())
	require.Eventually(t, func() bool { return h.sessionFor(hub, principal, source) != nil }, 10*time.Second, 50*time.Millisecond, "a short refusal heals within seconds")

	// A connection that Marmot took and lost is made again at once
	lost := h.sessionFor(hub, principal, source)
	require.Eventually(t, func() bool { return h.planWorks(hub, source) == nil }, 5*time.Second, 10*time.Millisecond)
	hub.closeSession(lost)
	require.Eventually(t, func() bool { s := h.sessionFor(hub, principal, source); return s != nil && s != lost }, 5*time.Second, 10*time.Millisecond)

	stop()
	<-stopped
	said := logged.String()[earlier:]
	assert.Equal(t, 1, strings.Count(said, errNotTaken.Error()), "why is said once")
	assert.Regexp(t, `"error":"principal may no longer serve".*"principal":"service_account:ci","message":"Refused serving plugin"`, said, "and Marmot's own log has the reason and whom it concerns")
}

// Marmot can turn a renewal down, for instance while its database is away. The connection it already has answers all along, until a renewal is taken on.
func TestARefusedRenewalKeepsTheWorkingConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	principal, source := servePrincipal(), newSourceName()
	// Long enough for more than one renewal, and for a connection given up at the first to be gone
	refuseUntil := time.Now().Add(18 * time.Second)
	var enrolled, refused atomic.Int32
	h.serveWith(h.enroller(hub), hub, principal, sessionCredential, source, &fakeQuerier{rows: 1}, func(o *ServeOptions) {
		enrol := o.Enrol
		o.Enrol = func(ctx context.Context, in EnrolInput) (*EnrolResult, error) {
			res, err := enrol(ctx, in)
			n := enrolled.Add(1)
			if err == nil && n == 1 {
				// The process renews every five seconds from now on, though Marmot would let the connection live longer
				res.ExpiresAt = time.Now().Add(10 * time.Second)
			}
			if err == nil && n > 1 && time.Now().Before(refuseUntil) {
				refused.Add(1)
				_, err = h.pool.Exec(ctx, `DELETE FROM plugin_serve_enrolments WHERE id = $1`, res.EnrolmentID)
			}
			return res, err
		}
	})
	first := h.sessionFor(hub, principal, source)
	require.Eventually(t, func() bool { return h.planWorks(hub, source) == nil }, 5*time.Second, 10*time.Millisecond)
	for until := time.Now().Add(40 * time.Second); h.sessionFor(hub, principal, source) == first; time.Sleep(50 * time.Millisecond) {
		require.NoError(t, h.planWorks(hub, source), "after %d refusals", refused.Load())
		require.True(t, time.Now().Before(until), "a renewal is taken on in the end")
	}
	require.NoError(t, h.planWorks(hub, source))
	assert.GreaterOrEqual(t, refused.Load(), int32(2))
	assert.True(t, time.Now().After(refuseUntil))
}
