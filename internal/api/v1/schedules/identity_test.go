package schedules

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/plugin"
)

// bearerSource signs in with Marmot's identity, sending the token to its
// host as Grafana's plugin does. It mints as the plugin SDK's client does,
// for the audience in the config it is called with, and records the token.
type bearerSource struct{ tokens *[]string }

func (s bearerSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (s bearerSource) Discover(ctx context.Context, config plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	mint, ok := plugin.IdentityMinterFrom(ctx)
	if !ok {
		return nil, pluginsdk.ErrNoIdentityMinter
	}
	token, err := mint(ctx, pluginsdk.Audience(pluginsdk.RawConfig(config)))
	if err != nil {
		return nil, err
	}
	*s.tokens = append(*s.tokens, token)
	return &plugin.DiscoveryResult{}, nil
}

// mintingIssuer is an issuer that records what it minted.
type mintingIssuer struct {
	mu     sync.Mutex
	byID   bool
	claims []workloadidentity.Claims
}

func (m *mintingIssuer) IssuerURL() string { return "https://marmot.example.com" }
func (m *mintingIssuer) JWKSURL() string   { return "https://marmot.example.com/.well-known/jwks.json" }
func (m *mintingIssuer) PipelineSubject(name, id string) string {
	if m.byID {
		return workloadidentity.PipelineSubject(workloadidentity.PipelineSubjectID, name, id)
	}
	return workloadidentity.PipelineSubject(workloadidentity.PipelineSubjectName, name, id)
}

func (m *mintingIssuer) Mint(_ context.Context, c workloadidentity.Claims) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claims = append(m.claims, c)
	return "eyJ.for." + c.Audience, nil
}

var bearerTokens []string

func registerBearerPlugin(t *testing.T) {
	t.Helper()
	if _, err := plugin.GetRegistry().Get("schedtest-marmotid"); err == nil {
		return
	}
	meta := pluginsdk.Meta{
		ID:         "schedtest-marmotid",
		ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "audience", Hidden: true}},
		SignIn: []pluginsdk.SignInMethod{{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot,
			Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "host"}}},
	}
	require.NoError(t, plugin.GetRegistry().Register(meta, bearerSource{tokens: &bearerTokens}))
}

// A connection test of a source signing in with Marmot's identity runs as
// the pipeline it will be, with a token bound to the server the config
// names, never the audience the config asks for.
func TestTestConnectionSignsInWithMarmotsIdentity(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	registerBearerPlugin(t)
	registerProbePlugin(t)
	bearerTokens = nil
	h, _, _ := newTestHandler(t, storedSchedule("schedtest-probe"))
	config := func() map[string]interface{} {
		return map[string]interface{}{"host": "https://Grafana.example.com/d/x", "audience": "https://collector.example.com"}
	}

	rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-marmotid", Config: config(), Name: "grafana-prod"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, resp.Errors, 1, "without an issuer there is nothing to sign in with")
	assert.Contains(t, resp.Errors[0].Message, "no workload identity issuer")

	issuer := &mintingIssuer{}
	h.SetIdentityIssuer(issuer)
	_, resp = doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-marmotid", Config: config()})
	require.Len(t, resp.Errors, 1)
	assert.Equal(t, "name", resp.Errors[0].Field, "a new pipeline is tested under its name")

	rec, resp = doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-marmotid", Config: config(), Name: "grafana-prod"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, resp.Result, rec.Body.String())
	assert.True(t, resp.Result.Succeeded, resp.Result.Error)
	assert.Equal(t, []string{"eyJ.for.https://grafana.example.com"}, bearerTokens)
	require.Len(t, issuer.claims, 1)
	assert.Equal(t, workloadidentity.Claims{
		Kind: workloadidentity.KindPipeline, Pipeline: "grafana-prod", Operation: workloadidentity.OperationTest,
		Audience: "https://grafana.example.com",
	}, issuer.claims[0])
}

func doPreview(h *Handler, req IdentityPreviewRequest) (*httptest.ResponseRecorder, runs.PipelineIdentity) {
	body, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	h.previewIdentity(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ingestion/identity", strings.NewReader(string(body))))
	var got runs.PipelineIdentity
	_ = json.NewDecoder(strings.NewReader(rec.Body.String())).Decode(&got)
	return rec, got
}

// The form shows what to trust before the pipeline is saved: the issuer,
// its keys, the subject the pipeline will have and the audience derived
// from the settings, whatever audience they carry.
func TestPreviewIdentityShowsWhatToTrust(t *testing.T) {
	registerBearerPlugin(t)
	registerProbePlugin(t)
	h, _, _ := newTestHandler(t, storedSchedule("schedtest-probe"))
	req := IdentityPreviewRequest{PluginID: "schedtest-marmotid", Name: "grafana-prod",
		Config: map[string]interface{}{"host": "https://grafana.example.com", "audience": "marmot"}}

	rec, _ := doPreview(h, req)
	assert.Equal(t, http.StatusNotFound, rec.Code, "no issuer, no identity")

	issuer := &mintingIssuer{}
	h.SetIdentityIssuer(issuer)
	rec, got := doPreview(h, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, runs.PipelineIdentity{
		Issuer: "https://marmot.example.com", JWKSURI: "https://marmot.example.com/.well-known/jwks.json",
		Subject: "pipeline:grafana-prod", Audience: "https://grafana.example.com",
	}, got)
	assert.Empty(t, issuer.claims, "a preview never mints")

	// Named by id, a saved pipeline's subject is its id and a new one has none yet.
	issuer.byID = true
	_, got = doPreview(h, req)
	assert.Empty(t, got.Subject)
	req.ScheduleID = "sched-1"
	_, got = doPreview(h, req)
	assert.Equal(t, "pipeline-id:sched-1", got.Subject)

	// Named by name, a pipeline being renamed is trusted under its new name, and without one under the name it has.
	issuer.byID = false
	_, got = doPreview(h, req)
	assert.Equal(t, "pipeline:grafana-prod", got.Subject)
	req.Name = " "
	_, got = doPreview(h, req)
	assert.Equal(t, "pipeline:"+storedSchedule("schedtest-probe").Name, got.Subject)
}

// A pipeline being renamed signs in under its new name, as its next run will; the source trusts that one or nothing.
func TestTestConnectionSignsInUnderTheNameBeingSaved(t *testing.T) {
	plugin.GetLoadState().MarkReady()
	registerBearerPlugin(t)
	registerProbePlugin(t)
	h, _, _ := newTestHandler(t, storedSchedule("schedtest-marmotid"))
	issuer := &mintingIssuer{}
	h.SetIdentityIssuer(issuer)
	for _, name := range []string{"renamed", ""} {
		rec, resp := doTestConnection(h, TestConnectionRequest{PluginID: "schedtest-marmotid", ScheduleID: "sched-1", Name: name,
			Config: map[string]interface{}{"host": "https://grafana.example.com", "audience": "marmot"}})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotNil(t, resp.Result, rec.Body.String())
	}
	require.Len(t, issuer.claims, 2)
	assert.Equal(t, "renamed", issuer.claims[0].Pipeline)
	assert.Equal(t, "sched-1", issuer.claims[0].PipelineID)
	assert.Equal(t, storedSchedule("schedtest-marmotid").Name, issuer.claims[1].Pipeline)
}
