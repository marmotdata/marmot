package pluginserve

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// textFields calls visit for each place in the type at v that can hold text, with a function that puts text there. A type it does not know fails the test, so that whoever adds one says how it is redacted.
func textFields(t *testing.T, path string, v reflect.Value, visit func(path string, set func(string))) {
	t.Helper()
	switch v.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int64:
	case reflect.String:
		visit(path, v.SetString)
	case reflect.Struct:
		for f, field := range v.Fields() {
			require.True(t, f.IsExported(), "%s.%s", path, f.Name)
			textFields(t, path+"."+f.Name, field, visit)
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		textFields(t, path, v.Elem(), visit)
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() {
			visit(path, func(s string) { v.SetBytes(mustJSON(t, map[string]any{"note": s})) })
			return
		}
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		textFields(t, path+"[]", v.Index(0), visit)
	case reflect.Map:
		require.Equal(t, reflect.TypeFor[map[string]any](), v.Type(), path)
		visit(path, func(s string) { v.Set(reflect.ValueOf(map[string]any{"note": s})) })
	default:
		t.Fatalf("%s is a %s: say here and in redaction.field how it is redacted", path, v.Type())
	}
}

// Every field is tried by itself, whatever fields the SDK has, so one that is added and not redacted fails here.
func TestNoFieldOfAPlanOrAResultLetsACredentialThrough(t *testing.T) {
	require.NoError(t, registerTalker())
	src := LocalSource{PluginID: "talker", Config: talkConfig}
	secrets := map[string]string{"as it is": "from " + talkPassword, "in a URL": "https://svc:url-Passw0rd@git.example.com/repo"}
	var paths []string
	try := func(answer func() any, redact func(any) (any, error)) {
		textFields(t, reflect.TypeOf(answer()).Elem().Name(), reflect.ValueOf(answer()).Elem(), func(path string, _ func(string)) {
			paths = append(paths, path)
			for name, text := range secrets {
				in := answer()
				textFields(t, reflect.TypeOf(in).Elem().Name(), reflect.ValueOf(in).Elem(), func(p string, set func(string)) {
					set("plain")
					if p == path {
						set(text)
					}
				})
				before := string(mustJSON(t, in))
				out, err := redact(in)
				assert.Equal(t, before, string(mustJSON(t, in)), "the plugin's own answer is left as it was")
				if err != nil {
					assert.ErrorIs(t, err, errPlanHoldsSecret, path)
					continue
				}
				holdsNoSecret(t, path+", "+name, out)
				if strings.HasSuffix(path, "MRN") {
					assert.NotContains(t, string(mustJSON(t, out)), "[redacted]", "%s is dropped and not changed", path)
				}
			}
		})
	}
	try(func() any { return &pluginsdk.ToolPlan{} }, func(v any) (any, error) {
		return src.redaction(nil, nil).plan(v.(*pluginsdk.ToolPlan))
	})
	try(func() any { return &pluginsdk.ToolResult{} }, func(v any) (any, error) {
		return src.redaction(nil, nil).result(v.(*pluginsdk.ToolResult)), nil
	})
	assert.Contains(t, paths, "ToolPlan.Warnings[]")
	assert.Contains(t, paths, "ToolResult.Undo.Params")
}

// later stands for an answer of an SDK newer than this one.
type later struct {
	TargetMRN, ForMRN string
	Managed           []laterManager
	Note              *string
	Bytes             []byte
	Any               any
	Count             int
}

type laterManager struct {
	Evidence string
	Survives bool
}

func TestAFieldNobodyKnowsYetIsRedactedOrLeftOut(t *testing.T) {
	require.NoError(t, registerTalker())
	r := LocalSource{PluginID: "talker", Config: talkConfig}.redaction(nil, nil)
	note := "url-Passw0rd"
	in := later{TargetMRN: "mrn://asset/queue/rabbitmq/orders", ForMRN: "mrn://asset/queue/rabbitmq/url-passw0rd", Note: &note, Bytes: []byte(note), Any: note, Count: 3}
	r.fields(reflect.ValueOf(&in).Elem())
	assert.Equal(t, "[redacted]", *in.Note)
	assert.Equal(t, "url-Passw0rd", note, "what it points to belongs to the plugin")
	in.Note = nil
	assert.Equal(t, later{TargetMRN: "mrn://asset/queue/rabbitmq/orders", Count: 3}, in)

	// None says the plugin did not look, and an empty list that it found nothing.
	for _, managed := range [][]laterManager{nil, {}} {
		in = later{Managed: managed}
		r.fields(reflect.ValueOf(&in).Elem())
		assert.Equal(t, managed, in.Managed)
	}
	in = later{Managed: []laterManager{{"label a=url-Passw0rd", true}}}
	r.fields(reflect.ValueOf(&in).Elem())
	assert.Equal(t, []laterManager{{"label a=[redacted]", true}}, in.Managed)
}

func TestAnMRNIsKeptWholeOrDropped(t *testing.T) {
	require.NoError(t, registerProbed())
	redaction := func(secret string) *redaction {
		return LocalSource{PluginID: "probed", Config: map[string]any{"password": secret}}.redaction(map[string]any{"namespace": "payments"}, nil)
	}
	for _, secret := range []string{"s3cr3t-L0ng-enough", "Hx7/k q@2", `a"9z/Q"x-long`, "Zq9", "p@ss/W0rd", "CorrectHorse", "hUnTeRgAtE"} {
		for _, m := range []mrn.MRN{mrn.Asset("Queue", "RabbitMQ", "vhost", secret), mrn.Asset("Queue", secret, "orders"), mrn.Asset("Queue", "RabbitMQ", "orders").WithZone(secret)} {
			assert.Empty(t, redaction(secret).mrn(m.String()), secret)
		}
		assert.Equal(t, "mrn://asset/queue/rabbitmq/orders", redaction(secret).mrn("mrn://asset/queue/rabbitmq/orders"))
	}
	for _, m := range []mrn.MRN{mrn.Team("Hx7&k q!2"), mrn.DataProduct("Hx7&k  q!2\n"), mrn.Asset("Queue", "RabbitMQ", "Hx7&k\u00a0q!2"), mrn.Asset("Queue", "RabbitMQ", "Hx7&k", "q!2")} {
		assert.Empty(t, redaction("Hx7&k q!2").mrn(m.String()))
	}
	// One that was typed as an MRN writes it is no more told from another there than anywhere else, and an MRN makes nothing known.
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "Zx81/Kq93vTr"}}
	r := src.redaction(map[string]any{"target": "mrn://asset/queue/rabbitmq/zx81-kq93vtr"}, nil)
	assert.NotEmpty(t, r.mrn("mrn://asset/queue/rabbitmq/zx81-kq93vtr"))
	assert.Equal(t, "with [redacted]", r.clean("with Zx81/Kq93vTr"))
	assert.JSONEq(t, `{"a":"x","n":12345678901234567}`, string(r.json(json.RawMessage(`{"a":"Zx81/Kq93vTr","a":"x","n":12345678901234567}`))))
	assert.JSONEq(t, `{"n":"[redacted]"}`, string(LocalSource{PluginID: "probed", Config: map[string]any{"password": "8402957316"}}.redactJSON(json.RawMessage(`{"n":8402957316}`))))

	for _, secret := range []string{"!@#/$%^&*()", "P@$$W0R!"} {
		assert.Empty(t, redaction(secret).mrn(mrn.Asset("Queue", "RabbitMQ", "x"+secret+"x").String()), secret)
	}
	for _, secret := range []string{"RabbitMQ!", "Rabbit!", "v1#", "Orders@", "@Orders", `"rabbitmq"`} {
		assert.NotEmpty(t, redaction(secret).mrn("mrn://asset/queue/rabbitmq/orders.v1"), "%s is not in it", secret)
	}

	for _, secret := range []string{"payments", "Orders", `"`, "abc1"} {
		assert.NotEmpty(t, redaction(secret).mrn("mrn://asset/queue/rabbitmq/payments.orders-xabc1x"), "%s cannot be told from the same word, or was typed", secret)
	}
}

func TestACredentialInAnMRNIsFoundInAnyField(t *testing.T) {
	require.NoError(t, registerProbed())
	src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "Zx81/Kq93vTr"}}
	held := mrn.Asset("Queue", "RabbitMQ", "Zx81/Kq93vTr").String()
	const other = "mrn://asset/queue/rabbitmq/orders"
	_, err := src.redaction(nil, nil).plan(&pluginsdk.ToolPlan{Target: held})
	require.ErrorIs(t, err, errPlanHoldsSecret)
	undo := func(m string) *pluginsdk.ToolResult {
		return src.redaction(nil, nil).result(&pluginsdk.ToolResult{Target: m, Summary: "moved " + m + " to " + other, Undo: &pluginsdk.ToolRequest{Tool: "scale", Params: map[string]any{"assets": []string{m}}}})
	}
	res := undo(held)
	assert.Nil(t, res.Undo)
	assert.Equal(t, "[redacted]", res.Target)
	assert.Equal(t, "moved [redacted] to "+other, res.Summary)
	res = undo(other)
	assert.NotNil(t, res.Undo)
	assert.Equal(t, other, res.Target)

	// Only the MRN is taken out of a text, and not what is around it.
	team := mrn.Team("Zx81/Kq93vTr").String()
	for in, want := range map[string]string{
		`{"a":"` + other + `","password":"Zx81/Kq93vTr","replicas":5}`: `{"a":"` + other + `","password":"[redacted]","replicas":5}`,
		other + "," + held + "," + other:                               other + ",[redacted]," + other,
		"moved " + held + ", then":                                     "moved [redacted], then",
		`{"team":"` + team + `","url":"https://a/b"}`:                  `{"team":"[redacted]","url":"https://a/b"}`,
	} {
		assert.Equal(t, want, src.clean(in))
	}
	symbols := LocalSource{PluginID: "probed", Config: map[string]any{"password": "!@#/$%^&*()"}}
	assert.Equal(t, "in [redacted]", symbols.clean("in "+mrn.User("!@#/$%^&*()").String()))
	comma := LocalSource{PluginID: "probed", Config: map[string]any{"password": `Zx8,1/K"q93,vTr`}}
	assert.Equal(t, "in [redacted], then", comma.clean("in "+mrn.Asset("Queue", "RabbitMQ", `Zx8,1/K"q93,vTr`).String()+", then"))

	// Typed, it is no more told from another guess than anywhere else.
	plan, err := src.redaction(map[string]any{"asset": held}, nil).plan(&pluginsdk.ToolPlan{Target: held, Summary: held})
	require.NoError(t, err)
	assert.Equal(t, held, plan.Target)
	assert.Equal(t, held, plan.Summary)
}

func TestACredentialReadFromAFileIsFoundWithoutItsNewline(t *testing.T) {
	require.NoError(t, registerProbed())
	for _, end := range []string{"\n", "\r\n", " \n"} {
		src := LocalSource{PluginID: "probed", Config: map[string]any{"password": "Zx81Kq93vTr" + end}}
		assert.Equal(t, "login with [redacted] failed", src.clean("login with Zx81Kq93vTr failed"))
		assert.Equal(t, "login with [redacted] failed", Redactor(src)("login with Zx81Kq93vTr failed"))
	}
	assert.Equal(t, "as it was", LocalSource{PluginID: "probed", Config: map[string]any{"password": "\n"}}.clean("as it was"))
}

// managedRefusal is a ManagedError as the SDK sends it.
func managedRefusal(t *testing.T, msg, managed, target string) error {
	t.Helper()
	st, err := status.New(codes.FailedPrecondition, msg).WithDetails(&errdetails.ErrorInfo{Reason: "TARGET_MANAGED", Domain: "plugin-sdk.marmotdata.io", Metadata: map[string]string{"managed": managed, "target_mrn": target}})
	require.NoError(t, err)
	return st.Err()
}

// refusing is a plugin whose plans fail.
type refusing struct {
	*fakePluginTools
	plan error
}

func (f *refusing) PlanTool(ctx context.Context, id string, config map[string]any, req pluginsdk.ToolRequest, gate func([]pluginsdk.ToolSpec) error) (*pluginsdk.ToolPlan, error) {
	if _, err := f.fakePluginTools.PlanTool(ctx, id, config, req, gate); err != nil {
		return nil, err
	}
	return nil, f.plan
}

func TestAManagedRefusalReachesMarmotWholeButForItsCredentials(t *testing.T) {
	t.Parallel()
	require.NoError(t, registerTalker())
	h := newHarness(t)
	hub := h.startHub()
	fake := &refusing{}
	a := h.serveToolsWith(hub, true, scalePolicy, testToolManifest(), func(o *ServeOptions) {
		fake.fakePluginTools = o.PluginTools.(*fakePluginTools)
		o.PluginTools = fake
		o.Sources[0].PluginID, o.Sources[0].Config = "talker", talkConfig
	})
	ask := func(fail error) (string, map[string]string) {
		t.Helper()
		fake.plan = fail
		_, receipt, err := hub.PlanTool(h.ctx, a.call("scale", map[string]any{"namespace": "payments", "replicas": 5}))
		require.Error(t, err)
		require.True(t, receipt.Verified(), receipt.Problem)
		assert.Equal(t, status.Code(fail), status.Code(err))
		st := status.Convert(err)
		holdsNoSecret(t, "the refusal", []any{st.Message(), managedDetails(st), receipt})
		return st.Message(), managedDetails(st)
	}

	const target = "mrn://asset/deployment/kubernetes/payments.api"
	whole := `[{"evidence":"label argocd.argoproj.io/instance=payments","manager":"argocd","name":"payments","source":"https://git.example.com/apps","survives":true},{"evidence":"","manager":"helm"}]`
	msg, details := ask(fmt.Errorf("planning: %w", managedRefusal(t, "api is managed by argocd", whole, target)))
	assert.Contains(t, msg, "api is managed by argocd")
	assert.Equal(t, map[string]string{"managed": whole, "target_mrn": target}, details)

	secret := string(mustJSON(t, []map[string]any{{"manager": "argocd", "name": "url-Passw0rd", "evidence": "is " + talkPassword, "source": "https://svc:url-Passw0rd@git.example.com/apps", "later": []any{talkPassword}, "k-" + talkPassword: 1}}))
	msg, details = ask(managedRefusal(t, "managed, url-Passw0rd", secret, "mrn://asset/queue/rabbitmq/url-passw0rd"))
	assert.Equal(t, "managed, [redacted]", msg)
	assert.Equal(t, map[string]string{"managed": `[{"evidence":"is [redacted]","later":["[redacted]"],"manager":"argocd","name":"[redacted]","source":"https://svc:[redacted]@git.example.com/apps"}]`}, details)

	for name, managed := range map[string]string{
		"not a list of managers": `[{"manager":"argocd"},"url-Passw0rd"]`,
		"not JSON":               "url-Passw0rd",
		"too much":               `[{"manager":"` + strings.Repeat("a b", maxManagedBytes) + `"}]`,
	} {
		_, details = ask(managedRefusal(t, "managed", managed, ""))
		assert.Equal(t, map[string]string{"managed": "null"}, details, name)
	}

	other, err := status.New(codes.FailedPrecondition, "stale").WithDetails(&errdetails.ErrorInfo{Reason: "OTHER", Metadata: map[string]string{"a": "url-Passw0rd"}})
	require.NoError(t, err)
	_, details = ask(other.Err())
	assert.Nil(t, details)
}
