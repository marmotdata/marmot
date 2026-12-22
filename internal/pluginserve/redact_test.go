package pluginserve

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/plugin"
)

// talkPassword has characters a URL and JSON write in other ways.
const talkPassword = `p@ss/"word" <1>`

var talkConfig = map[string]any{"password": talkPassword, "url": "amqp://svc:url-Passw0rd@rabbit:5672", "host": "rabbit"}

var registerTalker = sync.OnceValue(func() error {
	return plugin.GetRegistry().Register(pluginsdk.Meta{ID: "talker", Name: "Talker", ConfigSpec: []pluginsdk.ConfigField{{Name: "password", Type: "string", Sensitive: true}, {Name: "url", Type: "string"}, {Name: "host", Type: "string"}}}, nil)
})

// talkers is a plugin that says its credentials wherever it can.
type talkers struct {
	*fakePluginTools
	plan   func(*pluginsdk.ToolPlan)
	result func(*pluginsdk.ToolResult)
	start  error
}

func (f *talkers) PlanTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolPlan, error) {
	if f.start != nil {
		return nil, f.start
	}
	p, err := f.fakePluginTools.PlanTool(ctx, id, config, req, gate)
	if err == nil && f.plan != nil {
		f.plan(p)
	}
	return p, err
}

func (f *talkers) ExecuteTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolResult, error) {
	r, err := f.fakePluginTools.ExecuteTool(ctx, id, config, req, gate)
	if err == nil && f.result != nil {
		f.result(r)
	}
	return r, err
}

func holdsNoSecret(t *testing.T, what string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	for _, secret := range []string{`p@ss`, `p%40ss`, `word`, "Passw0rd"} {
		assert.NotContains(t, string(data), secret, what)
	}
}

func TestAPluginsCredentialsLeaveTheProcessNowhere(t *testing.T) {
	require.NoError(t, registerTalker())
	h := newHarness(t)
	hub := h.startHub()
	said := "dial amqp://svc:p%40ss%2F%22word%22%20%3C1%3E@rabbit, then url-Passw0rd, then " + talkPassword
	quoted, err := json.Marshal(map[string]any{"note": said, talkPassword: []any{said, 12345678901234567}})
	require.NoError(t, err)
	fake := &talkers{}
	a := h.serveToolsWith(hub, true, scalePolicy, testToolManifest(), func(o *ServeOptions) {
		fake.fakePluginTools = o.PluginTools.(*fakePluginTools)
		o.PluginTools = fake
		o.Sources[0].PluginID, o.Sources[0].Config = "talker", talkConfig
	})
	params := map[string]any{"namespace": "payments", "replicas": 5}

	fake.plan = func(p *pluginsdk.ToolPlan) {
		p.Summary, p.Diff, p.Warnings, p.Before, p.After = said, said, []string{said}, quoted, quoted
	}
	call := a.call("scale", params)
	plan, receipt, err := hub.PlanTool(h.ctx, call)
	require.NoError(t, err)
	require.True(t, receipt.Verified(), receipt.Problem)
	holdsNoSecret(t, "the plan", plan)
	assert.Equal(t, "dial amqp://svc:[redacted]@rabbit, then [redacted], then [redacted]", plan.Summary)
	assert.Contains(t, string(plan.Before), "12345678901234567", "the rest is left as it was")

	// What an approval covers cannot be changed behind its back, so such a plan is refused.
	for name, change := range map[string]func(*pluginsdk.ToolPlan){
		"target":       func(p *pluginsdk.ToolPlan) { p.Target = "queue/" + talkPassword },
		"precondition": func(p *pluginsdk.ToolPlan) { p.Precondition = talkPassword },
	} {
		fake.plan = change
		_, receipt, err := hub.PlanTool(h.ctx, a.call("scale", params))
		assert.ErrorContains(t, err, "holds a credential", name)
		assert.True(t, receipt.Verified(), receipt.Problem)
		holdsNoSecret(t, name, receipt)
	}

	run := func(n int) (*pluginsdk.ToolResult, *ToolReceipt, error) {
		t.Helper()
		fake.plan = nil
		call := a.call("scale", map[string]any{"namespace": "payments", "replicas": n})
		plan, _, err := hub.PlanTool(h.ctx, call)
		require.NoError(t, err)
		call.Request.Precondition = plan.Precondition
		call.Approval = approve(t, hub, call, 5*time.Minute, alice)
		return hub.ExecuteTool(h.ctx, call)
	}
	fake.result = func(r *pluginsdk.ToolResult) {
		r.Target, r.Summary, r.Warnings, r.Before, r.After = said, said, []string{said}, quoted, quoted
	}
	result, receipt, err := run(5)
	require.NoError(t, err)
	require.True(t, receipt.Verified(), receipt.Problem)
	holdsNoSecret(t, "the result", result)
	holdsNoSecret(t, "its receipt", receipt)
	require.NotNil(t, result.Undo, "an undo with nothing to hide is kept")
	assert.EqualValues(t, 2, result.Undo.Params["replicas"])

	fake.result = func(r *pluginsdk.ToolResult) { r.Undo.Params["namespace"] = talkPassword }
	result, _, err = run(6)
	require.NoError(t, err)
	assert.Nil(t, result.Undo, "an undo is never changed into another one")
	assert.Equal(t, []string{undoDroppedForSecret}, result.Warnings)

	fake.fail = status.Error(codes.Unavailable, said)
	_, receipt, err = run(7)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	holdsNoSecret(t, "the failure", []any{err.Error(), receipt})
	fake.fail = errors.New(strings.Repeat("long ", 200<<10))
	_, receipt, err = run(8)
	require.Error(t, err)
	require.True(t, receipt.Verified(), receipt.Problem)
	assert.Less(t, len(receipt.Error), 2*maxReceiptError)

	fake.start = errors.New("the plugin did not start: " + said)
	_, _, err = hub.PlanTool(h.ctx, a.call("scale", params))
	assert.ErrorContains(t, err, "did not start")
	holdsNoSecret(t, "a refusal", err.Error())

	fake.fail, fake.start = nil, nil
	fake.result = func(r *pluginsdk.ToolResult) { r.Output = quoted }
	read := a.call("read_status", map[string]any{"namespace": "payments"})
	result, _, err = hub.ExecuteTool(h.ctx, read)
	require.NoError(t, err)
	holdsNoSecret(t, "a read", result)

	n, err := VerifyAuditLog(a.auditPath)
	require.NoError(t, err)
	assert.Positive(t, n)
	data, err := os.ReadFile(a.auditPath)
	require.NoError(t, err)
	holdsNoSecret(t, "the audit log", string(data))
}

type talkingQuerier struct{ err error }

func (f talkingQuerier) PlanQuery(context.Context, string, map[string]any, pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	return nil, f.err
}

func (f talkingQuerier) ExecuteQuery(context.Context, string, map[string]any, pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	return nil, f.err
}

func TestAQuerysFailureHoldsNoCredentials(t *testing.T) {
	require.NoError(t, registerTalker())
	h := newHarness(t)
	hub := h.startHub()
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	audit, err := OpenAuditLog(auditPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = audit.Close() })
	source := newSourceName()
	h.serveWith(h.enroller(hub), hub, servePrincipal(), sessionCredential, source, talkingQuerier{status.Error(codes.Unavailable, "dial with url-Passw0rd")}, func(o *ServeOptions) {
		o.Sources[0].PluginID, o.Sources[0].Config, o.AuditLog = "talker", talkConfig, audit
	})
	req := pluginsdk.QueryRequest{Statement: "SELECT 1", MaxRows: 1, Identity: "user:alice"}
	_, err = hub.PlanQuery(h.ctx, source, "", req)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.ErrorContains(t, err, "dial with [redacted]")
	stream, err := hub.ExecuteQuery(h.ctx, source, uuid.NewString(), "", req)
	if err == nil {
		_, err = stream.Recv()
	}
	assert.ErrorContains(t, err, "dial with [redacted]")
	require.Eventually(t, func() bool { return len(readAuditLog(t, auditPath)) == 2 }, 5*time.Second, 20*time.Millisecond)
	holdsNoSecret(t, "the audit log", readAuditLog(t, auditPath))
}

func TestAnEventsCredentialsAreTakenOutOrItIsDropped(t *testing.T) {
	require.NoError(t, registerTalker())
	src := LocalSource{PluginID: "talker", Config: talkConfig}
	ev := pluginsdk.TriggerEvent{Target: pluginsdk.TriggerTarget{Name: "api"}, Detail: "failed with url-Passw0rd", Facts: map[string]any{"message": talkPassword, "count": int64(3)}, Fingerprint: "sha256:1"}
	got, err := src.redactEvent(ev)
	require.NoError(t, err)
	holdsNoSecret(t, "an event", got)
	assert.EqualValues(t, 3, got.Facts["count"])
	assert.Equal(t, talkPassword, ev.Facts["message"], "the plugin's own event is left alone")
	ev.Target.Name = "url-Passw0rd"
	_, err = src.redactEvent(ev)
	require.Error(t, err)
	holdsNoSecret(t, "why it was dropped", err.Error())
}

func TestRedactErrorKeepsTheCode(t *testing.T) {
	require.NoError(t, registerTalker())
	src := LocalSource{PluginID: "talker", Config: talkConfig}
	plain := errors.New("nothing to hide")
	assert.Same(t, plain, src.redactError(plain))
	assert.NoError(t, src.redactError(nil))
	assert.Equal(t, codes.DeadlineExceeded, status.Code(src.redactError(status.Error(codes.DeadlineExceeded, "url-Passw0rd"))))
	holdsNoSecret(t, "an error", src.redactError(errors.New("url-Passw0rd")).Error())
}
