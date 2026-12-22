//go:build (linux && (amd64 || arm64)) || darwin

package approvals_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"

	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/internal/plugin/sigstore/sigstoretest"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// TestMain lets the test binary stand in for the Marmot binary as the launcher of a confined plugin.
func TestMain(m *testing.M) {
	if sandbox.IsLauncher(os.Args) {
		sandbox.RunLauncher()
	}
	os.Exit(m.Run())
}

const (
	sourceRepo   = "kelp-data/marmot-plugin-warehouse"
	ownerID      = "4411"
	repositoryID = "812345"
	pluginID     = "kelp-data/warehouse"
)

var (
	fixtureOnce   sync.Once
	fixtureBinary []byte
	fixtureErr    error
)

// fixture builds the test plugin once per test binary and returns its bytes, skipping where nothing can sandbox it.
func fixture(t *testing.T) []byte {
	t.Helper()
	if status := sandbox.Probe(); status.Level == sandbox.LevelUnavailable {
		t.Skipf("no sandbox on this machine: %s", status.Reason)
	}
	fixtureOnce.Do(func() {
		dir, err := os.MkdirTemp("", "marmot-community-fixture")
		if err != nil {
			fixtureErr = err
			return
		}
		// The tests install it from its bytes, so the built file is not needed again.
		defer func() { _ = os.RemoveAll(dir) }()
		path := filepath.Join(dir, "fixture")
		cmd := exec.Command("go", "build", "-o", path, ".")
		cmd.Dir = "testdata/fixture"
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			fixtureErr = &buildError{err: err, out: string(out)}
			return
		}
		fixtureBinary, fixtureErr = os.ReadFile(path)
	})
	require.NoError(t, fixtureErr)
	return fixtureBinary
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string {
	return "building the fixture plugin: " + e.err.Error() + "\n" + e.out
}

// manifestYAML is the fixture's own marmot-plugin.yaml.
func manifestYAML(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/fixture/marmot-plugin.yaml")
	require.NoError(t, err)
	return string(data)
}

// fixturePermissions are the permissions the fixture declares.
func fixturePermissions(t *testing.T) pluginsdk.Permissions {
	t.Helper()
	m, err := pluginsdk.ParseManifest([]byte(manifestYAML(t)))
	require.NoError(t, err)
	return m.Permissions
}

// env is a registry, a private Sigstore and a database with a manager on top.
type env struct {
	t         *testing.T
	host      string
	authority *sigstoretest.Authority
	registry  *plugin.Registry
	settings  config.CommunityPluginsConfig
	cfg       approvals.Config
}

func newEnv(t *testing.T) *env {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	e := &env{t: t, host: u.Host, authority: sigstoretest.New(t), registry: plugin.NewRegistry()}
	e.settings = config.CommunityPluginsConfig{Enabled: true, AllowPrivateHosts: true, RegistryURL: "https://registry.invalid"}
	e.settings.Sandbox.Minimum = "restricted"
	e.cfg = approvals.Config{
		DB:          pgtest.TempDB(t),
		CacheDir:    t.TempDir(),
		PlainHTTP:   true,
		TrustedRoot: e.authority.TrustedRoot(t),
		Registry:    e.registry,
	}
	return e
}

func (e *env) manager() *approvals.Manager {
	cfg := e.cfg
	cfg.Settings = e.settings
	return approvals.New(cfg)
}

// image is one pushed version of the fixture.
type image struct {
	ref    string
	digest string
}

// push publishes the fixture binary as version, with manifest as its marmot-plugin.yaml annotation, and signs it as signer unless signer is nil.
func (e *env) push(version, manifest string, signer *sigstoretest.Signer) image {
	t := e.t
	t.Helper()
	ctx := context.Background()
	repo, err := remote.NewRepository(e.host + "/kelp-data/marmot-plugin-warehouse")
	require.NoError(t, err)
	repo.PlainHTTP = true

	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, err = w.Write(fixture(t))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	layer := content.NewDescriptorFromBytes(install.LayerMediaType, gz.Bytes())
	require.NoError(t, repo.Push(ctx, layer, bytes.NewReader(gz.Bytes())))
	platformManifest, err := oras.PackManifest(ctx, repo, oras.PackManifestVersion1_1, install.ArtifactType, oras.PackManifestOptions{Layers: []ocispec.Descriptor{layer}})
	require.NoError(t, err)
	platformManifest.Platform = &ocispec.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH}

	index := ocispec.Index{
		MediaType:   ocispec.MediaTypeImageIndex,
		Manifests:   []ocispec.Descriptor{platformManifest},
		Annotations: map[string]string{ocispec.AnnotationVersion: version, approvals.AnnotationManifest: manifest},
	}
	index.SchemaVersion = 2
	data, err := jsonMarshal(index)
	require.NoError(t, err)
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, data)
	require.NoError(t, repo.PushReference(ctx, desc, bytes.NewReader(data), "v"+version))

	if signer != nil {
		sigstoretest.Attach(t, repo, desc, e.authority.Bundle(t, desc.Digest.String(), version, *signer))
	}
	return image{ref: e.host + "/kelp-data/marmot-plugin-warehouse:v" + version, digest: desc.Digest.String()}
}

func goodSigner() *sigstoretest.Signer {
	return &sigstoretest.Signer{Repository: sourceRepo, OwnerID: ownerID, RepositoryID: repositoryID}
}

type recorderStub struct{}

func (recorderStub) RecordSearchQuery(context.Context, string, string)               {}
func (recorderStub) RecordAssetView(context.Context, string, string, string, string) {}
func (recorderStub) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (recorderStub) WrapDBQuery(_ context.Context, _ string, fn func() error) error {
	return fn()
}
func (recorderStub) RecordCustomMetrics(context.Context, []metrics.Metric) error { return nil }

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
