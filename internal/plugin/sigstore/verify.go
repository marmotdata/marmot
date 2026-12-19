// Package sigstore verifies the keyless signatures community plugins are published with: a cosign v3 bundle stored beside the image as an OCI referrer, signed by a GitHub Actions workflow of the plugin's own repository when it built a release tag.
package sigstore

import (
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry"
)

// GitHubIssuer is the OIDC issuer of GitHub Actions, the only one a community plugin's signature may come from.
const GitHubIssuer = "https://token.actions.githubusercontent.com"

// CosignSignPredicate is the predicate type cosign v3 signs an image with.
const CosignSignPredicate = "https://sigstore.dev/cosign/sign/v1"

// BundleArtifactType is the artifact type of a referrer that holds a Sigstore bundle; cosign v3 writes v0.3.
const BundleArtifactType = "application/vnd.dev.sigstore.bundle.v0.3+json"

// bundleMediaTypePrefix starts the media type of every version of the Sigstore bundle.
const bundleMediaTypePrefix = "application/vnd.dev.sigstore.bundle"

// maxBundleBytes caps one bundle read from a registry.
const maxBundleBytes = 1 << 20

// maxReferrers caps how many signature referrers are tried for one image.
const maxReferrers = 16

//go:embed trusted_root.json
var embeddedTrustedRoot []byte

// TrustedRoot returns the certificate authorities, transparency logs and timestamp authorities signatures are checked against: the public Sigstore instance's, built into Marmot, or those in the file at path when path is not empty, for an air-gapped or private Sigstore.
func TrustedRoot(path string) (root.TrustedMaterial, error) {
	data := embeddedTrustedRoot
	if path != "" {
		var err error
		if data, err = os.ReadFile(path); err != nil {
			return nil, fmt.Errorf("reading the Sigstore trusted root %s (plugins.community.sigstore.trusted_root): %w", path, err)
		}
	}
	trusted, err := root.NewTrustedRootFromJSON(data)
	if err != nil {
		return nil, fmt.Errorf("reading the Sigstore trusted root: %w", err)
	}
	return trusted, nil
}

// Identity is who must have signed a plugin: a workflow of one GitHub repository. OwnerID and RepositoryID are GitHub's numeric IDs, which stay with the account and the repository when either is renamed or deleted and recreated; empty means they are learnt from the signature, which is how a first approval records them.
type Identity struct {
	// Repository is "<owner>/<repo>" as GitHub writes it.
	Repository string
	// Workflow is the workflow file that signs, such as ".github/workflows/release.yml"; empty accepts any file in .github/workflows.
	Workflow     string
	OwnerID      string
	RepositoryID string
}

// Verified is what a valid signature proved.
type Verified struct {
	// Workflow is the workflow file that signed, such as ".github/workflows/release.yml".
	Workflow     string
	OwnerID      string
	RepositoryID string
	// SubjectAlternativeName is the signing workflow's full identity.
	SubjectAlternativeName string
}

// ErrUnsigned is returned, wrapped, when an image has no signature Marmot can read.
var ErrUnsigned = errors.New("no signature")

// ErrInvalid is returned, wrapped, when a signature does not prove what it must.
var ErrInvalid = errors.New("signature not valid")

var (
	repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)
	workflowPattern   = regexp.MustCompile(`^\.github/workflows/[A-Za-z0-9._-]+\.ya?ml$`)
	versionPattern    = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)
	numericPattern    = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// Verifier checks signatures against one trusted root.
type Verifier struct {
	trusted  root.TrustedMaterial
	verifier *verify.Verifier
}

// NewVerifier returns a verifier that demands a transparency log entry and a signed timestamp for every signature, and a certificate transparency proof whenever the trusted root names a certificate transparency log, as the public instance's does.
func NewVerifier(trusted root.TrustedMaterial) (*Verifier, error) {
	options := []verify.VerifierOption{verify.WithTransparencyLog(1), verify.WithSignedTimestamps(1)}
	if len(trusted.CTLogs()) > 0 {
		options = append(options, verify.WithSignedCertificateTimestamps(1))
	}
	v, err := verify.NewVerifier(trusted, options...)
	if err != nil {
		return nil, fmt.Errorf("setting up signature checks: %w", err)
	}
	return &Verifier{trusted: trusted, verifier: v}, nil
}

// VerifyBundle checks one bundle: that it signs exactly digest ("sha256:<hex>") with the cosign sign predicate, that a GitHub Actions workflow of identity's repository signed it while building the tag v<version>, that the repository and its owner have the numeric IDs identity names, and that the signature is in a transparency log and has a signed timestamp.
func (v *Verifier) VerifyBundle(data []byte, digest, version string, identity Identity) (*Verified, error) {
	if !repositoryPattern.MatchString(identity.Repository) {
		return nil, fmt.Errorf("%q is not a GitHub repository, written as <owner>/<repo>", identity.Repository)
	}
	if identity.Workflow != "" && !workflowPattern.MatchString(identity.Workflow) {
		return nil, fmt.Errorf("%q is not a workflow file in .github/workflows", identity.Workflow)
	}
	if !versionPattern.MatchString(version) {
		return nil, fmt.Errorf("%q is not a version such as 1.2.0", version)
	}
	for _, id := range []string{identity.OwnerID, identity.RepositoryID} {
		if id != "" && !numericPattern.MatchString(id) {
			return nil, fmt.Errorf("%q is not a GitHub numeric ID", id)
		}
	}
	hexDigest, ok := strings.CutPrefix(digest, "sha256:")
	raw, err := hex.DecodeString(hexDigest)
	if !ok || err != nil || len(raw) != 32 {
		return nil, fmt.Errorf("%q is not a sha256 digest", digest)
	}

	var b bundle.Bundle
	if err := b.UnmarshalJSON(data); err != nil {
		return nil, fmt.Errorf("%w: reading the signature bundle: %w", ErrInvalid, err)
	}
	if !b.MinVersion("v0.3") {
		return nil, fmt.Errorf("%w: the signature is in an older bundle format; the plugin's author needs to sign with cosign v3", ErrInvalid)
	}

	workflow := `\.github/workflows/[A-Za-z0-9._-]+\.ya?ml`
	if identity.Workflow != "" {
		workflow = regexp.QuoteMeta(identity.Workflow)
	}
	// GitHub treats owner and repository names without regard to case, but not the workflow path or the tag.
	san := `^https://github\.com/(?i:` + regexp.QuoteMeta(identity.Repository) + `)/` + workflow + `@refs/tags/v` + regexp.QuoteMeta(version) + `$`
	sanMatcher, err := verify.NewSANMatcher("", san)
	if err != nil {
		return nil, err
	}
	issuer, err := verify.NewIssuerMatcher(GitHubIssuer, "")
	if err != nil {
		return nil, err
	}
	certID, err := verify.NewCertificateIdentity(sanMatcher, issuer, certificate.Extensions{
		SourceRepositoryOwnerIdentifier: identity.OwnerID,
		SourceRepositoryIdentifier:      identity.RepositoryID,
	})
	if err != nil {
		return nil, err
	}
	result, err := v.verifier.Verify(&b, verify.NewPolicy(verify.WithArtifactDigest("sha256", raw), verify.WithCertificateIdentity(certID)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if result.Statement == nil || result.Statement.GetPredicateType() != CosignSignPredicate {
		return nil, fmt.Errorf("%w: the signature is not a cosign image signature (predicate type %s)", ErrInvalid, CosignSignPredicate)
	}
	if result.Signature == nil || result.Signature.Certificate == nil {
		return nil, fmt.Errorf("%w: the signature has no signing certificate", ErrInvalid)
	}
	cert := result.Signature.Certificate
	if !numericPattern.MatchString(cert.SourceRepositoryOwnerIdentifier) || !numericPattern.MatchString(cert.SourceRepositoryIdentifier) {
		return nil, fmt.Errorf("%w: the signing certificate does not name the repository's numeric IDs", ErrInvalid)
	}
	// The workflow in the certificate's name may be a reusable one another repository called, so the run that asked for the signature must also be the repository's own, at the tag.
	if !strings.EqualFold(cert.SourceRepositoryURI, "https://github.com/"+identity.Repository) {
		return nil, fmt.Errorf("%w: the signature was made for the repository %q, not %s", ErrInvalid, cert.SourceRepositoryURI, identity.Repository)
	}
	if cert.SourceRepositoryRef != "refs/tags/v"+version {
		return nil, fmt.Errorf("%w: the signature was made for %q, not the tag v%s", ErrInvalid, cert.SourceRepositoryRef, version)
	}
	prefix := len("https://github.com/" + identity.Repository + "/")
	signedWorkflow, _, _ := strings.Cut(cert.SubjectAlternativeName[min(prefix, len(cert.SubjectAlternativeName)):], "@")
	return &Verified{
		Workflow:               signedWorkflow,
		OwnerID:                cert.SourceRepositoryOwnerIdentifier,
		RepositoryID:           cert.SourceRepositoryIdentifier,
		SubjectAlternativeName: cert.SubjectAlternativeName,
	}, nil
}

// Verify finds the signature bundles stored for digest in repo, through the OCI referrers API or the sha256-<digest> tag registries without it use, and returns what the first valid one proves. It fails with ErrUnsigned when there is none, and otherwise with the reason the last one was refused.
func (v *Verifier) Verify(ctx context.Context, repo registry.Repository, digest, version string, identity Identity) (*Verified, error) {
	bundles, err := FetchBundles(ctx, repo, digest)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, data := range bundles {
		verified, err := v.VerifyBundle(data, digest, version, identity)
		if err == nil {
			return verified, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// FetchBundles reads the Sigstore bundles attached to digest in repo.
func FetchBundles(ctx context.Context, repo registry.Repository, digest string) ([][]byte, error) {
	subject, err := repo.Resolve(ctx, digest)
	if err != nil {
		return nil, fmt.Errorf("finding %s: %w", digest, err)
	}
	var referrers []ocispec.Descriptor
	// The filter is applied here rather than asked of the registry, since some registries report a referrer's config media type where its artifact type belongs.
	err = repo.Referrers(ctx, subject, "", func(found []ocispec.Descriptor) error {
		for _, referrer := range found {
			if strings.HasPrefix(referrer.ArtifactType, bundleMediaTypePrefix) || referrer.ArtifactType == ocispec.MediaTypeEmptyJSON || referrer.ArtifactType == "" {
				referrers = append(referrers, referrer)
			}
		}
		if len(referrers) >= maxReferrers {
			return errStop
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, fmt.Errorf("listing the signatures of %s: %w", digest, err)
	}
	var bundles [][]byte
	for _, referrer := range referrers[:min(len(referrers), maxReferrers)] {
		if referrer.Size > maxBundleBytes {
			continue
		}
		manifestData, err := content.FetchAll(ctx, repo, referrer)
		if err != nil {
			continue
		}
		var manifest ocispec.Manifest
		if err := json.Unmarshal(manifestData, &manifest); err != nil || manifest.Subject == nil || manifest.Subject.Digest.String() != digest {
			continue
		}
		for _, layer := range manifest.Layers {
			if layer.Size > maxBundleBytes || !strings.HasPrefix(layer.MediaType, bundleMediaTypePrefix) {
				continue
			}
			data, err := content.FetchAll(ctx, repo, layer)
			if err == nil {
				bundles = append(bundles, data)
			}
		}
	}
	if len(bundles) == 0 {
		return nil, fmt.Errorf("%w: %s has no Sigstore signature stored beside it. A community plugin is signed by its release workflow with cosign v3", ErrUnsigned, digest)
	}
	return bundles, nil
}

var errStop = errors.New("enough referrers")

// Claimed is who a signature bundle says signed it, read without checking anything, so a refusal can say what the signature claims and what to change; it proves nothing.
type Claimed struct {
	// BundleVersion is the bundle format's version, such as "v0.3"; Current says it is at least the version cosign v3 writes.
	BundleVersion          string
	Current                bool
	SubjectAlternativeName string
	Issuer                 string
	OwnerID                string
	RepositoryID           string
	PredicateType          string
}

// Repository returns the "<owner>/<repo>" a GitHub Actions identity names, or "" for any other identity.
func (c Claimed) Repository() string {
	rest, ok := strings.CutPrefix(c.SubjectAlternativeName, "https://github.com/")
	if !ok {
		return ""
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 3 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// Workflow returns the workflow file a GitHub Actions identity names, such as ".github/workflows/release.yml".
func (c Claimed) Workflow() string {
	repo := c.Repository()
	if repo == "" {
		return ""
	}
	workflow, _, _ := strings.Cut(strings.TrimPrefix(c.SubjectAlternativeName, "https://github.com/"+repo+"/"), "@")
	return workflow
}

// Ref returns the git ref a GitHub Actions identity was signed on, such as "refs/tags/v1.0.0" or "refs/heads/main".
func (c Claimed) Ref() string {
	_, ref, _ := strings.Cut(c.SubjectAlternativeName, "@")
	return ref
}

// Describe reads what a bundle claims about its signer without verifying it.
func Describe(data []byte) (*Claimed, error) {
	var b bundle.Bundle
	if err := b.UnmarshalJSON(data); err != nil {
		return nil, fmt.Errorf("reading the signature bundle: %w", err)
	}
	claimed := &Claimed{}
	claimed.BundleVersion, _ = b.Version()
	claimed.Current = b.MinVersion("v0.3")
	if content, err := b.VerificationContent(); err == nil && content.Certificate() != nil {
		cert := content.Certificate()
		if len(cert.URIs) > 0 {
			claimed.SubjectAlternativeName = cert.URIs[0].String()
		}
		if ext, err := certificate.ParseExtensions(cert.Extensions); err == nil {
			claimed.Issuer = ext.Issuer
			claimed.OwnerID = ext.SourceRepositoryOwnerIdentifier
			claimed.RepositoryID = ext.SourceRepositoryIdentifier
		}
	}
	if signature, err := b.SignatureContent(); err == nil && signature.EnvelopeContent() != nil {
		if statement, err := signature.EnvelopeContent().Statement(); err == nil && statement != nil {
			claimed.PredicateType = statement.GetPredicateType()
		}
	}
	return claimed, nil
}
