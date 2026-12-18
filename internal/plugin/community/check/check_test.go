package check_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"

	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/community/check"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sigstore/sigstoretest"
)

const (
	sourceRepo   = "kelp-data/marmot-plugin-warehouse"
	ownerID      = "4411"
	repositoryID = "812345"
)

const manifest = `schema_version: 1
name: warehouse
display_name: Warehouse
description: Catalogs the tables of a warehouse
marmot_version: ">=0.16.0"
permissions:
  network:
    - host: api.warehouse.example
      port: 443
`

// image describes one version to push: what each binary embeds, how large it is and who signs it.
type image struct {
	version   string
	tag       string
	manifest  string
	embedded  string
	platforms []string
	padding   int
	signer    *sigstoretest.Signer
}

type env struct {
	t         *testing.T
	host      string
	repo      *remote.Repository
	authority *sigstoretest.Authority
}

func newEnv(t *testing.T) *env {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	repo, err := remote.NewRepository(u.Host + "/kelp-data/marmot-plugin-warehouse")
	require.NoError(t, err)
	repo.PlainHTTP = true
	return &env{t: t, host: u.Host, repo: repo, authority: sigstoretest.New(t)}
}

func goodSigner() *sigstoretest.Signer {
	return &sigstoretest.Signer{Repository: sourceRepo, OwnerID: ownerID, RepositoryID: repositoryID}
}

func good() image {
	return image{version: "0.2.0", manifest: manifest, embedded: manifest, platforms: check.Platforms, signer: goodSigner()}
}

// push publishes img as the release action does and returns its reference.
func (e *env) push(img image) string {
	t := e.t
	t.Helper()
	ctx := context.Background()
	var manifests []ocispec.Descriptor
	for _, platform := range img.platforms {
		binary := append([]byte("\x7fELF fake plugin "+platform+"\n"), []byte(img.embedded)...)
		binary = append(binary, bytes.Repeat([]byte{0}, img.padding)...)
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		_, err := w.Write(binary)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		layer := content.NewDescriptorFromBytes(install.LayerMediaType, gz.Bytes())
		require.NoError(t, e.repo.Push(ctx, layer, bytes.NewReader(gz.Bytes())))
		desc, err := oras.PackManifest(ctx, e.repo, oras.PackManifestVersion1_1, install.ArtifactType, oras.PackManifestOptions{Layers: []ocispec.Descriptor{layer}})
		require.NoError(t, err)
		os, arch, _ := cut(platform)
		desc.Platform = &ocispec.Platform{OS: os, Architecture: arch}
		manifests = append(manifests, desc)
	}
	annotations := map[string]string{ocispec.AnnotationVersion: img.version}
	if img.manifest != "" {
		annotations[approvals.AnnotationManifest] = img.manifest
	}
	index := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex, Manifests: manifests, Annotations: annotations}
	index.SchemaVersion = 2
	data, err := json.Marshal(index)
	require.NoError(t, err)
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, data)
	tag := img.tag
	if tag == "" {
		tag = "v" + img.version
	}
	require.NoError(t, e.repo.PushReference(ctx, desc, bytes.NewReader(data), tag))
	if img.signer != nil {
		sigstoretest.Attach(t, e.repo, desc, e.authority.Bundle(t, desc.Digest.String(), img.version, *img.signer))
	}
	return e.host + "/kelp-data/marmot-plugin-warehouse:" + tag
}

func cut(platform string) (string, string, bool) {
	for i := range platform {
		if platform[i] == '/' {
			return platform[:i], platform[i+1:], true
		}
	}
	return platform, "", false
}

func (e *env) options() check.Options {
	return check.Options{Repository: sourceRepo, OwnerID: ownerID, RepositoryID: repositoryID, TrustedRoot: e.authority.TrustedRoot(e.t), Repo: e.repo}
}

func (e *env) run(ref string, opts check.Options) *check.Report {
	e.t.Helper()
	report, err := check.Run(context.Background(), ref, opts)
	require.NoError(e.t, err)
	return report
}

func codes(problems []check.Problem) []string {
	out := []string{}
	for _, p := range problems {
		out = append(out, p.Code)
	}
	return out
}

func TestRunPassesARelease(t *testing.T) {
	e := newEnv(t)
	ref := e.push(good())
	opts := e.options()
	opts.Workflow = ".github/workflows/release.yml"
	opts.Manifest = []byte(manifest)
	report := e.run(ref, opts)
	assert.True(t, report.OK, "problems: %v", report.Problems)
	assert.Equal(t, map[string]string{check.CheckManifest: check.Pass, check.CheckSignature: check.Pass, check.CheckPermissions: check.Pass}, report.Checks)
	assert.Equal(t, "0.2.0", report.Version)
	assert.Equal(t, "warehouse", report.Name)
	assert.Equal(t, ">=0.16.0", report.MarmotVersion)
	require.NotNil(t, report.Signature)
	assert.Equal(t, ".github/workflows/release.yml", report.Signature.Workflow)
	assert.Equal(t, repositoryID, report.Signature.RepositoryID)
	assert.Len(t, report.Platforms, 4)
	assert.Empty(t, report.Warnings)
	require.NotNil(t, report.Permissions)
	assert.Equal(t, "api.warehouse.example", report.Permissions.Network[0].Host)
}

func TestRunRefuses(t *testing.T) {
	branch := goodSigner()
	branch.Ref = "refs/heads/main"
	otherRepo := goodSigner()
	otherRepo.Repository = "someone-else/marmot-plugin-warehouse"
	otherRepoID := goodSigner()
	otherRepoID.RepositoryID = "999"
	otherWorkflow := goodSigner()
	otherWorkflow.Workflow = ".github/workflows/nightly.yml"
	otherIssuer := goodSigner()
	otherIssuer.Issuer = "https://accounts.example.com"
	attestation := goodSigner()
	attestation.PredicateType = "https://slsa.dev/provenance/v1"
	otherTag := goodSigner()
	otherTag.Ref = "refs/tags/v9.9.9"

	cases := []struct {
		name    string
		img     func() image
		opts    func(*check.Options)
		code    string
		check   string
		message string
	}{
		{name: "unsigned", img: func() image { i := good(); i.signer = nil; return i }, code: check.CodeSignatureMissing, check: check.CheckSignature},
		{name: "a signature from a branch", img: func() image { i := good(); i.signer = branch; return i }, code: check.CodeSignatureIdentity, check: check.CheckSignature, message: "Signed by a workflow on refs/heads/main."},
		{name: "a signature from another tag", img: func() image { i := good(); i.signer = otherTag; return i }, code: check.CodeSignatureIdentity, check: check.CheckSignature, message: "Signed while building refs/tags/v9.9.9"},
		{name: "a signature from another repository (wrong SAN)", img: func() image { i := good(); i.signer = otherRepo; return i }, code: check.CodeSignatureIdentity, check: check.CheckSignature, message: "Signed by a workflow of someone-else/marmot-plugin-warehouse"},
		{name: "a signature from another workflow", img: func() image { i := good(); i.signer = otherWorkflow; return i }, opts: func(o *check.Options) { o.Workflow = ".github/workflows/release.yml" }, code: check.CodeSignatureIdentity, check: check.CheckSignature, message: "Signed by the workflow .github/workflows/nightly.yml"},
		{name: "a recreated repository (other repository ID)", img: func() image { i := good(); i.signer = otherRepoID; return i }, code: check.CodeSignatureRepoID, check: check.CheckSignature, message: "repository with ID 999"},
		{name: "another issuer", img: func() image { i := good(); i.signer = otherIssuer; return i }, code: check.CodeSignatureIdentity, check: check.CheckSignature, message: "not by GitHub Actions"},
		{name: "another predicate", img: func() image { i := good(); i.signer = attestation; return i }, code: check.CodeSignatureFormat, check: check.CheckSignature},
		{name: "no manifest annotation", img: func() image { i := good(); i.manifest = ""; return i }, code: check.CodeManifestMissing, check: check.CheckManifest},
		{name: "an invalid manifest", img: func() image { i := good(); i.manifest = "name: [nope"; i.embedded = i.manifest; return i }, code: check.CodeManifestInvalid, check: check.CheckManifest},
		{name: "a binary that embeds another manifest than the annotation", img: func() image {
			i := good()
			i.embedded = "name: warehouse\npermissions: {}\n"
			return i
		}, code: check.CodePermissionsMismatch, check: check.CheckPermissions},
		{name: "a manifest that differs from the repository's", img: good, opts: func(o *check.Options) {
			o.Manifest = []byte(manifest + "    - host: more.example\n      port: 443\n")
		}, code: check.CodeManifestDiffers, check: check.CheckManifest},
		{name: "an oversized binary", img: func() image { i := good(); i.padding = 4096; return i }, opts: func(o *check.Options) { o.MaxBinaryBytes = 2048 }, code: check.CodeArtifactTooLarge, check: check.CheckPermissions},
		{name: "a tag that is not the version", img: func() image { i := good(); i.tag = "v0.3.0"; return i }, code: check.CodeVersionTag, check: check.CheckManifest},
		{name: "a version that is not semver", img: func() image { i := good(); i.version = "latest"; i.tag = "latest"; return i }, code: check.CodeVersionInvalid, check: check.CheckManifest},
		{name: "an owner that cannot be a namespace", img: good, opts: func(o *check.Options) { o.Repository = "kelp-/marmot-plugin-warehouse" }, code: check.CodeManifestName, check: check.CheckManifest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			ref := e.push(tc.img())
			opts := e.options()
			if tc.opts != nil {
				tc.opts(&opts)
			}
			report := e.run(ref, opts)
			assert.False(t, report.OK)
			assert.Contains(t, codes(report.Problems), tc.code)
			assert.Equal(t, check.Fail, report.Checks[tc.check])
			for _, p := range report.Problems {
				assert.NotEmpty(t, p.Message, p.Code)
				assert.NotEmpty(t, p.Fix, p.Code)
				if p.Code == tc.code && tc.message != "" {
					assert.Contains(t, p.Message, tc.message)
				}
			}
		})
	}
}

func TestRunBranchSignatureSaysToReleaseFromATag(t *testing.T) {
	e := newEnv(t)
	img := good()
	img.signer = goodSigner()
	img.signer.Ref = "refs/heads/main"
	report := e.run(e.push(img), e.options())
	require.Len(t, report.Problems, 1)
	assert.Equal(t, "signature-identity: Signed by a workflow on refs/heads/main. Release from a tag such as v0.2.0, with the workflow in kelp-data/marmot-plugin-warehouse.", report.Problems[0].String())
	assert.Equal(t, check.Skipped, report.Checks[check.CheckPermissions])
}

func TestRunWarnsWithoutFailing(t *testing.T) {
	t.Run("a name one letter from a core plugin", func(t *testing.T) {
		e := newEnv(t)
		img := good()
		img.manifest = "schema_version: 1\nname: postgresq\ndisplay_name: PostgreSQL\n"
		img.embedded = img.manifest
		report := e.run(e.push(img), e.options())
		assert.True(t, report.OK, "problems: %v", report.Problems)
		assert.Equal(t, []string{check.CodeNameLookalike}, codes(report.Warnings))
		assert.Contains(t, report.Warnings[0].Message, "postgresql")
	})
	t.Run("reserved words in the display name", func(t *testing.T) {
		e := newEnv(t)
		img := good()
		img.manifest = "schema_version: 1\nname: warehouse\ndisplay_name: Official Marmot Warehouse (verified)\n"
		img.embedded = img.manifest
		report := e.run(e.push(img), e.options())
		assert.True(t, report.OK, "problems: %v", report.Problems)
		assert.Equal(t, []string{check.CodeNameReserved, check.CodeNameReserved, check.CodeNameReserved}, codes(report.Warnings))
	})
	t.Run("a word that only contains a reserved one", func(t *testing.T) {
		e := newEnv(t)
		img := good()
		img.manifest = "schema_version: 1\nname: marmoteer\ndisplay_name: Unofficial tools\n"
		img.embedded = img.manifest
		report := e.run(e.push(img), e.options())
		assert.Empty(t, report.Warnings)
	})
	t.Run("a missing platform", func(t *testing.T) {
		e := newEnv(t)
		img := good()
		img.platforms = []string{"linux/amd64"}
		report := e.run(e.push(img), e.options())
		assert.True(t, report.OK, "problems: %v", report.Problems)
		assert.Equal(t, []string{check.CodePlatformMissing, check.CodePlatformMissing, check.CodePlatformMissing}, codes(report.Warnings))
	})
}

func TestRunImageMissing(t *testing.T) {
	e := newEnv(t)
	report := e.run(e.host+"/kelp-data/marmot-plugin-warehouse:v1.0.0", e.options())
	assert.False(t, report.OK)
	assert.Equal(t, []string{check.CodeImageUnavailable}, codes(report.Problems))
}

func TestRunUsage(t *testing.T) {
	e := newEnv(t)
	opts := e.options()
	opts.Repository = "not a repository"
	_, err := check.Run(context.Background(), e.host+"/x:v1.0.0", opts)
	require.ErrorIs(t, err, check.ErrUsage)
	_, err = check.Run(context.Background(), "::", e.options())
	require.ErrorIs(t, err, check.ErrUsage)
}

func TestReportJSONHasStableFields(t *testing.T) {
	e := newEnv(t)
	img := good()
	img.signer = nil
	data, err := json.Marshal(e.run(e.push(img), e.options()))
	require.NoError(t, err)
	var generic map[string]any
	require.NoError(t, json.Unmarshal(data, &generic))
	for _, key := range []string{"reference", "repository", "oci", "digest", "version", "name", "manifest", "permissions", "platforms", "checks", "problems", "warnings", "ok"} {
		assert.Contains(t, generic, key)
	}
	problem := generic["problems"].([]any)[0].(map[string]any)
	assert.Equal(t, map[string]any{"code": "signature-missing", "check": "signature", "message": problem["message"], "fix": problem["fix"]}, problem)
}
