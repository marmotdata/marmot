package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type anyoneMayServe struct{}

func (anyoneMayServe) MayServe(context.Context, *pluginserve.Enrolment) (bool, error) {
	return true, nil
}

const servedPolicy = `
approvals:
  trust: marmot
  max_age: 15m
sources:
  counter:
    query: false
    tools:
      put_count: {}
`

// A runner outside Marmot renews its certificate and stops like the local one: with a real plugin in the middle of a change, both let it finish.
func TestAServedChangeOutlivesARenewalAndAStop(t *testing.T) {
	db := pgtest.TempDB(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "marmot-plugin-faketools")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = "../plugin/testdata/faketools"
	build.Env = append(os.Environ(), "GOWORK=off")
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))
	plugin.LoadBinary(bin)
	entry, err := plugin.GetRegistry().Get("faketools")
	require.NoError(t, err)

	ctx := context.Background()
	encryptor, err := crypto.NewEncryptor(bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	store := pluginserve.NewStore(db)
	keyring, err := pluginserve.LoadKeyring(ctx, store, encryptor, pluginserve.KeyConfig{})
	require.NoError(t, err)
	principal := auth.NewServiceAccountPrincipal(uuid.NewString(), "ci", nil, []string{"ingestion:serve"})
	hub := pluginserve.NewHub(keyring, store, func(context.Context, string) (pluginserve.Owner, error) {
		return pluginserve.Owner{Type: string(principal.Type()), ID: principal.ID()}, nil
	}, anyoneMayServe{}, pluginserve.HubConfig{ListenAddress: "127.0.0.1:0"})
	require.NoError(t, hub.Start())
	t.Cleanup(hub.Stop)

	enroller := pluginserve.NewEnroller(keyring, store, runs.NewScheduleService(runs.NewSchedulePostgresRepository(db)), hub.Addr().String(), "")
	var enrolments atomic.Int32
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in pluginserve.EnrolInput
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil || req.URL.Path != apiServeEnrol {
			http.Error(w, "not an enrolment", http.StatusBadRequest)
			return
		}
		res, err := enroller.Enrol(req.Context(), principal, auth.Credential{Type: auth.CredentialSession}, in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if enrolments.Add(1) == 1 {
			// The runner goes by this, so it renews at once instead of in five minutes.
			res.ExpiresAt = time.Now().Add(20 * time.Second)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(api.Close)
	caFile := filepath.Join(dir, "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}), 0o600))
	oldKey, oldTools := globalAPIKey, serveAllowTools
	viper.Set("ca_file", caFile)
	globalAPIKey, serveAllowTools = "key", true
	t.Cleanup(func() {
		viper.Set("ca_file", "")
		globalAPIKey, serveAllowTools = oldKey, oldTools
	})

	policyFile := filepath.Join(dir, "policy.yaml")
	require.NoError(t, os.WriteFile(policyFile, []byte(servedPolicy), 0o600))
	policy, err := pluginserve.LoadPolicy(policyFile)
	require.NoError(t, err)
	auditLog, err := pluginserve.OpenAuditLog(filepath.Join(dir, "audit.jsonl"))
	require.NoError(t, err)

	state, hold := filepath.Join(dir, "state"), filepath.Join(dir, "hold")
	require.NoError(t, os.WriteFile(state, []byte("5"), 0o600))
	host, err := url.Parse(api.URL)
	require.NoError(t, err)
	serving, stop := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() {
		config := map[string]any{"state_file": state, "hold_file": hold}
		stopped <- serveQueries(serving, host, []pluginserve.LocalSource{{Name: "counter", PluginID: "faketools", Config: config, DisplayConfig: config}}, &serveSettings{policy: policy, auditLog: auditLog})
	}()
	t.Cleanup(stop)

	change := func(count int) pluginserve.ToolCall {
		call := pluginserve.ToolCall{
			Source: "counter", ID: uuid.NewString(), ManifestDigest: pluginsdk.ManifestDigest(entry.Meta.Tools),
			Request: pluginsdk.ToolRequest{Tool: "put_count", Params: map[string]any{"count": count}, Identity: "user:alice", Origin: "task_run:1"},
		}
		var plan *pluginsdk.ToolPlan
		require.Eventually(t, func() bool { plan, _, err = hub.PlanTool(ctx, call); return err == nil }, 10*time.Second, 50*time.Millisecond)
		call.Request.Precondition = plan.Precondition
		now := time.Now().Truncate(time.Second)
		call.Approval = &pluginserve.Approval{ExpiresAt: now.Add(10 * time.Minute), Approvers: []pluginserve.Approver{{UserID: "alice", Name: "alice", ApprovedAt: now}}}
		require.NoError(t, hub.SignApproval(call, call.Approval))
		return call
	}
	run := func(count int, meanwhile func()) {
		require.NoError(t, os.WriteFile(hold, nil, 0o600))
		call := change(count)
		ended := make(chan error, 1)
		go func() {
			_, receipt, err := hub.ExecuteTool(ctx, call)
			if err == nil && !receipt.Verified() {
				t.Errorf("its receipt does not verify: %s", receipt.Problem)
			}
			ended <- err
		}()
		require.Eventually(t, func() bool { _, err := os.Stat(hold + ".reached"); return err == nil }, 10*time.Second, 20*time.Millisecond)
		meanwhile()
		select {
		case err := <-ended:
			t.Fatalf("the change was cut off: %v", err)
		case <-time.After(2 * time.Second):
		}
		require.NoError(t, os.Remove(hold))
		require.NoError(t, <-ended)
		require.NoError(t, os.Remove(hold+".reached"))
	}

	run(3, func() {
		require.Eventually(t, func() bool { return enrolments.Load() == 2 }, 15*time.Second, 20*time.Millisecond, "it renews in the middle of the change")
		_ = change(4)
	})
	run(6, stop)
	require.NoError(t, <-stopped)
	data, err := os.ReadFile(state)
	require.NoError(t, err)
	assert.Equal(t, "6", string(data))
}
