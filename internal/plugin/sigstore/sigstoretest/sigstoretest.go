// Package sigstoretest signs images the way a GitHub Actions release workflow running cosign v3 does, with a certificate authority, transparency log and timestamp authority of its own, for tests of community plugin verification.
package sigstoretest

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/url"
	"testing"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protodsse "github.com/sigstore/protobuf-specs/gen/pb-go/dsse"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore/pkg/signature"
	sigdsse "github.com/sigstore/sigstore/pkg/signature/dsse"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/content"

	"github.com/marmotdata/marmot/internal/plugin/sigstore"
)

// Authority is a private Sigstore: a Fulcio-style certificate authority that issues GitHub Actions certificates, and the transparency log and timestamp authority of sigstore-go's virtual Sigstore.
type Authority struct {
	virtual         *ca.VirtualSigstore
	root            *x509.Certificate
	intermediate    *x509.Certificate
	intermediateKey *ecdsa.PrivateKey
	fulcio          *root.FulcioCertificateAuthority
}

// New returns a fresh authority.
func New(t testing.TB) *Authority {
	t.Helper()
	virtual, err := ca.NewVirtualSigstore()
	require.NoError(t, err)
	rootCert, rootKey, err := ca.GenerateRootCa()
	require.NoError(t, err)
	intermediate, intermediateKey, err := ca.GenerateFulcioIntermediate(rootCert, rootKey)
	require.NoError(t, err)
	return &Authority{
		virtual:         virtual,
		root:            rootCert,
		intermediate:    intermediate,
		intermediateKey: intermediateKey,
		fulcio: &root.FulcioCertificateAuthority{
			Root:                rootCert,
			Intermediates:       []*x509.Certificate{intermediate},
			ValidityPeriodStart: time.Now().Add(-5 * time.Hour),
			ValidityPeriodEnd:   time.Now().Add(time.Hour),
			URI:                 "https://fulcio.test",
		},
	}
}

// TrustedRoot returns the trusted root that accepts this authority's signatures and no other.
func (a *Authority) TrustedRoot(t testing.TB) root.TrustedMaterial {
	t.Helper()
	trusted, err := root.NewTrustedRoot(root.TrustedRootMediaType01, []root.CertificateAuthority{a.fulcio}, nil, a.virtual.TimestampingAuthorities(), a.virtual.RekorLogs())
	require.NoError(t, err)
	return trusted
}

// TrustedRootJSON returns the trusted root as a file plugins.community.sigstore.trusted_root can name.
func (a *Authority) TrustedRootJSON(t testing.TB) []byte {
	t.Helper()
	// The virtual log keeps its ID as hex text, which a trusted root file holds as the raw bytes.
	logs := map[string]*root.TransparencyLog{}
	for id, log := range a.virtual.RekorLogs() {
		written := *log
		raw, err := hex.DecodeString(id)
		require.NoError(t, err)
		written.ID = raw
		logs[id] = &written
	}
	trusted, err := root.NewTrustedRoot(root.TrustedRootMediaType01, []root.CertificateAuthority{a.fulcio}, nil, a.virtual.TimestampingAuthorities(), logs)
	require.NoError(t, err)
	data, err := trusted.MarshalJSON()
	require.NoError(t, err)
	return data
}

// Signer is who a signature claims to come from.
type Signer struct {
	// Repository is "<owner>/<repo>"; Workflow defaults to .github/workflows/release.yml and Ref to refs/tags/v<version>.
	Repository string
	Workflow   string
	Ref        string
	// SourceRepository and SourceRef are the repository and ref whose run asked for the signature, which differ from Repository and Ref when a reusable workflow signs; they default to Repository and Ref.
	SourceRepository string
	SourceRef        string
	OwnerID          string
	RepositoryID     string
	// Issuer defaults to GitHub Actions'.
	Issuer string
	// PredicateType defaults to cosign's sign predicate.
	PredicateType string
	// NoTimestamp leaves out the signed timestamp and NoTlog the transparency log entry.
	NoTimestamp bool
	NoTlog      bool
	// TamperPayload changes the signed statement after it was signed.
	TamperPayload bool
}

var (
	oidIssuerV2            = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 8}
	oidSourceRepoURI       = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 12}
	oidSourceRepoRef       = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 14}
	oidRepositoryID        = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 15}
	oidOwnerID             = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 17}
	serial           int64 = 100
)

func derString(t testing.TB, value string) []byte {
	t.Helper()
	data, err := asn1.MarshalWithParams(value, "utf8")
	require.NoError(t, err)
	return data
}

// Bundle signs digest ("sha256:<hex>") at version as signer and returns the cosign v3 bundle.
func (a *Authority) Bundle(t testing.TB, digest, version string, signer Signer) []byte {
	t.Helper()
	if signer.Workflow == "" {
		signer.Workflow = ".github/workflows/release.yml"
	}
	if signer.Ref == "" {
		signer.Ref = "refs/tags/v" + version
	}
	if signer.Issuer == "" {
		signer.Issuer = sigstore.GitHubIssuer
	}
	if signer.SourceRepository == "" {
		signer.SourceRepository = signer.Repository
	}
	if signer.SourceRef == "" {
		signer.SourceRef = signer.Ref
	}
	if signer.PredicateType == "" {
		signer.PredicateType = sigstore.CosignSignPredicate
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	san, err := url.Parse("https://github.com/" + signer.Repository + "/" + signer.Workflow + "@" + signer.Ref)
	require.NoError(t, err)
	serial++
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(10 * time.Minute),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		URIs:         []*url.URL{san},
	}
	template.ExtraExtensions = append(template.ExtraExtensions, ext(oidIssuerV2, derString(t, signer.Issuer)))
	template.ExtraExtensions = append(template.ExtraExtensions, ext(oidSourceRepoURI, derString(t, "https://github.com/"+signer.SourceRepository)))
	template.ExtraExtensions = append(template.ExtraExtensions, ext(oidSourceRepoRef, derString(t, signer.SourceRef)))
	if signer.OwnerID != "" {
		template.ExtraExtensions = append(template.ExtraExtensions, ext(oidOwnerID, derString(t, signer.OwnerID)))
	}
	if signer.RepositoryID != "" {
		template.ExtraExtensions = append(template.ExtraExtensions, ext(oidRepositoryID, derString(t, signer.RepositoryID)))
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.intermediate, &key.PublicKey, a.intermediateKey)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	summary, err := certificate.SummarizeCertificate(leaf)
	require.NoError(t, err)
	require.Equal(t, signer.Issuer, summary.Issuer)

	hexDigest := digest[len("sha256:"):]
	statement, err := json.Marshal(map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"subject":       []map[string]any{{"name": "plugin", "digest": map[string]string{"sha256": hexDigest}}},
		"predicateType": signer.PredicateType,
		"predicate":     map[string]any{},
	})
	require.NoError(t, err)

	sv, err := signature.LoadECDSASignerVerifier(key, crypto.SHA256)
	require.NoError(t, err)
	envelopeSigner, err := dsse.NewEnvelopeSigner(&sigdsse.SignerAdapter{SignatureSigner: sv, Pub: &key.PublicKey})
	require.NoError(t, err)
	envelope, err := envelopeSigner.SignPayload(context.Background(), "application/vnd.in-toto+json", statement)
	require.NoError(t, err)
	sig, err := base64.StdEncoding.DecodeString(envelope.Signatures[0].Sig)
	require.NoError(t, err)

	material := &protobundle.VerificationMaterial{
		Content: &protobundle.VerificationMaterial_Certificate{Certificate: &protocommon.X509Certificate{RawBytes: leaf.Raw}},
	}
	if !signer.NoTlog {
		entry, err := a.virtual.GenerateTlogEntry(leaf, envelope, sig, time.Now().Unix(), true)
		require.NoError(t, err)
		tle := entry.TransparencyLogEntry()
		tle.KindVersion = &protorekor.KindVersion{Kind: "dsse", Version: "0.0.1"}
		material.TlogEntries = append(material.TlogEntries, tle)
	}
	if !signer.NoTimestamp {
		tsr, err := a.virtual.TimestampResponse(sig)
		require.NoError(t, err)
		material.TimestampVerificationData = &protobundle.TimestampVerificationData{Rfc3161Timestamps: []*protocommon.RFC3161SignedTimestamp{{SignedTimestamp: tsr}}}
	}

	payload, err := base64.StdEncoding.DecodeString(envelope.Payload)
	require.NoError(t, err)
	if signer.TamperPayload {
		payload = []byte(string(payload[:len(payload)-1]) + " }")
	}
	pb := &protobundle.Bundle{
		MediaType:            sigstore.BundleArtifactType,
		VerificationMaterial: material,
		Content: &protobundle.Bundle_DsseEnvelope{DsseEnvelope: &protodsse.Envelope{
			Payload:     payload,
			PayloadType: envelope.PayloadType,
			Signatures:  []*protodsse.Signature{{Sig: sig}},
		}},
	}
	data, err := protojson.Marshal(pb)
	require.NoError(t, err)
	return data
}

// Attach stores bundle beside the manifest subject in target as an OCI 1.1 referrer, the way cosign v3 does.
func Attach(t testing.TB, target oras.Target, subject ocispec.Descriptor, bundle []byte) {
	t.Helper()
	ctx := context.Background()
	layer := content.NewDescriptorFromBytes(sigstore.BundleArtifactType, bundle)
	require.NoError(t, target.Push(ctx, layer, bytesReader(bundle)))
	_, err := oras.PackManifest(ctx, target, oras.PackManifestVersion1_1, sigstore.BundleArtifactType, oras.PackManifestOptions{
		Subject: &subject,
		Layers:  []ocispec.Descriptor{layer},
		ManifestAnnotations: map[string]string{
			"dev.sigstore.bundle.content":       "dsse-envelope",
			"dev.sigstore.bundle.predicateType": sigstore.CosignSignPredicate,
		},
	})
	require.NoError(t, err)
}

// Digest returns the "sha256:<hex>" digest of data.
func Digest(data []byte) string {
	return content.NewDescriptorFromBytes("", data).Digest.String()
}

func ext(oid asn1.ObjectIdentifier, value []byte) pkix.Extension {
	return pkix.Extension{Id: oid, Value: value}
}

func bytesReader(data []byte) io.Reader { return bytes.NewReader(data) }
