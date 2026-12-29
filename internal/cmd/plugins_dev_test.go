package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600)) //nolint:gosec // G703: a file in the test's own directory
}

func TestDevPipelineReadsTheRunForThePlugin(t *testing.T) {
	pipeline, config, allow, err := devPipeline("", "warehouse")
	require.NoError(t, err)
	assert.Equal(t, "warehouse-dev", pipeline)
	assert.Empty(t, config)
	assert.Empty(t, allow.Paths)

	dir := t.TempDir()
	t.Setenv("KELP_TOKEN", "s3cret")
	file := filepath.Join(dir, "pipeline.yaml")
	writeFile(t, file, `name: kelp-warehouse
allow:
  paths: [/data/kelp.duckdb]
runs:
  - postgresql:
      host: db.kelp.internal
  - kelp-data/warehouse:
      url: https://api.kelp-data.com
      token: ${KELP_TOKEN}
`)
	pipeline, config, allow, err = devPipeline(file, "warehouse")
	require.NoError(t, err)
	assert.Equal(t, "kelp-warehouse", pipeline)
	assert.Equal(t, "https://api.kelp-data.com", config["url"])
	assert.Equal(t, "s3cret", config["token"])
	assert.Equal(t, []string{"/data/kelp.duckdb"}, allow.Paths)

	_, _, _, err = devPipeline(file, "lakehouse")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "has no run for lakehouse (it has postgresql, kelp-data/warehouse)")
}

func TestBlockedConnectionNamesTheNetworkLine(t *testing.T) {
	config := plugin.RawPluginConfig{"url": "https://api.kelp-data.com/v2", "nested": map[string]any{"host": "db.kelp.internal:5433"}}
	refusal := `this plugin is not allowed to connect to %s. Its author allows it by adding "- {host: x, port: 1}" under permissions.network in marmot-plugin.yaml`

	b := blockedEvent(sandbox.Event{Kind: sandbox.EventDial, Target: "files.kelp-data.com:443", Reason: strings.Replace(refusal, "%s", "files.kelp-data.com:443", 1)}, config)
	assert.Equal(t, blocked{what: "connection to files.kelp-data.com:443", section: "network", line: "- {host: files.kelp-data.com, port: 443}"}, b)

	b = blockedEvent(sandbox.Event{Kind: sandbox.EventDial, Target: "api.kelp-data.com:443", Reason: strings.Replace(refusal, "%s", "api.kelp-data.com:443", 1)}, config)
	assert.Equal(t, "- {from_config: url, port: 443}", b.line, "a host the config holds is allowed through its setting")

	b = blockedEvent(sandbox.Event{Kind: sandbox.EventDial, Target: "db.kelp.internal:5433", Reason: strings.Replace(refusal, "%s", "db.kelp.internal:5433", 1)}, config)
	assert.Equal(t, "- {from_config: nested.host, port: 5433}", b.line)

	b = blockedEvent(sandbox.Event{Kind: sandbox.EventLookup, Target: "srv _mongodb._tcp.kelp.example", Reason: `this plugin is not allowed to look up _mongodb._tcp.kelp.example. Its author allows it by adding "- {host: *.kelp.example, port: <port>}" under permissions.network in marmot-plugin.yaml, with the port the plugin connects to`}, config)
	assert.Equal(t, "- {host: *.kelp.example, port: <port>}", b.line)

	b = blockedEvent(sandbox.Event{Kind: sandbox.EventDial, Target: "169.254.169.254:80", Reason: "refused to connect to 169.254.169.254:80: it resolves to 169.254.169.254, a link-local, metadata or otherwise unroutable address that no plugin may reach"}, config)
	assert.Empty(t, b.line, "what no manifest line allows gets the refusal itself")
	assert.Contains(t, b.detail, "no plugin may reach")

	var out bytes.Buffer
	writeBlocked(&out, blocked{what: "connection to files.kelp-data.com:443", section: "network", line: "- {host: files.kelp-data.com, port: 443}"})
	assert.Equal(t, `
Blocked: connection to files.kelp-data.com:443
  Add under permissions.network in marmot-plugin.yaml:
    - {host: files.kelp-data.com, port: 443}
`, out.String())
}

func TestBlockedPathNamesTheFilesLine(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "kelp.duckdb")
	writeFile(t, db, "")
	config := plugin.RawPluginConfig{"path": db, "url": "https://api.kelp-data.com"}

	b, ok := blockedPath("rpc error: code = Unknown desc = open "+db+": no such file or directory", pluginsdk.Permissions{}, config)
	require.True(t, ok)
	assert.Equal(t, blocked{what: "opening " + db, section: "files", line: "- {from_config: path, access: read}"}, b)

	b, ok = blockedPath(`IO Error: Cannot open file "`+db+`.wal": Permission denied`, pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path", Access: pluginsdk.FileAccessRead}}}, config)
	require.True(t, ok)
	assert.Equal(t, "- {from_config: path, access: read_write}", b.line, "a journal beside a read-only file needs read_write")
	assert.Equal(t, "changing "+db+".wal", b.what)

	_, ok = blockedPath("open "+db+": permission denied", pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path", Access: pluginsdk.FileAccessRead}}}, config)
	assert.False(t, ok, "a path its rule already allows was refused for another reason")

	b, ok = blockedPath("open "+filepath.Join(dir, "other.csv")+": permission denied", pluginsdk.Permissions{}, plugin.RawPluginConfig{})
	require.True(t, ok)
	assert.Empty(t, b.line)
	assert.Contains(t, b.detail, "No setting names")

	_, ok = blockedPath("open /no/such/dir/kelp.csv: no such file or directory", pluginsdk.Permissions{}, config)
	assert.False(t, ok, "a file missing on this machine too is not the sandbox's doing")
}

func TestUnreadPathSettingsWarnBeforeTheRun(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "kelp.duckdb")
	writeFile(t, db, "")
	config := plugin.RawPluginConfig{"path": db, "export": "/no/such/file", "url": "https://api.kelp-data.com"}
	lines := unreadPathSettings(pluginsdk.Permissions{}, config)
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], `add "- {from_config: path, access: read}" under permissions.files`)
	assert.Empty(t, unreadPathSettings(pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path"}}}, config))
}

// marmot plugins dev says when the plugin's limits are best-effort here, and says nothing when a cgroup holds them.
func TestDevSaysWhenLimitsAreBestEffort(t *testing.T) {
	var out bytes.Buffer
	printLimitsNote(&out, sandbox.Status{Level: sandbox.LevelRestricted, Resources: sandbox.ResourcesWatchdog, ResourcesReason: "the cgroup filesystem is read-only here"})
	assert.Equal(t, "  Plugin limits are best-effort on this host: the cgroup filesystem is read-only here. See "+sandbox.BestEffortDocs+"\n", out.String())

	out.Reset()
	printLimitsNote(&out, sandbox.Status{Level: sandbox.LevelNamespaces, Resources: sandbox.ResourcesCgroup})
	assert.Empty(t, out.String())
}

func TestGithubOwner(t *testing.T) {
	assert.Equal(t, "kelp-data", githubOwner("git@github.com:Kelp-Data/marmot-plugin-warehouse.git"))
	assert.Equal(t, "kelp-data", githubOwner("https://github.com/kelp-data/marmot-plugin-warehouse"))
	assert.Empty(t, githubOwner("https://gitlab.com/kelp-data/marmot-plugin-warehouse"))
}

func TestDockerArgsMountOnlyThePluginAndAllowedPaths(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "kelp.duckdb")
	writeFile(t, db, "")
	args := dockerArgs("ghcr.io/marmotdata/marmot:0.16.0", "/tmp/build", "marmot-plugin-warehouse", []string{db, filepath.Join(dir, "kelp.duckdb.wal")}, false)
	assert.Equal(t, []string{
		"run", "--rm", "-i", "--add-host", "host.docker.internal:host-gateway",
		"-v", "/tmp/build:/plugin:ro",
		"-v", dir + ":" + filepath.ToSlash(dir) + ":ro",
		"ghcr.io/marmotdata/marmot:0.16.0", "plugins", "dev", "--emit-result", "--binary", "/plugin/marmot-plugin-warehouse", "--manifest", "/plugin/marmot-plugin.yaml",
	}, args, "the config travels on standard input, never on the command line")
	assert.Contains(t, dockerArgs("i", "/b", "p", []string{db}, true), dir+":"+filepath.ToSlash(dir))
}

func TestDevImageFollowsTheCLIVersion(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "0.16.0"
	assert.Equal(t, "ghcr.io/marmotdata/marmot:0.16.0", devImage(""))
	Version = "dev"
	assert.Equal(t, "ghcr.io/marmotdata/marmot:latest", devImage(""))
	assert.Equal(t, "kelp/marmot:test", devImage("kelp/marmot:test"))
}

func TestCheckDevMetaRefusesABinaryThatDoesNotServeTheManifest(t *testing.T) {
	manifest := &pluginsdk.Manifest{Name: "warehouse", Permissions: pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{{Host: "api.kelp-data.com", Port: 443}}}}
	permissions := manifest.Permissions
	assert.NoError(t, checkDevMeta(pluginsdk.Meta{ID: "warehouse", Permissions: &permissions}, manifest))
	err := checkDevMeta(pluginsdk.Meta{ID: "example", Permissions: &permissions}, manifest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `the plugin says its ID is "example", but marmot-plugin.yaml names it "warehouse"`)
	for _, declared := range []*pluginsdk.Permissions{nil, {}} {
		err = checkDevMeta(pluginsdk.Meta{ID: "warehouse", Permissions: declared}, manifest)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "other permissions than marmot-plugin.yaml")
	}
}

func TestWaitForChangeWatchesSourcesManifestAndPipeline(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n")
	writeFile(t, filepath.Join(dir, "README.md"), "# Warehouse\n")
	writeFile(t, filepath.Join(dir, ".git", "HEAD"), "ref\n")
	pipelineFile := filepath.Join(t.TempDir(), "pipeline.yaml")
	writeFile(t, pipelineFile, "name: kelp\n")

	for _, changed := range []string{filepath.Join(dir, "main.go"), filepath.Join(dir, "marmot-plugin.yaml"), filepath.Join(dir, "internal", "source.go"), pipelineFile} {
		t.Run(filepath.Base(changed), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			go func() {
				time.Sleep(50 * time.Millisecond)
				writeFile(t, changed, "package main\n// "+time.Now().String()+"\n")
			}()
			assert.NoError(t, waitForChange(ctx, dir, pipelineFile, 10*time.Millisecond))
		})
	}

	t.Run("other files", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		go func() {
			time.Sleep(50 * time.Millisecond)
			writeFile(t, filepath.Join(dir, "README.md"), "# Kelp warehouse\n")
			writeFile(t, filepath.Join(dir, ".git", "HEAD"), "other\n")
		}()
		assert.ErrorIs(t, waitForChange(ctx, dir, pipelineFile, 10*time.Millisecond), context.DeadlineExceeded)
	})
}

func TestWriteDevResult(t *testing.T) {
	name, mrn, closed := "orders", "mrn://asset/table/warehouse/orders", "mrn://asset/table/warehouse/secret"
	var out bytes.Buffer
	writeDevResult(&out, &plugin.DiscoveryResult{Assets: []asset.Asset{{Name: &name, MRN: &mrn, Type: "Table"}, {MRN: &closed, Type: "Table", AttachOnly: true}}, Lineage: make([]lineage.LineageEdge, 2)})
	assert.Equal(t, `
Discovered 1 asset, 2 lineage edges. Nothing was sent (--dry-run).

TYPE   NAME    MRN
Table  orders  mrn://asset/table/warehouse/orders
`, out.String())
}

func TestDevRunAsksOnceAndOtherwiseNamesTheFlag(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "kelp.duckdb")
	writeFile(t, db, "")
	permissions := pluginsdk.Permissions{Files: []pluginsdk.FileRule{{FromConfig: "path"}}}
	config := plugin.RawPluginConfig{"path": db}
	old := communityPrompt
	t.Cleanup(func() { communityPrompt = old })

	communityPrompt = func(string) (bool, bool) { return false, false }
	_, err := devRun(context.Background(), "warehouse-dev", permissions, config, communityAllow{})
	require.Error(t, err)
	assert.Equal(t, ExitConfirmationRequired, ExitCode(err))
	assert.Contains(t, err.Error(), `run again with "--allow-path `+db+`"`)

	run, err := devRun(context.Background(), "warehouse-dev", permissions, config, communityAllow{paths: []string{db}})
	require.NoError(t, err)
	assert.Equal(t, []string{db}, run.AllowedPaths)

	var asked []string
	communityPrompt = func(q string) (bool, bool) { asked = append(asked, q); return true, true }
	run, err = devRun(context.Background(), "warehouse-dev", permissions, config, communityAllow{})
	require.NoError(t, err)
	assert.Equal(t, []string{db}, run.AllowedPaths)
	require.Len(t, asked, 1)
	assert.Contains(t, asked[0], "needs approval to read "+db)
}

// TestDevSendsTheResultAsTheAuthorsOwnPipeline checks the run a dev result is sent as: the pipeline and the plugin's manifest name, never its community ID, so no approval is needed on the server.
func TestDevSendsTheResultAsTheAuthorsOwnPipeline(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var starts []StartRunRequest
	var batches []BatchCreateRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case apiRunsStart:
			var req StartRunRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			starts = append(starts, req)
			_ = json.NewEncoder(w).Encode(plugin.Run{RunID: "run-1"})
		case apiRunsAssetsBatch:
			var req BatchCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			batches = append(batches, req)
			_ = json.NewEncoder(w).Encode(BatchCreateResponse{Assets: []AssetResult{{Name: "orders", Type: "Table", Provider: "Warehouse", Status: "created"}}})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)
	client, err := newAPIClient(server.URL, "key", false)
	require.NoError(t, err)

	name, mrn := "orders", "mrn://asset/table/warehouse/orders"
	result := &plugin.DiscoveryResult{Assets: []asset.Asset{{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"Warehouse"}}}}
	err = ingestSource(context.Background(), client, &Summary{}, "warehouse-dev", "warehouse", pluginsdk.Meta{ID: "warehouse"}, resultSource{result}, plugin.RawPluginConfig{"url": "https://api.kelp-data.com"})
	require.NoError(t, err)
	require.Len(t, starts, 1)
	assert.Equal(t, "warehouse-dev", starts[0].PipelineName)
	assert.Equal(t, "warehouse", starts[0].SourceName)
	require.Len(t, batches, 1)
	assert.Equal(t, "warehouse", batches[0].SourceName)
	assert.Len(t, batches[0].Assets, 1)
	assert.Contains(t, paths, apiRunsComplete)
}

// devFixture builds the community fixture plugin with marmot plugins dev's own build, skipping where nothing can sandbox it.
func devFixture(t *testing.T) (string, *pluginsdk.Manifest) {
	t.Helper()
	if status := sandbox.Probe(); status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox on this machine: %s", status.Reason)
	}
	dir, err := filepath.Abs("../plugin/community/approvals/testdata/fixture")
	require.NoError(t, err)
	binary := filepath.Join(t.TempDir(), "marmot-plugin-warehouse")
	require.NoError(t, buildPlugin(context.Background(), dir, binary, runtime.GOOS, runtime.GOARCH))
	data, err := os.ReadFile(filepath.Join(dir, manifestFile))
	require.NoError(t, err)
	manifest, err := pluginsdk.ParseManifest(data)
	require.NoError(t, err)
	return binary, manifest
}

func TestDevRunsThePluginInTheSandboxWithOnlyWhatWasAllowed(t *testing.T) {
	binary, manifest := devFixture(t)
	file := filepath.Join(t.TempDir(), "orders.txt")
	writeFile(t, file, "Orders placed in the Kelp shop")
	config := plugin.RawPluginConfig{"path": file}

	source, meta, err := devSource(context.Background(), binary, manifest)
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(meta.ID, "/warehouse"), meta.ID)

	run := sandbox.NewRun("warehouse-dev")
	run.AllowedPaths = []string{file}
	result, err := discoverDev(sandbox.WithRun(context.Background(), run), source, config)
	require.NoError(t, err)
	require.Len(t, result.Assets, 1)
	assert.Equal(t, "Orders placed in the Kelp shop", *result.Assets[0].Description)

	_, err = discoverDev(sandbox.WithRun(context.Background(), sandbox.NewRun("warehouse-dev")), source, config)
	require.Error(t, err, "a path nobody allowed is refused before the plugin starts")
	assert.Contains(t, err.Error(), "needs approval to read "+file)
}

func TestDevInContainerAnswersWithTheResult(t *testing.T) {
	binary, _ := devFixture(t)
	manifestPath := filepath.Join(filepath.Dir(binary), manifestFile)
	data, err := os.ReadFile("../plugin/community/approvals/testdata/fixture/marmot-plugin.yaml")
	require.NoError(t, err)
	writeFile(t, manifestPath, string(data))

	body, err := json.Marshal(devRequest{Pipeline: "warehouse-dev", Config: plugin.RawPluginConfig{}})
	require.NoError(t, err)
	resp := devInContainer(context.Background(), bytes.NewReader(body), devOptions{binary: binary, manifest: manifestPath})
	require.Empty(t, resp.Error)
	require.NotNil(t, resp.Result)
	require.Len(t, resp.Result.Assets, 1)

	resp = devInContainer(context.Background(), strings.NewReader("not json"), devOptions{binary: binary, manifest: manifestPath})
	assert.Contains(t, resp.Error, "reading the run")
}
