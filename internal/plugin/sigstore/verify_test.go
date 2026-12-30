package sigstore_test

import (
	"context"
	"io"
	"log"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2"
	"oras.land/oras-go/v2/registry/remote"

	"github.com/marmotdata/marmot/internal/plugin/sigstore"
	"github.com/marmotdata/marmot/internal/plugin/sigstore/sigstoretest"
)

const (
	repository   = "kelp-data/marmot-plugin-snowflake"
	ownerID      = "4411"
	repositoryID = "812345"
	version      = "0.2.0"
)

func signer() sigstoretest.Signer {
	return sigstoretest.Signer{Repository: repository, OwnerID: ownerID, RepositoryID: repositoryID}
}

func pinned() sigstore.Identity {
	return sigstore.Identity{Repository: repository, OwnerID: ownerID, RepositoryID: repositoryID}
}

const digest = "sha256:5b0b3c6f6d1c4c9b1f0b4fd0f1bb6f2d6f4f19c6c2d3d4e5f60718293a4b5c6d"

func TestVerifyBundle(t *testing.T) {
	authority := sigstoretest.New(t)
	verifier, err := sigstore.NewVerifier(authority.TrustedRoot(t))
	require.NoError(t, err)

	t.Run("a release workflow's signature of the pinned digest", func(t *testing.T) {
		verified, err := verifier.VerifyBundle(authority.Bundle(t, digest, version, signer()), digest, version, pinned())
		require.NoError(t, err)
		assert.Equal(t, ".github/workflows/release.yml", verified.Workflow)
		assert.Equal(t, ownerID, verified.OwnerID)
		assert.Equal(t, repositoryID, verified.RepositoryID)
	})

	t.Run("the numeric IDs are learnt when none were recorded", func(t *testing.T) {
		verified, err := verifier.VerifyBundle(authority.Bundle(t, digest, version, signer()), digest, version, sigstore.Identity{Repository: repository})
		require.NoError(t, err)
		assert.Equal(t, ownerID, verified.OwnerID)
		assert.Equal(t, repositoryID, verified.RepositoryID)
	})

	t.Run("owner and repository names are compared without regard to case", func(t *testing.T) {
		_, err := verifier.VerifyBundle(authority.Bundle(t, digest, version, signer()), digest, version, sigstore.Identity{Repository: "Kelp-Data/Marmot-Plugin-Snowflake", OwnerID: ownerID, RepositoryID: repositoryID})
		require.NoError(t, err)
	})

	t.Run("the source repository is compared without regard to case", func(t *testing.T) {
		s := signer()
		s.SourceRepository = "Kelp-Data/Marmot-Plugin-Snowflake"
		_, err := verifier.VerifyBundle(authority.Bundle(t, digest, version, s), digest, version, pinned())
		require.NoError(t, err)
	})

	refused := map[string]struct {
		signer   func() sigstoretest.Signer
		digest   string
		version  string
		identity sigstore.Identity
	}{
		"another repository's workflow": {
			signer: func() sigstoretest.Signer { s := signer(); s.Repository = "mallory/marmot-plugin-snowflake"; return s },
		},
		"a repository whose name only starts with the approved one": {
			signer: func() sigstoretest.Signer { s := signer(); s.Repository = repository + "-fork"; return s },
		},
		"built from a branch": {
			signer: func() sigstoretest.Signer { s := signer(); s.Ref = "refs/heads/main"; return s },
		},
		"built from another version's tag": {
			signer: func() sigstoretest.Signer { s := signer(); s.Ref = "refs/tags/v0.1.0"; return s },
		},
		"a tag that only starts with the version": {
			signer: func() sigstoretest.Signer { s := signer(); s.Ref = "refs/tags/v0.2.0-evil"; return s },
		},
		"a workflow other than the recorded one": {
			identity: sigstore.Identity{Repository: repository, Workflow: ".github/workflows/publish.yml", OwnerID: ownerID, RepositoryID: repositoryID},
		},
		"another owner ID": {
			signer: func() sigstoretest.Signer { s := signer(); s.OwnerID = "9999"; return s },
		},
		"another repository ID, as after the repository is deleted and recreated": {
			signer: func() sigstoretest.Signer { s := signer(); s.RepositoryID = "9999"; return s },
		},
		"no numeric IDs in the certificate": {
			signer:   func() sigstoretest.Signer { s := signer(); s.OwnerID, s.RepositoryID = "", ""; return s },
			identity: sigstore.Identity{Repository: repository},
		},
		"a reusable workflow of the repository called from another repository's run": {
			signer: func() sigstoretest.Signer {
				s := signer()
				s.SourceRepository = "mallory/marmot-plugin-snowflake"
				return s
			},
		},
		"a reusable workflow at the tag called from another ref's run": {
			signer: func() sigstoretest.Signer { s := signer(); s.SourceRef = "refs/heads/main"; return s },
		},
		"another issuer": {
			signer: func() sigstoretest.Signer { s := signer(); s.Issuer = "https://accounts.google.com"; return s },
		},
		"another digest": {
			digest: "sha256:" + "00000000000000000000000000000000000000000000000000000000000000aa",
		},
		"another predicate type": {
			signer: func() sigstoretest.Signer {
				s := signer()
				s.PredicateType = "https://slsa.dev/provenance/v1"
				return s
			},
		},
		"a tampered payload": {
			signer: func() sigstoretest.Signer { s := signer(); s.TamperPayload = true; return s },
		},
		"no signed timestamp": {
			signer: func() sigstoretest.Signer { s := signer(); s.NoTimestamp = true; return s },
		},
		"no transparency log entry": {
			signer: func() sigstoretest.Signer { s := signer(); s.NoTlog = true; return s },
		},
	}
	for name, tc := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			s := signer()
			if tc.signer != nil {
				s = tc.signer()
			}
			check, v, identity := digest, version, pinned()
			if tc.digest != "" {
				check = tc.digest
			}
			if tc.version != "" {
				v = tc.version
			}
			if tc.identity.Repository != "" {
				identity = tc.identity
			}
			_, err := verifier.VerifyBundle(authority.Bundle(t, digest, version, s), check, v, identity)
			require.Error(t, err)
			t.Log(err)
			assert.ErrorIs(t, err, sigstore.ErrInvalid)
		})
	}

	t.Run("refuses another authority's signature", func(t *testing.T) {
		other := sigstoretest.New(t)
		_, err := verifier.VerifyBundle(other.Bundle(t, digest, version, signer()), digest, version, pinned())
		assert.ErrorIs(t, err, sigstore.ErrInvalid)
	})

	t.Run("the embedded public root does not accept a private authority", func(t *testing.T) {
		public, err := sigstore.TrustedRoot("")
		require.NoError(t, err)
		publicVerifier, err := sigstore.NewVerifier(public)
		require.NoError(t, err)
		_, err = publicVerifier.VerifyBundle(authority.Bundle(t, digest, version, signer()), digest, version, pinned())
		assert.ErrorIs(t, err, sigstore.ErrInvalid)
	})
}

func TestTrustedRootFileOverride(t *testing.T) {
	authority := sigstoretest.New(t)
	path := t.TempDir() + "/root.json"
	require.NoError(t, writeFile(path, authority.TrustedRootJSON(t)))
	trusted, err := sigstore.TrustedRoot(path)
	require.NoError(t, err)
	verifier, err := sigstore.NewVerifier(trusted)
	require.NoError(t, err)
	_, err = verifier.VerifyBundle(authority.Bundle(t, digest, version, signer()), digest, version, pinned())
	require.NoError(t, err)

	_, err = sigstore.TrustedRoot(t.TempDir() + "/missing.json")
	require.ErrorContains(t, err, "plugins.community.sigstore.trusted_root")
}

// pushSubject pushes a small image to a registry and returns the repository and the image's descriptor.
func pushSubject(t *testing.T, referrers bool) (*remote.Repository, ocispec.Descriptor) {
	t.Helper()
	server := httptest.NewServer(registry.New(registry.WithReferrersSupport(referrers), registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	repo, err := remote.NewRepository(u.Host + "/kelp-data/marmot-plugin-snowflake")
	require.NoError(t, err)
	repo.PlainHTTP = true
	desc, err := oras.PackManifest(context.Background(), repo, oras.PackManifestVersion1_1, "application/vnd.marmot.plugin.v1", oras.PackManifestOptions{})
	require.NoError(t, err)
	return repo, desc
}

func TestVerifyFromRegistry(t *testing.T) {
	authority := sigstoretest.New(t)
	verifier, err := sigstore.NewVerifier(authority.TrustedRoot(t))
	require.NoError(t, err)

	for _, referrers := range []bool{true, false} {
		name := "referrers API"
		if !referrers {
			name = "sha256-<digest> tag fallback"
		}
		t.Run(name, func(t *testing.T) {
			repo, desc := pushSubject(t, referrers)
			_, err := verifier.Verify(context.Background(), repo, desc.Digest.String(), version, pinned())
			assert.ErrorIs(t, err, sigstore.ErrUnsigned)

			sigstoretest.Attach(t, repo, desc, authority.Bundle(t, desc.Digest.String(), version, signer()))
			verified, err := verifier.Verify(context.Background(), repo, desc.Digest.String(), version, pinned())
			require.NoError(t, err)
			assert.Equal(t, repositoryID, verified.RepositoryID)
		})
	}

	t.Run("a valid signature among invalid ones is found", func(t *testing.T) {
		repo, desc := pushSubject(t, true)
		bad := signer()
		bad.Ref = "refs/heads/main"
		sigstoretest.Attach(t, repo, desc, authority.Bundle(t, desc.Digest.String(), version, bad))
		_, err := verifier.Verify(context.Background(), repo, desc.Digest.String(), version, pinned())
		require.ErrorIs(t, err, sigstore.ErrInvalid)
		sigstoretest.Attach(t, repo, desc, authority.Bundle(t, desc.Digest.String(), version, signer()))
		_, err = verifier.Verify(context.Background(), repo, desc.Digest.String(), version, pinned())
		require.NoError(t, err)
	})
}

func writeFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}
