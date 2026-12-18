package cmd

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const failingStatus = `{
  "id": "kelp-data/warehouse",
  "state": "listed",
  "checked": "2026-12-18T10:00:00.000Z",
  "repository": "https://github.com/kelp-data/marmot-plugin-warehouse",
  "new_publisher": true,
  "reason": null,
  "problems": [],
  "releases": [
    {"version": "0.2.0", "digest": "sha256:bbb", "state": "failing",
     "checks": {"manifest": "pass", "signature": "fail", "permissions": "skipped"},
     "problems": [{"code": "signature-identity", "check": "signature", "message": "Signed by a workflow on refs/heads/main.", "fix": "Release from a tag such as v0.2.0, with the workflow in kelp-data/marmot-plugin-warehouse."}],
     "warnings": []},
    {"version": "0.1.0", "digest": "sha256:aaa", "state": "listed",
     "checks": {"manifest": "pass", "signature": "pass", "permissions": "pass"},
     "problems": [],
     "warnings": [{"code": "name-lookalike", "message": "The name is one letter away from the built-in plugin.", "fix": "Choose another name."}]}
  ]
}`

func statusRegistry(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/status/kelp-data/warehouse.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(failingStatus))
	})
	mux.HandleFunc("/status/repositories.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"kelp-data/marmot-plugin-warehouse": "kelp-data/warehouse"}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestPluginStatusFoundByNameRepositoryOrURL(t *testing.T) {
	server := statusRegistry(t)
	for _, ref := range []string{"kelp-data/warehouse", "kelp-data/marmot-plugin-warehouse", "Kelp-Data/Marmot-Plugin-Warehouse", "https://github.com/kelp-data/marmot-plugin-warehouse", "github.com/kelp-data/marmot-plugin-warehouse.git"} {
		t.Run(ref, func(t *testing.T) {
			status, err := fetchPluginStatus(context.Background(), server.Client(), server.URL, ref)
			require.NoError(t, err)
			assert.Equal(t, "kelp-data/warehouse", status.ID)
			require.NotNil(t, status.latest())
			assert.Equal(t, "0.2.0", status.latest().Version)
		})
	}
}

func TestPluginStatusWithNoRecordSaysWhy(t *testing.T) {
	server := statusRegistry(t)
	_, err := fetchPluginStatus(context.Background(), server.Client(), server.URL, "kelp-data/marmot-plugin-lakehouse")
	require.Error(t, err)
	assert.Equal(t, ExitNotFound, ExitCode(err))
	assert.Contains(t, err.Error(), "has no record of kelp-data/marmot-plugin-lakehouse yet")
	assert.Contains(t, err.Error(), "marmot-plugin topic")
}

func TestPluginStatusRefusesWhatIsNotAPluginOrRepository(t *testing.T) {
	for _, ref := range []string{"warehouse", "kelp-data/", "/warehouse", "a/b/c"} {
		_, err := fetchPluginStatus(context.Background(), http.DefaultClient, "http://127.0.0.1:1", ref)
		require.Error(t, err, ref)
		assert.Equal(t, ExitUsage, ExitCode(err), ref)
	}
}

func TestPluginStatusReportsARegistryError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	_, err := fetchPluginStatus(context.Background(), server.Client(), server.URL, "kelp-data/warehouse")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "502")
}

func TestPrintPluginStatus(t *testing.T) {
	status, err := decodeStatus([]byte(failingStatus))
	require.NoError(t, err)
	var out bytes.Buffer
	printPluginStatus(&out, status)
	assert.Equal(t, `kelp-data/warehouse  listed
  repository   https://github.com/kelp-data/marmot-plugin-warehouse
  checked      2026-12-18T10:00:00.000Z
  publisher    new: its first plugin was listed less than 30 days ago

0.2.0  failing
  manifest     pass
  signature    fail
  permissions  skipped
FAIL signature-identity: Signed by a workflow on refs/heads/main. Release from a tag such as v0.2.0, with the workflow in kelp-data/marmot-plugin-warehouse.

0.1.0  listed
  manifest     pass
  signature    pass
  permissions  pass
WARN name-lookalike: The name is one letter away from the built-in plugin. Choose another name.
`, out.String())
}

func TestRegistryURLPrefersTheFlagThenTheEnvironment(t *testing.T) {
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_REGISTRY_URL", "https://registry.kelp.internal/")
	assert.Equal(t, "https://plugins.kelp.internal", registryURL("https://plugins.kelp.internal/"))
	assert.Equal(t, "https://registry.kelp.internal", registryURL(""))
	t.Setenv("MARMOT_PLUGINS_COMMUNITY_REGISTRY_URL", "")
	assert.Equal(t, "https://plugins.marmotdata.io", registryURL(""))
}

func TestPluginsStatusExitsInvalidWhenTheNewestReleaseFails(t *testing.T) {
	server := statusRegistry(t)
	require.NoError(t, pluginsStatusCmd.Flags().Set("registry", server.URL))
	t.Cleanup(func() { _ = pluginsStatusCmd.Flags().Set("registry", "") })
	pluginsStatusCmd.SetContext(context.Background())
	err := pluginsStatusCmd.RunE(pluginsStatusCmd, []string{"kelp-data/warehouse"})
	require.Error(t, err)
	assert.Equal(t, ExitInvalid, ExitCode(err))
	assert.Contains(t, err.Error(), "kelp-data/warehouse 0.2.0 has 1 problem")
}
