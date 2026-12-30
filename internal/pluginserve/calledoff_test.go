package pluginserve

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A write called off while its plugin starts is refused before the line that says it is about to run, whichever replica it was sent from, and one called off later has that line and its end.
func TestAWriteThatIsCalledOffBeforeItsIntentNeverRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	connected, other := h.startHub(), h.startHub()
	scale := map[string]any{"namespace": "payments", "replicas": 3}
	for name, hub := range map[string]*Hub{"from the replica holding the session": connected, "through a forwarding replica": other} {
		t.Run(name, func(t *testing.T) {
			a := h.serveTools(connected, true, scalePolicy)
			call := a.planned(t, hub, a.call("scale", scale))
			call.Approval = approve(t, hub, call, 5*time.Minute, alice)
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			a.runner.starting = func(running context.Context) {
				cancel()
				<-running.Done()
			}
			_, receipt, err := hub.ExecuteTool(ctx, call)
			assert.Equal(t, codes.Canceled, status.Code(err))
			assert.Nil(t, receipt)
			require.Eventually(t, func() bool {
				entries := readAuditLog(t, a.auditPath)
				last := entries[len(entries)-1]
				return last.Event == AuditRefused && last.Reason == calledOff
			}, 5*time.Second, 10*time.Millisecond)
			_, executes := a.runner.calls()
			assert.Zero(t, executes)
			for _, e := range readAuditLog(t, a.auditPath) {
				assert.NotEqual(t, AuditToolIntent, e.Event)
			}
		})
	}

	t.Run("in the middle", func(t *testing.T) {
		a := h.serveTools(connected, true, scalePolicy)
		call := a.planned(t, connected, a.call("scale", scale))
		call.Approval = approve(t, connected, call, 5*time.Minute, alice)
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		a.runner.during = func(running context.Context, _ string) {
			cancel()
			<-running.Done()
		}
		a.runner.fail = context.Canceled
		_, _, err := connected.ExecuteTool(ctx, call)
		assert.Equal(t, codes.Canceled, status.Code(err))
		require.Eventually(t, func() bool {
			entries := readAuditLog(t, a.auditPath)
			n := len(entries)
			return entries[n-1].Event == AuditToolExecute && entries[n-1].Error != "" && entries[n-2].Event == AuditToolIntent
		}, 5*time.Second, 10*time.Millisecond)
	})
}
