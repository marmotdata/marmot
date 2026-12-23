package pluginserve

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// Both digests were computed outside this program from the encoding ApprovalDigest documents, the first as it was before bindings.
func TestApprovalDigestIsUnchangedWithoutABinding(t *testing.T) {
	s := testSubject()
	s.ExpiresAt = time.Unix(1_900_000_000, 0)
	plain, err := ApprovalDigest(s)
	require.NoError(t, err)
	assert.Equal(t, "3fc470a7ae73c269a343d3ff2cfe20bff2d3352614f7b9282a7d5e5d50c2e075", hex.EncodeToString(plain))
	s.Binding = &Binding{PipelineID: "pipeline-1", ConfigHash: bytes.Repeat([]byte("h"), 32)}
	bound, err := ApprovalDigest(s)
	require.NoError(t, err)
	assert.Equal(t, "352cca0131d3048f50fe6b16041e722bab21c3773abb4dd5d6a9a16c2b363d32", hex.EncodeToString(bound))
	for name, half := range map[string]*Binding{"no id": {ConfigHash: s.Binding.ConfigHash}, "no hash": {PipelineID: "pipeline-1"}, "a short hash": {PipelineID: "pipeline-1", ConfigHash: []byte("h")}} {
		s.Binding = half
		_, err := ApprovalDigest(s)
		require.Error(t, err, name)
	}
	// What a runner outside Marmot is sent has no trace of either field.
	fq, err := forwardedTool(pb.Operation_OPERATION_TOOL_PLAN, ToolCall{Source: "s", ManifestDigest: "d", Request: pluginsdk.ToolRequest{Tool: "scale"}}, false)
	require.NoError(t, err)
	fields := map[string]bool{}
	fq.ProtoReflect().Range(func(d protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		fields[string(d.Name())] = true
		return true
	})
	assert.NotContains(t, fields, "pipeline_id")
	assert.NotContains(t, fields, "config_hash")
}

func TestNewBindingSeesChangesAndNothingElse(t *testing.T) {
	key, config := bytes.Repeat([]byte{1}, 32), map[string]any{"host": "a", "port": float64(5432), "password": "hunter2", "nested": map[string]any{"b": 1, "a": 2}}
	of := func(key []byte, id, plugin string, config map[string]any) *Binding {
		b, err := NewBinding(key, id, plugin, config)
		require.NoError(t, err)
		return b
	}
	base := of(key, "one", "postgresql", config)
	assert.True(t, base.Equal(of(key, "one", "postgresql", map[string]any{"nested": map[string]any{"a": 2, "b": 1}, "password": "hunter2", "port": 5432, "host": "a"})), "order and number types say nothing")
	for name, other := range map[string]*Binding{
		"another pipeline": of(key, "two", "postgresql", config),
		"another plugin":   of(key, "one", "mysql", config),
		"a setting":        of(key, "one", "postgresql", map[string]any{"host": "b", "port": 5432, "password": "hunter2", "nested": config["nested"]}),
		"a password":       of(key, "one", "postgresql", map[string]any{"host": "a", "port": 5432, "password": "hunter3", "nested": config["nested"]}),
		"another key":      of(bytes.Repeat([]byte{2}, 32), "one", "postgresql", config),
		"none":             nil,
	} {
		assert.False(t, base.Equal(other), name)
		assert.False(t, other.Equal(base), name)
	}
	assert.True(t, of(key, "one", "x", nil).Equal(of(key, "one", "x", map[string]any{})))
	assert.True(t, (*Binding)(nil).Equal(nil))
	_, err := NewBinding(nil, "one", "x", config)
	require.Error(t, err, "without a key anyone could guess at the settings")
}

func TestAToolRunsOnlyOnThePipelineAndSettingsItWasPlannedAgainst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	key := bytes.Repeat([]byte{1}, 32)
	held, err := NewBinding(key, "one", "fake", map[string]any{"host": "a"})
	require.NoError(t, err)
	edited, err := NewBinding(key, "one", "fake", map[string]any{"host": "b"})
	require.NoError(t, err)
	swapped, err := NewBinding(key, "two", "fake", map[string]any{"host": "a"})
	require.NoError(t, err)
	local := h.serveToolsWith(hub, true, scalePolicy, testToolManifest(), func(o *ServeOptions) { o.Sources[0].Binding = held })
	outside := h.serveTools(hub, true, scalePolicy)
	scale := map[string]any{"namespace": "payments", "replicas": 3}

	call := local.call("scale", scale)
	call.Binding = held
	ready := local.planned(t, hub, call)
	require.True(t, ready.Binding.Equal(held))
	refused := func(t *testing.T, on *toolServer, call ToolCall, want string) {
		t.Helper()
		_, receipt, err := hub.ExecuteTool(h.ctx, call)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		require.ErrorContains(t, err, want)
		assert.Nil(t, receipt)
		_, executes := on.runner.calls()
		assert.Zero(t, executes)
	}
	for name, b := range map[string]*Binding{"edited in place": edited, "swapped by renaming": swapped, "no binding": nil} {
		t.Run("refuses "+name, func(t *testing.T) {
			// The approval is genuine: it was given for exactly this binding.
			call := ready
			call.Binding = b
			call.Approval = approve(t, hub, call, 5*time.Minute, alice)
			refused(t, local, call, "this pipeline has changed since the change was approved; plan it again")
			_, _, err := hub.ExecuteTool(h.ctx, call)
			assert.True(t, IsPipelineChanged(err))
			call.Request.Precondition, call.Approval = "", nil
			_, _, err = hub.PlanTool(h.ctx, call)
			require.ErrorContains(t, err, "have just changed; try again")
			assert.True(t, IsPipelineChanged(err))
			call.Request.Tool, call.Request.Params = "read_status", map[string]any{"namespace": "payments"}
			_, _, err = hub.ExecuteTool(h.ctx, call)
			require.ErrorContains(t, err, "have just changed; try again", "a read is held to it too")
		})
		t.Run("refuses an approval for "+name+" sent as the right one", func(t *testing.T) {
			call := ready
			call.Binding = b
			call.Approval = approve(t, hub, call, 5*time.Minute, alice)
			call.Binding = held
			refused(t, local, call, "not signed by Marmot's approval key")
		})
	}
	t.Run("half a binding is never sent", func(t *testing.T) {
		call := ready
		call.Binding = &Binding{PipelineID: "one"}
		_, _, err := hub.ExecuteTool(h.ctx, call)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})
	t.Run("a runner outside Marmot refuses one, and works as before without", func(t *testing.T) {
		call := outside.planned(t, hub, outside.call("scale", scale))
		call.Approval = approve(t, hub, call, 5*time.Minute, alice)
		_, receipt, err := hub.ExecuteTool(h.ctx, call)
		require.NoError(t, err)
		assert.True(t, receipt.Verified(), receipt.Problem)
		call = outside.call("scale", scale)
		call.Binding = held
		_, _, err = hub.PlanTool(h.ctx, call)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})
	t.Run("runs as planned, through another replica too", func(t *testing.T) {
		for _, via := range []*Hub{hub, h.startHub()} {
			call := local.planned(t, via, call)
			call.Approval = approve(t, via, call, 5*time.Minute, alice)
			_, receipt, err := via.ExecuteTool(h.ctx, call)
			require.NoError(t, err)
			assert.True(t, receipt.Verified(), receipt.Problem)
		}
	})
}
