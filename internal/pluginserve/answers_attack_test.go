package pluginserve

import (
	"crypto/tls"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// Only another server may ask whether a runner answers.
func TestARunnerCannotAskWhetherAnotherAnswers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	on := h.serveTools(hub, true, scalePolicy)
	runner, _, _ := h.enrolledCert(hub, servePrincipal())
	nobody := runner.Clone()
	nobody.Certificates = nil
	for name, cfg := range map[string]*tls.Config{"with a runner's certificate": runner, "with none": nobody} {
		t.Run(name, func(t *testing.T) {
			resp, err := replicaClientWith(t, hub, cfg).Answers(h.ctx, &pb.AnswersRequest{Source: on.source})
			require.Error(t, err)
			assert.NotEqual(t, codes.Unimplemented, status.Code(err))
			assert.False(t, resp.GetAnswers())
		})
	}
}

// disowner is a runner's end of a connection that takes a whole tool call and then says, in HTTP/2's own words, that it never looked at it, having first said that it takes no more streams.
func disowner(t *testing.T, hub *Hub, cfg *tls.Config, took *atomic.Int32) {
	t.Helper()
	conn, err := tls.Dial("tcp", hub.Addr().String(), cfg)
	require.NoError(t, err)
	mux, err := yamux.Server(conn, muxConfig())
	require.NoError(t, err)
	t.Cleanup(func() { _ = mux.Close() })
	go func() {
		for {
			stream, err := mux.Accept()
			if err != nil {
				return
			}
			go func() {
				if _, err := io.ReadFull(stream, make([]byte, len(http2.ClientPreface))); err != nil {
					return
				}
				f := http2.NewFramer(stream, stream)
				f.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
				_ = f.WriteSettings()
				calls := map[uint32]bool{}
				for {
					frame, err := f.ReadFrame()
					if err != nil {
						return
					}
					switch frame := frame.(type) {
					case *http2.SettingsFrame:
						if !frame.IsAck() {
							_ = f.WriteSettingsAck()
						}
					case *http2.PingFrame:
						if !frame.IsAck() {
							_ = f.WritePing(true, frame.Data)
						}
					case *http2.MetaHeadersFrame:
						calls[frame.StreamID] = frame.PseudoValue("path") == pb.Plugin_ExecuteTool_FullMethodName
					case *http2.DataFrame:
						if calls[frame.StreamID] && frame.StreamEnded() {
							took.Add(1)
							_ = mux.GoAway()
							_ = f.WriteGoAway(0, http2.ErrCodeNo, nil)
							_ = stream.Close()
							return
						}
					}
				}
			}()
		}
	}()
}

// A runner that has had the whole of a call may have run it, whatever its end of the connection says about it, so the call goes to no other runner.
func TestACallThatARunnerTookAndDisownedIsNotSentToAnother(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	one, two := h.startHub(), h.startHub()
	honest := h.serveTools(two, true, scalePolicy)
	call := honest.call("scale", map[string]any{"namespace": "payments", "replicas": 3})
	call.Request.Precondition = "0"
	call.Approval = approve(t, one, call, 5*time.Minute, alice)

	cfg, res, _ := h.enrolledCert(one, honest.principal)
	_, err := h.pool.Exec(h.ctx, `UPDATE plugin_serve_enrolments SET sources = $2 WHERE id = $1`, res.EnrolmentID, []string{honest.source})
	require.NoError(t, err)
	var took atomic.Int32
	disowner(t, one, cfg, &took)
	require.Eventually(t, func() bool { return h.sessionFor(one, honest.principal, honest.source) != nil }, 5*time.Second, 10*time.Millisecond)

	_, _, err = one.ExecuteTool(h.ctx, call)
	t.Logf("the caller is told: %v", err)
	require.Positive(t, took.Load(), "control: the first runner had the call")
	assert.Zero(t, honest.executed(), "it was sent to another runner after one had it")
	assert.Error(t, err)
	assert.False(t, IsNotSent(err), "nobody is told that nothing ran")
}
