// Package check inspects a released community plugin image the way the plugin registry and Marmot will, without running anything it contains: its marmot-plugin.yaml, its signature and the permissions each binary embeds. Every problem has a stable code, what failed and how to fix it, so a release workflow, the registry and an author all see the same words.
package check

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sigstore/sigstore-go/pkg/root"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/sigstore"
)

// The three checks a report gives a result for.
const (
	CheckManifest    = "manifest"
	CheckSignature   = "signature"
	CheckPermissions = "permissions"
)

// Results of a check.
const (
	Pass = "pass"
	Fail = "fail"
	// Skipped is a check that could not run because an earlier one failed.
	Skipped = "skipped"
)

// Problem codes. They are stable: the registry, release workflows and docs refer to them.
const (
	CodeImageUnavailable    = "image-unavailable"
	CodeImageInvalid        = "image-invalid"
	CodeVersionMissing      = "version-missing"
	CodeVersionInvalid      = "version-invalid"
	CodeVersionTag          = "version-tag"
	CodeManifestMissing     = "manifest-missing"
	CodeManifestInvalid     = "manifest-invalid"
	CodeManifestName        = "manifest-name"
	CodeManifestDiffers     = "manifest-differs"
	CodeSignatureMissing    = "signature-missing"
	CodeSignatureFormat     = "signature-format"
	CodeSignatureIdentity   = "signature-identity"
	CodeSignatureRepoID     = "signature-repository-id"
	CodeSignatureInvalid    = "signature-invalid"
	CodeArtifactLayout      = "artifact-layout"
	CodeArtifactTooLarge    = "artifact-too-large"
	CodePermissionsMismatch = "permissions-mismatch"
)

// Warning codes: worth a second look, never a failure.
const (
	CodeNameLookalike    = "name-lookalike"
	CodeNameReserved     = "name-reserved"
	CodePlatformMissing  = "platform-missing"
	CodeResourcesUnshown = "resources-unshown"
)

// Platforms are the platforms a community plugin is released for; a missing one is a warning, since Marmot on it cannot install the plugin.
var Platforms = []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"}

// DefaultMaxBinaryBytes is the largest binary the check accepts unless told otherwise, the same as Marmot's default.
const DefaultMaxBinaryBytes = install.DefaultMaxBinaryBytes

const (
	maxIndexBytes     = 4 << 20
	maxManifestBytes  = 1 << 20
	maxPlatformImages = 16
)

// reservedWords may not appear in a community plugin's name or display name without a warning, since they read as an endorsement the plugin does not have.
var reservedWords = []string{"official", "verified", "marmot"}

var (
	versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)
	wordPattern    = regexp.MustCompile(`[a-z0-9]+`)
)

// Options say whose plugin to expect and how to reach it.
type Options struct {
	// Repository is the GitHub repository whose release workflow must have signed the image, "<owner>/<repo>".
	Repository string
	// Workflow is the workflow file that must have signed it; empty accepts any file in .github/workflows.
	Workflow string
	// OwnerID and RepositoryID are GitHub's numeric IDs the signature must carry; empty accepts any.
	OwnerID      string
	RepositoryID string
	// Manifest is marmot-plugin.yaml as the repository holds it at the release tag; when set, the image must carry the same.
	Manifest []byte
	// TrustedRoot is what signatures are checked against; nil takes the public Sigstore instance's.
	TrustedRoot root.TrustedMaterial
	// MaxBinaryBytes caps each binary, compressed and as built; zero takes DefaultMaxBinaryBytes.
	MaxBinaryBytes int64
	// Repo reads the image; nil opens the repository the reference names.
	Repo registry.Repository
	// PlainHTTP talks to the registry without TLS, for a registry on this machine.
	PlainHTTP bool
}

// Problem is one thing that is wrong, with a stable code, what failed and how to fix it.
type Problem struct {
	Code    string `json:"code"`
	Check   string `json:"check,omitempty"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// String is the problem as one line: code, what failed and the fix.
func (p Problem) String() string {
	return p.Code + ": " + p.Message + " " + p.Fix
}

// Platform is one binary the image carries.
type Platform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Digest       string `json:"digest"`
	// Size is the compressed size of the binary layer.
	Size int64 `json:"size"`
}

// Signature is what a valid signature proved.
type Signature struct {
	Workflow               string `json:"workflow"`
	OwnerID                string `json:"owner_id"`
	RepositoryID           string `json:"repository_id"`
	SubjectAlternativeName string `json:"subject_alternative_name"`
}

// Report is the result of checking one image.
type Report struct {
	Reference   string `json:"reference"`
	Repository  string `json:"repository"`
	OCI         string `json:"oci"`
	Digest      string `json:"digest,omitempty"`
	Version     string `json:"version,omitempty"`
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
	// MarmotVersion is the Marmot releases the plugin says it works with.
	MarmotVersion string                 `json:"marmot_version,omitempty"`
	Manifest      string                 `json:"manifest,omitempty"`
	Permissions   *pluginsdk.Permissions `json:"permissions,omitempty"`
	Signature     *Signature             `json:"signature,omitempty"`
	Platforms     []Platform             `json:"platforms"`
	// Checks holds pass, fail or skipped for the manifest, signature and permissions checks.
	Checks   map[string]string `json:"checks"`
	Problems []Problem         `json:"problems"`
	Warnings []Problem         `json:"warnings"`
	// OK is true when every check passed; warnings do not change it.
	OK bool `json:"ok"`
}

func (r *Report) fail(check, code, message, fix string) {
	r.Problems = append(r.Problems, Problem{Code: code, Check: check, Message: message, Fix: fix})
	r.Checks[check] = Fail
}

func (r *Report) warn(code, message, fix string) {
	r.Warnings = append(r.Warnings, Problem{Code: code, Message: message, Fix: fix})
}

// ErrUsage is returned, wrapped, when the reference or options cannot be checked at all; a report is never returned with it.
var ErrUsage = errors.New("cannot check")

// Run checks the image ref, an image reference such as ghcr.io/<owner>/<repo>:v1.0.0 or @sha256:<digest>. Problems with the image are in the report; an error means it could not be checked at all.
func Run(ctx context.Context, ref string, opts Options) (*Report, error) {
	repoName, err := approvals.ParseIdentity(opts.Repository)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUsage, err)
	}
	parsed, err := registry.ParseReference(strings.TrimSpace(ref))
	if err != nil || parsed.Reference == "" {
		return nil, fmt.Errorf("%w: %q is not an image reference such as ghcr.io/<owner>/<repo>:v1.0.0", ErrUsage, ref)
	}
	report := &Report{
		Reference:  ref,
		Repository: repoName,
		OCI:        parsed.Registry + "/" + parsed.Repository,
		Platforms:  []Platform{},
		Checks:     map[string]string{CheckManifest: Skipped, CheckSignature: Skipped, CheckPermissions: Skipped},
		Problems:   []Problem{},
		Warnings:   []Problem{},
	}
	repo := opts.Repo
	if repo == nil {
		if repo, err = install.Repository(report.OCI, opts.PlainHTTP); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUsage, err)
		}
	}
	trusted := opts.TrustedRoot
	if trusted == nil {
		if trusted, err = sigstore.TrustedRoot(""); err != nil {
			return nil, err
		}
	}
	verifier, err := sigstore.NewVerifier(trusted)
	if err != nil {
		return nil, err
	}

	index, ok := readIndex(ctx, repo, parsed.Reference, report)
	if ok {
		manifest := checkManifest(report, parsed.Reference, index, repoName, opts.Manifest)
		if checkSignature(ctx, report, repo, verifier, repoName, opts) && manifest != nil {
			checkBinaries(ctx, report, repo, index, opts.MaxBinaryBytes)
		}
	}
	report.OK = len(report.Problems) == 0
	return report, nil
}

// readIndex fetches the image index ref names.
func readIndex(ctx context.Context, repo registry.Repository, reference string, report *Report) (*ocispec.Index, bool) {
	desc, err := repo.Resolve(ctx, reference)
	if err != nil {
		report.fail(CheckManifest, CodeImageUnavailable, fmt.Sprintf("Could not read %s:%s: %v.", report.OCI, reference, err), "Check the image was pushed and can be pulled without signing in (on GHCR, make the package public).")
		return nil, false
	}
	report.Digest = desc.Digest.String()
	if desc.MediaType != ocispec.MediaTypeImageIndex {
		report.fail(CheckManifest, CodeImageInvalid, fmt.Sprintf("%s is a %s, not an OCI image index.", reference, desc.MediaType), "Release with the plugin release action, which pushes one image index over a binary per platform.")
		return nil, false
	}
	if desc.Size > maxIndexBytes {
		report.fail(CheckManifest, CodeImageInvalid, fmt.Sprintf("The image index is %d bytes, far more than a plugin's needs.", desc.Size), "Release with the plugin release action.")
		return nil, false
	}
	data, err := content.FetchAll(ctx, repo, desc)
	if err != nil {
		report.fail(CheckManifest, CodeImageUnavailable, fmt.Sprintf("Could not read the image index: %v.", err), "Try again; if it persists, push the release again.")
		return nil, false
	}
	var index ocispec.Index
	if err := json.Unmarshal(data, &index); err != nil {
		report.fail(CheckManifest, CodeImageInvalid, fmt.Sprintf("The image index is not valid JSON: %v.", err), "Release with the plugin release action.")
		return nil, false
	}
	return &index, true
}

// checkManifest checks the version and marmot-plugin.yaml the index carries and returns the parsed manifest, or nil when it is unusable.
func checkManifest(report *Report, reference string, index *ocispec.Index, repoName string, fromRepo []byte) *pluginsdk.Manifest {
	report.Checks[CheckManifest] = Pass
	version := strings.TrimPrefix(index.Annotations[ocispec.AnnotationVersion], "v")
	switch {
	case version == "":
		report.fail(CheckManifest, CodeVersionMissing, "The image index has no "+ocispec.AnnotationVersion+" annotation.", "Release with the plugin release action, which sets it from the tag.")
	case !versionPattern.MatchString(version):
		report.fail(CheckManifest, CodeVersionInvalid, fmt.Sprintf("The image says it is version %q, which is not a version such as 1.2.0.", version), "Tag releases v<major>.<minor>.<patch>, such as v0.1.0.")
	default:
		report.Version = version
		if strings.HasPrefix(reference, "v") && strings.TrimPrefix(reference, "v") != version {
			report.fail(CheckManifest, CodeVersionTag, fmt.Sprintf("The image tagged %s says it is version %s.", reference, version), "Push each release under its own tag, v<version>, and never move a tag.")
		}
	}

	text := index.Annotations[approvals.AnnotationManifest]
	if text == "" {
		report.fail(CheckManifest, CodeManifestMissing, "The image index has no "+approvals.AnnotationManifest+" annotation, so its permissions cannot be shown before it is installed.", "Add marmot-plugin.yaml to the repository and release with the plugin release action, which copies it into the image.")
		return nil
	}
	report.Manifest = text
	manifest, resourcesSetAside, err := approvals.ParseManifest(text)
	if err != nil {
		report.fail(CheckManifest, CodeManifestInvalid, fmt.Sprintf("The marmot-plugin.yaml the image carries is not valid: %v.", err), "Fix marmot-plugin.yaml and release a new version.")
		return nil
	}
	if resourcesSetAside {
		report.warn(CodeResourcesUnshown, "marmot-plugin.yaml declares resources, which this version of Marmot cannot show.", "Nothing to do; older Marmots run the plugin under the operator's limits.")
	}
	report.Name = manifest.Name
	report.DisplayName = manifest.DisplayName
	report.Description = manifest.Description
	report.MarmotVersion = manifest.MarmotVersion
	permissions := manifest.Permissions
	report.Permissions = &permissions

	owner, _, _ := strings.Cut(repoName, "/")
	if err := plugin.ValidateID(strings.ToLower(owner) + "/" + manifest.Name); err != nil {
		report.fail(CheckManifest, CodeManifestName, fmt.Sprintf("The name %q in marmot-plugin.yaml cannot be a plugin name: %v.", manifest.Name, err), "Use 2 to 39 lower-case letters, digits and hyphens, starting with a letter or digit.")
	}
	if len(fromRepo) > 0 && !sameManifest(fromRepo, text) {
		report.fail(CheckManifest, CodeManifestDiffers, "The marmot-plugin.yaml the image carries is not the one in the repository at this release.", "Release from the tagged commit with the plugin release action, so the image carries the repository's marmot-plugin.yaml.")
	}

	if core := approvals.Lookalike(manifest.Name); core != "" {
		report.warn(CodeNameLookalike, fmt.Sprintf("The name %s is one letter away from the built-in plugin %s.", manifest.Name, core), "If this is not meant to stand in for "+core+", choose a name people will not mistake for it; the registry and Marmot show this warning to anyone installing it.")
	}
	for _, word := range reservedIn(manifest.Name + " " + manifest.DisplayName) {
		report.warn(CodeNameReserved, fmt.Sprintf("The name or display name contains %q, which reads as an endorsement community plugins do not have.", word), "Remove the word from name and display_name in marmot-plugin.yaml; the registry and Marmot show this warning to anyone installing it.")
	}
	return manifest
}

// sameManifest reports whether two manifests say the same thing: the same bytes, or the same parsed content.
func sameManifest(a []byte, b string) bool {
	if bytes.Equal(bytes.TrimSpace(a), []byte(strings.TrimSpace(b))) {
		return true
	}
	ma, _, errA := approvals.ParseManifest(string(a))
	mb, _, errB := approvals.ParseManifest(b)
	return errA == nil && errB == nil && reflect.DeepEqual(ma, mb)
}

// reservedIn returns the reserved words text contains as words.
func reservedIn(text string) []string {
	words := wordPattern.FindAllString(strings.ToLower(text), -1)
	var found []string
	for _, w := range reservedWords {
		if slices.Contains(words, w) && !slices.Contains(found, w) {
			found = append(found, w)
		}
	}
	return found
}

// checkSignature checks the signature stored beside the index and reports whether it is valid.
func checkSignature(ctx context.Context, report *Report, repo registry.Repository, verifier *sigstore.Verifier, repoName string, opts Options) bool {
	if report.Version == "" {
		return false
	}
	bundles, err := sigstore.FetchBundles(ctx, repo, report.Digest)
	if err != nil {
		if errors.Is(err, sigstore.ErrUnsigned) {
			report.fail(CheckSignature, CodeSignatureMissing, "The image has no Sigstore signature stored beside it.", "Sign the image index keyless with cosign v3 in the release workflow; the plugin release action does this.")
		} else {
			report.fail(CheckSignature, CodeImageUnavailable, fmt.Sprintf("Could not read the image's signatures: %v.", err), "Try again; if it persists, check the registry keeps OCI referrers or their sha256-<digest> tag.")
		}
		return false
	}
	identity := sigstore.Identity{Repository: repoName, Workflow: opts.Workflow, OwnerID: opts.OwnerID, RepositoryID: opts.RepositoryID}
	var lastErr error
	var last []byte
	for _, data := range bundles {
		verified, err := verifier.VerifyBundle(data, report.Digest, report.Version, identity)
		if err == nil {
			report.Signature = &Signature{Workflow: verified.Workflow, OwnerID: verified.OwnerID, RepositoryID: verified.RepositoryID, SubjectAlternativeName: verified.SubjectAlternativeName}
			report.Checks[CheckSignature] = Pass
			return true
		}
		lastErr, last = err, data
	}
	code, message, fix := diagnose(last, lastErr, report.Version, identity)
	report.fail(CheckSignature, code, message, fix)
	return false
}

// diagnose explains why a signature was refused, from what its bundle claims.
func diagnose(data []byte, err error, version string, want sigstore.Identity) (code, message, fix string) {
	tagFix := fmt.Sprintf("Release from a tag such as v%s, with the workflow in %s.", version, want.Repository)
	claimed, describeErr := sigstore.Describe(data)
	if describeErr != nil {
		return CodeSignatureFormat, "The signature bundle cannot be read.", "Sign with cosign v3, which the plugin release action pins."
	}
	if !claimed.Current {
		return CodeSignatureFormat, fmt.Sprintf("The signature is a %s bundle, an older format than cosign v3 writes.", claimed.BundleVersion), "Sign with cosign v3, which the plugin release action pins."
	}
	if claimed.Issuer != "" && claimed.Issuer != sigstore.GitHubIssuer {
		return CodeSignatureIdentity, fmt.Sprintf("Signed by an identity from %s, not by GitHub Actions.", claimed.Issuer), "Sign in the repository's release workflow on GitHub Actions, keyless."
	}
	if repo := claimed.Repository(); repo != "" && !strings.EqualFold(repo, want.Repository) {
		return CodeSignatureIdentity, fmt.Sprintf("Signed by a workflow of %s, not of %s.", repo, want.Repository), "Release from the plugin's own repository, or check the repository named is the one that releases it."
	}
	if ref := claimed.Ref(); ref != "" && !strings.HasPrefix(ref, "refs/tags/") {
		return CodeSignatureIdentity, fmt.Sprintf("Signed by a workflow on %s.", ref), tagFix
	}
	if ref := claimed.Ref(); ref != "" && ref != "refs/tags/v"+version {
		return CodeSignatureIdentity, fmt.Sprintf("Signed while building %s, but the image says it is version %s.", ref, version), fmt.Sprintf("Tag the release v%s and release from that tag only.", version)
	}
	if want.Workflow != "" && claimed.Workflow() != "" && claimed.Workflow() != want.Workflow {
		return CodeSignatureIdentity, fmt.Sprintf("Signed by the workflow %s, not %s.", claimed.Workflow(), want.Workflow), "Release with the workflow the registry listing records, or ask for the listing to be updated."
	}
	if want.RepositoryID != "" && claimed.RepositoryID != "" && claimed.RepositoryID != want.RepositoryID {
		return CodeSignatureRepoID, fmt.Sprintf("Signed by the repository with ID %s, but %s has ID %s.", claimed.RepositoryID, want.Repository, want.RepositoryID), "A repository that was deleted and recreated is a different publisher: release from the original repository."
	}
	if want.OwnerID != "" && claimed.OwnerID != "" && claimed.OwnerID != want.OwnerID {
		return CodeSignatureRepoID, fmt.Sprintf("Signed by the account with ID %s, but %s belongs to ID %s.", claimed.OwnerID, want.Repository, want.OwnerID), "A repository that moved to another owner is a different publisher: release from the original owner's repository."
	}
	if claimed.PredicateType != "" && claimed.PredicateType != sigstore.CosignSignPredicate {
		return CodeSignatureFormat, fmt.Sprintf("The signature is a %s attestation, not a cosign image signature.", claimed.PredicateType), "Sign the image index with cosign sign (v3), which the plugin release action does."
	}
	return CodeSignatureInvalid, fmt.Sprintf("The signature does not verify: %v.", err), "Sign the image index again with cosign v3 from the release workflow; if it persists, report it."
}

// checkBinaries checks every platform's binary: the layout Marmot installs from, the size cap, and that the binary embeds the marmot-plugin.yaml the index carries.
func checkBinaries(ctx context.Context, report *Report, repo registry.Repository, index *ocispec.Index, maxBytes int64) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBinaryBytes
	}
	report.Checks[CheckPermissions] = Pass
	if len(index.Manifests) == 0 || len(index.Manifests) > maxPlatformImages {
		report.fail(CheckPermissions, CodeArtifactLayout, fmt.Sprintf("The image index lists %d platform images.", len(index.Manifests)), "Release with the plugin release action, which pushes one image per platform.")
		return
	}
	want := []byte(report.Manifest)
	seen := map[string]bool{}
	for _, desc := range index.Manifests {
		if desc.Platform == nil {
			report.fail(CheckPermissions, CodeArtifactLayout, fmt.Sprintf("The image index lists %s without a platform.", desc.Digest), "Release with the plugin release action, which names each binary's platform.")
			continue
		}
		platform := desc.Platform.OS + "/" + desc.Platform.Architecture
		seen[platform] = true
		layer, problem := platformLayer(ctx, repo, desc)
		if problem != "" {
			report.fail(CheckPermissions, CodeArtifactLayout, fmt.Sprintf("The %s image: %s.", platform, problem), "Release with the plugin release action, which pushes the layout Marmot installs from.")
			continue
		}
		report.Platforms = append(report.Platforms, Platform{OS: desc.Platform.OS, Architecture: desc.Platform.Architecture, Digest: desc.Digest.String(), Size: layer.Size})
		if layer.Size > maxBytes {
			report.fail(CheckPermissions, CodeArtifactTooLarge, fmt.Sprintf("The %s binary is %d bytes compressed, above the %d allowed.", platform, layer.Size, maxBytes), "Make the binary smaller: build with -trimpath -ldflags=\"-s -w\" and drop unused dependencies.")
			continue
		}
		binary, err := fetchBinary(ctx, repo, layer, maxBytes)
		if errors.Is(err, install.ErrTooLarge) {
			report.fail(CheckPermissions, CodeArtifactTooLarge, fmt.Sprintf("The %s binary is more than %d bytes once decompressed.", platform, maxBytes), "Make the binary smaller: build with -trimpath -ldflags=\"-s -w\" and drop unused dependencies.")
			continue
		}
		if err != nil {
			report.fail(CheckPermissions, CodeArtifactLayout, fmt.Sprintf("Could not read the %s binary: %v.", platform, err), "Release with the plugin release action, which gzips each binary.")
			continue
		}
		if !bytes.Contains(binary, want) {
			report.fail(CheckPermissions, CodePermissionsMismatch, fmt.Sprintf("The %s binary does not embed the marmot-plugin.yaml the image carries, so the permissions shown would not be the ones it declares.", platform), "Embed marmot-plugin.yaml with go:embed, pass it to pluginsdk.Serve as Manifest, and build and annotate from the same file; the plugin release action does both.")
		}
	}
	for _, platform := range Platforms {
		if !seen[platform] {
			report.warn(CodePlatformMissing, "There is no "+platform+" binary, so Marmot on "+platform+" cannot install the plugin.", "Build for "+strings.Join(Platforms, ", ")+"; the plugin release action does.")
		}
	}
}

// platformLayer fetches a platform manifest and returns its binary layer, or what is wrong with it.
func platformLayer(ctx context.Context, repo registry.Repository, desc ocispec.Descriptor) (ocispec.Descriptor, string) {
	if desc.Size > maxManifestBytes {
		return ocispec.Descriptor{}, fmt.Sprintf("its manifest is %d bytes", desc.Size)
	}
	data, err := content.FetchAll(ctx, repo, desc)
	if err != nil {
		return ocispec.Descriptor{}, fmt.Sprintf("its manifest could not be read (%v)", err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return ocispec.Descriptor{}, "its manifest is not valid JSON"
	}
	var layers []ocispec.Descriptor
	for _, layer := range manifest.Layers {
		if layer.MediaType == install.LayerMediaType || layer.MediaType == install.ArtifactType {
			layers = append(layers, layer)
		}
	}
	if len(layers) != 1 {
		return ocispec.Descriptor{}, fmt.Sprintf("it has %d layers of type %s, not one", len(layers), install.LayerMediaType)
	}
	if err := layers[0].Digest.Validate(); err != nil || layers[0].Digest.Algorithm() != digest.SHA256 {
		return ocispec.Descriptor{}, "its layer has no sha256 digest"
	}
	return layers[0], ""
}

// fetchBinary reads a binary layer, decompressed, refusing more than maxBytes either way.
func fetchBinary(ctx context.Context, repo registry.Repository, layer ocispec.Descriptor, maxBytes int64) ([]byte, error) {
	blob, err := content.FetchAll(ctx, repo, layer)
	if err != nil {
		return nil, err
	}
	var r io.Reader = bytes.NewReader(blob)
	if strings.HasSuffix(layer.MediaType, "+gzip") {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("decompressing: %w", err)
		}
		defer gz.Close()
		r = gz
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("decompressing: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, install.ErrTooLarge
	}
	return data, nil
}
