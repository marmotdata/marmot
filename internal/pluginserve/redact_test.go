package pluginserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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
	t.Parallel()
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
	assert.Equal(t, []string{UndoDroppedWarning}, result.Warnings)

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
	t.Parallel()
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

var registerProbed = sync.OnceValue(func() error {
	return plugin.GetRegistry().Register(pluginsdk.Meta{ID: "probed", Name: "Probed", ConfigSpec: []pluginsdk.ConfigField{{Name: "password", Type: "string", Sensitive: true}, {Name: "consumer_config", Type: "object", Sensitive: true}}}, nil)
})

func (h *harness) probed(hub *Hub, config map[string]any) (*toolServer, *talkers) {
	h.t.Helper()
	require.NoError(h.t, registerProbed())
	fake := &talkers{}
	policy := "approvals:\n  trust: marmot\n  max_age: 15m\nsources:\n  SOURCE:\n    query: false\n    tools:\n      read_status: {}\n      rollout_restart: {}\n      scale: {}\n"
	a := h.serveToolsWith(hub, true, policy, testToolManifest(), func(o *ServeOptions) {
		fake.fakePluginTools = o.PluginTools.(*fakePluginTools)
		o.PluginTools = fake
		o.Sources[0].PluginID, o.Sources[0].Config = "probed", config
	})
	return a, fake
}

// echoes are ways a plugin repeats what it was asked for.
var echoes = map[string]string{
	"plain":            "deployment/GUESS/api",
	"in a sentence":    "namespace GUESS not found",
	"lower case":       "namespace guess not found",
	"part of it":       "part of GUESS",
	"password in URL":  "dial amqp://svc:GUESS@rabbit:5672",
	"named":            "login failed: password=GUESS, try again",
	"named in JSON":    `{"client_secret": "GUESS", "user": "svc"}`,
	"named in passing": `wrong password "GUESS" for svc`,
	"url escaped":      "GET /ns/ESCAPED?token=ESCAPED",
	"with its own":     "dial amqp://svc:SECRET@rabbit:5672 for GUESS",
}

// Whoever may only ask must not find a credential out by guessing it: apart from the guess itself, the answer to the right one is the answer to any other.
func TestTheRightGuessLooksLikeAnyOther(t *testing.T) {
	require.NoError(t, registerProbed())
	for secret, wrong := range map[string]string{"hunter2": "hunter1", "Payments": "Paymentz", "p@ss word/1": "p@st word/1", "s3cr3t-l0ng-enough-to-find": "s3cr3t-l0ng-enough-to-fine", "qx": "qz"} {
		src := LocalSource{PluginID: "probed", Config: map[string]any{"password": secret}}
		for name, echo := range echoes {
			for wrapped, wrap := range map[string]string{"alone": "%", "among others": "x1 % y2", "in a longer word": "%zz"} {
				answer := func(guess string) string {
					say := func(text string) string {
						text = strings.NewReplacer("ESCAPED", url.QueryEscape(guess), "GUESS", guess, "guess", strings.ToLower(guess), "SECRET", url.PathEscape(secret)).Replace(text)
						return text
					}
					typed := map[string]any{"namespace": strings.ReplaceAll(wrap, "%", guess), "replicas": 5.0}
					hide := func(s string) string {
						return strings.NewReplacer(guess, "GUESS", strings.ToLower(guess), "GUESS", url.QueryEscape(guess), "GUESS").Replace(s)
					}
					// What the plugin says of its own is no echo, so only what is shown of it has to look alike: see the test below.
					stops := echo
					if name == "with its own" {
						stops = "deployment/GUESS"
					}
					r := src.redaction(typed, testToolManifest())
					plan, err := r.plan(&pluginsdk.ToolPlan{Target: say(stops), Summary: say(echo), Before: mustJSON(t, map[string]any{"password": guess, "note": say(echo), guess: 1})})
					said := []any{"refused"}
					if err == nil {
						said = []any{plan.Target, plan.Summary, string(plan.Before)}
					}
					res := src.redaction(typed, testToolManifest()).result(&pluginsdk.ToolResult{Target: say(stops), Summary: say(echo), Undo: &pluginsdk.ToolRequest{Tool: "scale", Params: map[string]any{"namespace": guess, "note": say(stops)}}})
					// Nothing here is a credential to anyone but the one who guessed it, so a guess never stops anything.
					assert.NoError(t, err, "%q, %s, %s", guess, name, wrapped)
					assert.NotNil(t, res.Undo, "%q, %s, %s: %v", guess, name, wrapped, res.Warnings)
					assert.Empty(t, res.Warnings)
					said = append(said, res.Target, res.Summary, res.Warnings, res.Undo != nil, src.redaction(typed, nil).err(errors.New(say(echo))).Error())
					return hide(fmt.Sprintf("%q", said))
				}
				assert.Equal(t, answer(wrong), answer(secret), "%q, %s, %s", secret, name, wrapped)
			}
		}
	}
}

// When the plugin itself says its credential in a target or an undo, it is refused or dropped for everyone but someone who typed exactly that, to whom it cannot be told from an echo.
func TestAPluginsOwnCredentialStopsAPlanAndAnUndo(t *testing.T) {
	require.NoError(t, registerProbed())
	for _, secret := range []string{"hunter2", "payments"} {
		src := LocalSource{PluginID: "probed", Config: map[string]any{"password": secret}}
		for name, said := range map[string]string{"in a URL": "amqp://svc:SECRET@rabbit", "beside a key": "login password=SECRET"} {
			said = strings.ReplaceAll(said, "SECRET", secret)
			for typed, stops := range map[string]bool{"a password reset": true, "hunter1": true, secret: false} {
				r := src.redaction(map[string]any{"namespace": typed}, testToolManifest())
				_, err := r.plan(&pluginsdk.ToolPlan{Target: said})
				assert.Equal(t, stops, err != nil, "%s, %s, %s", secret, name, typed)
				res := src.redaction(map[string]any{"namespace": typed}, testToolManifest()).result(&pluginsdk.ToolResult{Undo: &pluginsdk.ToolRequest{Tool: "scale", Params: map[string]any{"note": said}}})
				assert.Equal(t, stops, res.Undo == nil, "%s, %s, %s", secret, name, typed)
			}
		}
	}
	// A credential that is a word of the manifest is no guess for that.
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "scale"}}
	_, err := src.redaction(map[string]any{"namespace": "x"}, testToolManifest()).plan(&pluginsdk.ToolPlan{Target: "amqp://svc:scale@rabbit"})
	require.Error(t, err)
}

// A text that only mentions a password is ordinary, whatever of it was typed.
func TestWordsBesideAPasswordAreNoCredential(t *testing.T) {
	require.NoError(t, registerProbed())
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "s3cr3t-l0ng-enough"}}
	for name, c := range map[string]struct{ title, was, now string }{
		"a page on password reset": {"handbook/accounts.md", "For a password reset, ask the help desk.", "For a password reset, ask the service desk."},
		"the phrase edited out":    {"handbook/accounts.md", "For a password reset, ask the help desk.", "To reset it, ask the service desk."},
		"a sample of settings":     {"handbook/setup.md", "Set password: see the vault\nport: 1", "Set password: see the vault\nport: 2"},
		"an address":               {"handbook/setup.md", "Dial amqp://user:changeme@rabbit first", "Dial amqp://user:changeme@rabbit then"},
		"a title":                  {"Password reset", "old", "new"},
	} {
		typed := map[string]any{"title": c.title, "content": c.now}
		plan, err := src.redaction(typed, testToolManifest()).plan(&pluginsdk.ToolPlan{Target: "page/" + c.title, TargetKind: "test/page", Precondition: "v1:abc"})
		require.NoError(t, err, name)
		assert.Equal(t, "page/"+c.title, plan.Target)
		res := src.redaction(typed, testToolManifest()).result(&pluginsdk.ToolResult{Target: "page/" + c.title, Undo: &pluginsdk.ToolRequest{Tool: "scale", Params: map[string]any{"title": c.title, "content": c.was}}})
		require.NotNil(t, res.Undo, "%s: %v", name, res.Warnings)
		assert.Equal(t, c.was, res.Undo.Params["content"], name)
		assert.Empty(t, res.Warnings, name)
	}
}

// A guess in two parameters that the plugin puts together stops as little as a wrong one, also once the undo has shown both.
func TestAGuessInTwoPartsLooksLikeAnyOther(t *testing.T) {
	require.NoError(t, registerProbed())
	for right, wrong := range map[string]string{"pay-77x": "pay-78x", "help desk": "help dosk", "scale/number": "scale/namber"} {
		src := LocalSource{PluginID: "probed", Config: map[string]any{"password": right}}
		for _, echo := range []string{"page/%s", "password=%s", "password %s", "amqp://u:%s@h", `{"token": "%s"}`, "https://x/?token=%s"} {
			answer := func(guess string) string {
				i := strings.IndexAny(guess, "- /")
				typed, text := map[string]any{"a": guess[:i], "b": guess[i+1:]}, fmt.Sprintf(echo, guess)
				_, err := src.redaction(typed, testToolManifest()).plan(&pluginsdk.ToolPlan{Target: text, Precondition: text})
				res := src.redaction(typed, testToolManifest()).result(&pluginsdk.ToolResult{Target: text, Undo: &pluginsdk.ToolRequest{Tool: "scale", Params: map[string]any{"a": typed["a"], "b": typed["b"], "note": text}}})
				return strings.ReplaceAll(fmt.Sprintf("refused %v, undo %v, %v, %s", err != nil, res.Undo != nil, res.Warnings, res.Target), guess, "GUESS")
			}
			assert.Equal(t, answer(wrong), answer(right), "%q in %q", right, echo)
			assert.Contains(t, answer(right), "refused false, undo true, [], ")
		}
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return data
}

// What was typed is still taken out where a credential belongs, and the credential everywhere else.
func TestACredentialIsTakenOutWhereItBelongsWhateverWasTyped(t *testing.T) {
	require.NoError(t, registerProbed())
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "hunter2"}}
	for _, typed := range []string{"hunter2", "hunter1"} {
		r := src.redaction(map[string]any{"namespace": typed}, testToolManifest())
		for _, text := range []string{"amqp://svc:hunter2@rabbit", "password=hunter2", `"api_key": "hunter2"`, "the password is hunter2", `{\"token\":\"hunter2\"}`} {
			assert.NotContains(t, r.clean(text), "hunter2", "%s, %s", typed, text)
		}
		assert.Equal(t, `{"password":"[redacted]"}`, string(r.json(json.RawMessage(`{"password":"hunter2"}`))))
	}
	assert.Equal(t, "login as [redacted]", src.redaction(map[string]any{"namespace": "x"}, nil).clean("login as hunter2"))
	assert.Equal(t, "secret payments, token: expired", src.redaction(map[string]any{"namespace": "x"}, nil).clean("secret payments, token: expired"), "other words beside such a key stay")
}

func TestACredentialCannotBeGuessedThroughTheHub(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	a, _ := h.probed(hub, map[string]any{"password": "hunter2"})
	read := func(guess string) string {
		res, _, err := hub.ExecuteTool(h.ctx, a.call("read_status", map[string]any{"namespace": guess}))
		if err != nil {
			return err.Error()
		}
		return strings.ReplaceAll(res.Target, guess, "GUESS")
	}
	plan := func(guess string) string {
		p, _, err := hub.PlanTool(h.ctx, a.call("rollout_restart", map[string]any{"namespace": guess}))
		if err != nil {
			return err.Error()
		}
		return strings.ReplaceAll(p.Target, guess, "GUESS")
	}
	assert.Equal(t, read("hunter1"), read("hunter2"), "a read, which nobody approves")
	assert.Equal(t, plan("hunter1"), plan("hunter2"), "a plan")
}

func TestAnEverydayWordAsACredentialStopsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	for name, config := range map[string]map[string]any{
		"password payments":   {"password": "payments"},
		"password deployment": {"password": "deployment"},
		"password api":        {"password": "api"},
		"password earliest":   {"password": "earliest"},
		"a setting of 0":      {"consumer_config": map[string]any{"linger.ms": "0"}},
		"a setting of api":    {"consumer_config": map[string]any{"client.id": "api"}},
		"an offset reset":     {"consumer_config": map[string]any{"auto.offset.reset": "earliest"}},
	} {
		a, fake := h.probed(hub, config)
		fake.result = func(r *pluginsdk.ToolResult) { r.Undo.Params["namespace"] = "earliest" }
		call := a.call("scale", map[string]any{"namespace": "payments", "replicas": 5})
		plan, _, err := hub.PlanTool(h.ctx, call)
		require.NoError(t, err, name)
		assert.Contains(t, plan.Target, "payments", name)
		call.Request.Precondition = plan.Precondition
		call.Approval = approve(t, hub, call, 5*time.Minute, alice)
		res, _, err := hub.ExecuteTool(h.ctx, call)
		require.NoError(t, err, name)
		assert.NotNil(t, res.Undo, "%s: %v", name, res.Warnings)
	}
}

// Marmot goes by the words of a refusal, so a credential that is one of them changes nothing.
func TestTheRunnersOwnRefusalsAreLeftAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	hub := h.startHub()
	for _, password := range []string{"again", "policy", "holds", "approval"} {
		a, fake := h.probed(hub, map[string]any{"password": password, "consumer_config": map[string]any{"sasl.password": "s3cr3t-found"}})
		call := a.call("scale", map[string]any{"namespace": "payments", "replicas": 5})
		call.Binding = &Binding{PipelineID: uuid.NewString(), ConfigHash: bytes.Repeat([]byte("o"), 32)}
		_, _, err := hub.PlanTool(h.ctx, call)
		require.Error(t, err)
		assert.True(t, IsPipelineChanged(err), "%s: %v", password, err)
		assert.NotContains(t, err.Error(), "[redacted]", password)
		call.Binding = nil
		call.Request.Precondition = "x"
		_, _, err = hub.ExecuteTool(h.ctx, call)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "[redacted]", password)
		fake.plan = func(p *pluginsdk.ToolPlan) { p.Target = "s3cr3t-found" }
		call.Request.Precondition = ""
		_, _, err = hub.PlanTool(h.ctx, call)
		require.ErrorContains(t, err, status.Convert(errPlanHoldsSecret).Message())
	}
}

func TestAnApprovalGivenTooEarlyIsToldApartWhateverTheCredential(t *testing.T) {
	t.Parallel()
	require.NoError(t, registerProbed())
	h := newHarness(t)
	hub := h.startHub()
	for _, password := range []string{"again", "approve", "it"} {
		a := h.serveToolsWith(hub, true, scalePolicy, testToolManifest(), func(o *ServeOptions) {
			o.Sources[0].PluginID, o.Sources[0].Config, o.ApprovedAfter = "probed", map[string]any{"password": password}, time.Now().Add(time.Hour)
		})
		call := a.call("scale", map[string]any{"namespace": "payments", "replicas": 5})
		call.Request.Precondition = "0"
		call.Approval = approve(t, hub, call, 5*time.Minute, alice)
		_, _, err := hub.ExecuteTool(h.ctx, call)
		require.Error(t, err)
		assert.True(t, IsApprovedTooEarly(err), "%s: %v", password, err)
	}
}

func TestTwoNamesTakenOutStayTwo(t *testing.T) {
	require.NoError(t, registerProbed())
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "first-s3cret", "consumer_config": map[string]any{"token": "second-s3cret"}}}
	out := src.redactJSON(json.RawMessage(`{"first-s3cret":"delete everything","second-s3cret":"nothing","[redacted]":"was there"}`))
	assert.JSONEq(t, `{"[redacted]":"was there","[redacted] 2":"delete everything","[redacted] 3":"nothing"}`, string(out))
}

func TestAnEverydayWordIsNotTakenOutOfAnother(t *testing.T) {
	require.NoError(t, registerProbed())
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "postgres"}}
	assert.Equal(t, "comment on postgresql/orders as [redacted]", src.clean("comment on postgresql/orders as postgres"))
}

func TestAQuerysOwnWordsAreNotTakenOutOfItsError(t *testing.T) {
	require.NoError(t, registerProbed())
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "hunter2"}}
	for _, table := range []string{"hunter1", "hunter2"} {
		err := src.redaction("SELECT * FROM "+table, nil).err(errors.New("relation " + table + " does not exist, connected with password=hunter2"))
		assert.EqualError(t, err, "rpc error: code = Unknown desc = relation "+table+" does not exist, connected with password=[redacted]")
	}
}
