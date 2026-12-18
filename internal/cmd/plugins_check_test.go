package cmd

import (
	"bytes"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/community/check"
)

func TestReadOnlyAllowsCheckingAnImage(t *testing.T) {
	viper.Set("read_only", true)
	t.Cleanup(func() { viper.Set("read_only", false) })

	assert.NoError(t, enforceReadOnly(pluginsCheckReleaseCmd, []string{"ghcr.io/kelp-data/marmot-plugin-warehouse:v0.2.0"}))
	assert.Equal(t, ExitReadOnly, ExitCode(enforceReadOnly(pluginsCheckCmd, nil)), "refreshing the server's plugin index is still a write")
}

func TestPluginsCheckPointsAnImageAtCheckRelease(t *testing.T) {
	err := pluginsCheckCmd.Args(pluginsCheckCmd, []string{"ghcr.io/kelp-data/marmot-plugin-warehouse:v0.2.0"})
	require.Error(t, err)
	assert.Equal(t, ExitUsage, ExitCode(err))
	assert.Contains(t, err.Error(), "marmot plugins check-release ghcr.io/kelp-data/marmot-plugin-warehouse:v0.2.0 --repo <owner>/<repo>")
	assert.NoError(t, pluginsCheckCmd.Args(pluginsCheckCmd, nil))
}

func TestPluginsCheckImageNeedsRepo(t *testing.T) {
	require.NoError(t, pluginsCheckReleaseCmd.Flags().Set("repo", ""))
	err := runPluginsCheckImage(pluginsCheckReleaseCmd, "ghcr.io/kelp-data/marmot-plugin-warehouse:v0.2.0")
	require.Error(t, err)
	assert.Equal(t, ExitUsage, ExitCode(err))
	assert.Contains(t, err.Error(), "--repo <owner>/<repo>")
}

func TestPrintCheckReport(t *testing.T) {
	report := &check.Report{
		OCI: "ghcr.io/kelp-data/marmot-plugin-warehouse", Digest: "sha256:abc", Repository: "kelp-data/marmot-plugin-warehouse", Name: "warehouse", Version: "0.2.0",
		Checks:   map[string]string{check.CheckManifest: check.Pass, check.CheckSignature: check.Fail, check.CheckPermissions: check.Skipped},
		Problems: []check.Problem{{Code: check.CodeSignatureIdentity, Check: check.CheckSignature, Message: "Signed by a workflow on refs/heads/main.", Fix: "Release from a tag such as v0.2.0."}},
		Warnings: []check.Problem{{Code: check.CodeNameLookalike, Message: "Close to postgresql.", Fix: "Rename it."}},
	}
	var out bytes.Buffer
	printCheckReport(&out, report)
	assert.Equal(t, `ghcr.io/kelp-data/marmot-plugin-warehouse@sha256:abc
  plugin       kelp-data/warehouse 0.2.0
  manifest     pass
  signature    fail
  permissions  skipped
FAIL signature-identity: Signed by a workflow on refs/heads/main. Release from a tag such as v0.2.0.
WARN name-lookalike: Close to postgresql. Rename it.
`, out.String())
}
