package workloadidentity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/crypto"
)

type memKeys struct {
	mu     sync.Mutex
	values map[string]string
	stores int
}

func (m *memKeys) GetSigningKey(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[key]
	if !ok {
		return "", auth.ErrNotFound
	}
	return v, nil
}

func (m *memKeys) StoreSigningKey(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.stores++
	m.values[key] = value
	return nil
}

func publicKeyFromJWK(t *testing.T, k JWK) *rsa.PublicKey {
	t.Helper()
	n, err := base64.RawURLEncoding.DecodeString(k.Modulus)
	require.NoError(t, err)
	e, err := base64.RawURLEncoding.DecodeString(k.Exponent)
	require.NoError(t, err)
	return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
}

// A token verifies against the published JWKS the way a cloud identity
// provider would verify it: RS256, kid lookup, issuer and audience.
func TestMintVerifiesAgainstJWKS(t *testing.T) {
	ctx := t.Context()
	keys := &memKeys{}
	issuer := New("https://marmot.example", keys)
	fixed := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	issuer.now = func() time.Time { return fixed }

	token, err := issuer.Mint(ctx, Claims{
		Kind: KindSecretStore, Store: "gcp-prod", StoreID: "store-uuid", StoreType: "google", Pipeline: "analytics", Operation: OperationGet,
		Audience: "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/marmot",
	})
	require.NoError(t, err)

	jwks, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	require.Len(t, jwks.Keys, 1)
	assert.Equal(t, "RSA", jwks.Keys[0].KeyType)
	assert.Equal(t, "RS256", jwks.Keys[0].Algorithm)
	assert.Equal(t, "sig", jwks.Keys[0].Use)

	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(tok *jwt.Token) (any, error) {
		require.Equal(t, "RS256", tok.Method.Alg())
		require.Equal(t, jwks.Keys[0].KeyID, tok.Header["kid"])
		return publicKeyFromJWK(t, jwks.Keys[0]), nil
	}, jwt.WithTimeFunc(func() time.Time { return fixed.Add(time.Minute) }),
		jwt.WithIssuer("https://marmot.example"),
		jwt.WithAudience("//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/marmot"))
	require.NoError(t, err)
	require.True(t, parsed.Valid)

	assert.Equal(t, "secretStore:gcp-prod", claims["sub"])
	assert.Equal(t, KindSecretStore, claims[ClaimKind])
	assert.Equal(t, "gcp-prod", claims[ClaimSecretStore])
	assert.Equal(t, "store-uuid", claims[ClaimSecretStoreID], "the immutable id rides along for bindings that must survive a rename")
	assert.Equal(t, "google", claims[ClaimSecretStoreType])
	assert.Equal(t, "analytics", claims[ClaimPipeline])
	assert.Equal(t, "get", claims[ClaimOperation])
	assert.Equal(t, "", claims[ClaimServiceAccount], "mapped claims are always present, empty when they do not apply")
	assert.NotEmpty(t, claims["jti"])
	assert.EqualValues(t, fixed.Add(TokenTTL).Unix(), claims["exp"])

	// Expired for a verifier five minutes later.
	_, err = jwt.ParseWithClaims(token, jwt.MapClaims{}, func(*jwt.Token) (any, error) {
		return publicKeyFromJWK(t, jwks.Keys[0]), nil
	}, jwt.WithTimeFunc(func() time.Time { return fixed.Add(TokenTTL + time.Minute) }))
	require.Error(t, err)
}

func TestMintRequiresKindNameAndAudience(t *testing.T) {
	issuer := New("https://marmot.example", &memKeys{})
	_, err := issuer.Mint(t.Context(), Claims{Audience: "x", Store: "s"})
	require.Error(t, err, "no kind")
	_, err = issuer.Mint(t.Context(), Claims{Kind: KindSecretStore, Audience: "x"})
	require.Error(t, err, "store kind without a store name")
	_, err = issuer.Mint(t.Context(), Claims{Kind: KindServiceAccount, Audience: "x", Store: "s"})
	require.Error(t, err, "service account kind without an account name")
	_, err = issuer.Mint(t.Context(), Claims{Kind: KindSecretStore, Store: "s"})
	require.ErrorIs(t, err, ErrNoAudience)
}

// A service account token has its own subject prefix, so a binding on
// store:x is never satisfied by an account named x.
func TestServiceAccountSubject(t *testing.T) {
	ctx := t.Context()
	issuer := New("https://marmot.example", &memKeys{})
	token, err := issuer.Mint(ctx, Claims{Kind: KindServiceAccount, ServiceAccount: "analytics-agent", Audience: "aud"})
	require.NoError(t, err)
	jwks, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return publicKeyFromJWK(t, jwks.Keys[0]), nil })
	require.NoError(t, err)
	assert.Equal(t, "serviceAccount:analytics-agent", claims["sub"])
	assert.Equal(t, KindServiceAccount, claims[ClaimKind])
	assert.Equal(t, "analytics-agent", claims[ClaimServiceAccount])
	assert.Equal(t, "", claims[ClaimSecretStore])
}

// The key is generated once, persisted, and reloaded by a second
// issuer (another replica or a restart) with the same kid.
func TestKeyPersistsAcrossIssuers(t *testing.T) {
	ctx := t.Context()
	keys := &memKeys{}

	first, err := New("https://marmot.example", keys).JWKS(ctx)
	require.NoError(t, err)
	second, err := New("https://marmot.example", keys).JWKS(ctx)
	require.NoError(t, err)

	assert.Equal(t, first.Keys[0].KeyID, second.Keys[0].KeyID)
	assert.Equal(t, first.Keys[0].Modulus, second.Keys[0].Modulus)
	assert.Equal(t, 1, keys.stores, "made once")
}

func TestEncryptedKeyStoreSealsThePEM(t *testing.T) {
	ctx := t.Context()
	raw, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(raw)
	require.NoError(t, err)
	inner := &memKeys{}
	issuer := New("https://marmot.example", EncryptedKeyStore{Inner: inner, Encryptor: enc})

	jwks, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	stored := inner.values[keySetID]
	assert.NotContains(t, stored, "PRIVATE KEY", "the row holds ciphertext")
	// Base64 ciphertext can spell "pem" by chance, but never a PEM header or a quoted JSON key, which is what the plaintext would show.
	assert.NotContains(t, stored, "-----BEGIN", "the row holds ciphertext")
	assert.NotContains(t, stored, `"pem"`, "the row holds ciphertext")

	again, err := New("https://marmot.example", EncryptedKeyStore{Inner: inner, Encryptor: enc}).JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, jwks.Keys[0].KeyID, again.Keys[0].KeyID)
}

func TestParseIssuer(t *testing.T) {
	tests := []struct {
		in, want string
		wantErr  bool
	}{
		{in: "https://acme.cloud.marmotdata.io", want: "https://acme.cloud.marmotdata.io"},
		{in: "https://acme.cloud.marmotdata.io/", want: "https://acme.cloud.marmotdata.io"},
		{in: " https://acme.cloud.marmotdata.io:8443 ", want: "https://acme.cloud.marmotdata.io:8443"},
		{in: "http://localhost:8080", want: "http://localhost:8080"},
		{in: "http://127.0.0.1:8086", want: "http://127.0.0.1:8086"},
		{in: "http://marmot.internal", wantErr: true},
		{in: "https://acme.cloud.marmotdata.io/marmot", wantErr: true},
		{in: "https://acme.cloud.marmotdata.io?x=1", wantErr: true},
		{in: "https://user:pw@acme.cloud.marmotdata.io", wantErr: true},
		{in: "acme.cloud.marmotdata.io", wantErr: true},
		{in: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseIssuer(tt.in)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrInvalidIssuer)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDiscoveryDocument(t *testing.T) {
	d := New("https://marmot.example", &memKeys{}).Discovery()
	assert.Equal(t, "https://marmot.example", d.Issuer)
	assert.Equal(t, "https://marmot.example/.well-known/jwks.json", d.JWKSURI)
	assert.Equal(t, []string{"RS256"}, d.IDTokenSigningAlgValuesSupported)
	assert.Contains(t, d.ClaimsSupported, ClaimSecretStore)
}

// A pipeline token names the pipeline as its subject, carries the id for
// bindings that must survive a rename, and says what it is for.
func TestPipelineSubject(t *testing.T) {
	ctx := t.Context()
	issuer := New("https://marmot.example", &memKeys{})
	token, err := issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "bigquery", PipelineID: "sched-uuid", Operation: OperationDiscover, Audience: "aud"})
	require.NoError(t, err)
	jwks, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return publicKeyFromJWK(t, jwks.Keys[0]), nil })
	require.NoError(t, err)
	assert.Equal(t, "pipeline:bigquery", claims["sub"])
	assert.Equal(t, KindPipeline, claims[ClaimKind])
	assert.Equal(t, "bigquery", claims[ClaimPipeline])
	assert.Equal(t, "sched-uuid", claims[ClaimPipelineID])
	assert.Equal(t, OperationDiscover, claims[ClaimOperation])
	assert.Equal(t, "", claims[ClaimSecretStore])
	assert.Equal(t, "", claims[ClaimServiceAccount])

	_, err = issuer.Mint(ctx, Claims{Kind: KindPipeline, Audience: "aud"})
	require.Error(t, err, "a pipeline token needs the pipeline name")
}

// Grafana's JWT sign-in verifies a pipeline's token the way a cloud does:
// the published key, the issuer and the audience it expects, and takes the
// subject as the user. Nothing here depends on where Marmot runs.
func TestGrafanaTokenVerifiesAgainstJWKSWithItsAudience(t *testing.T) {
	ctx := t.Context()
	issuer := New("https://acme.marmotdata.cloud", &memKeys{})
	fixed := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	issuer.now = func() time.Time { return fixed }

	token, err := issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "grafana-prod", PipelineID: "sched-uuid", Operation: OperationTool, Audience: "https://grafana.example.com"})
	require.NoError(t, err)
	jwks, err := issuer.JWKS(ctx)
	require.NoError(t, err)

	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return publicKeyFromJWK(t, jwks.Keys[0]), nil },
		jwt.WithTimeFunc(func() time.Time { return fixed.Add(time.Minute) }),
		jwt.WithIssuer(issuer.IssuerURL()), jwt.WithAudience("https://grafana.example.com"))
	require.NoError(t, err)
	assert.Equal(t, "pipeline:grafana-prod", claims["sub"], "Grafana's username_claim")
	assert.Equal(t, OperationTool, claims[ClaimOperation])
	assert.Equal(t, issuer.IssuerURL()+"/.well-known/jwks.json", issuer.Discovery().JWKSURI, "Grafana's jwk_set_url")

	_, err = jwt.ParseWithClaims(token, jwt.MapClaims{}, func(*jwt.Token) (any, error) { return publicKeyFromJWK(t, jwks.Keys[0]), nil },
		jwt.WithTimeFunc(func() time.Time { return fixed.Add(time.Minute) }), jwt.WithAudience("sts.amazonaws.com"))
	require.ErrorIs(t, err, jwt.ErrTokenInvalidAudience, "a token for Grafana is no use elsewhere")
}

// A token verifies with a key from the published set, chosen by its kid,
// as a relying party that caches the set does.
func verify(t *testing.T, token string, jwks *JWKS, at time.Time) (jwt.MapClaims, error) {
	t.Helper()
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(tok *jwt.Token) (any, error) {
		for _, k := range jwks.Keys {
			if k.KeyID == tok.Header["kid"] {
				return publicKeyFromJWK(t, k), nil
			}
		}
		return nil, errors.New("no published key for this kid")
	}, jwt.WithTimeFunc(func() time.Time { return at }))
	return claims, err
}

func kids(jwks *JWKS) []string {
	out := []string{}
	for _, k := range jwks.Keys {
		out = append(out, k.KeyID)
	}
	return out
}

// A graceful rotation publishes the next key at once, signs with it only
// after the overlap, and keeps the old key published until the tokens it
// signed have expired.
func TestGracefulRotationOverlapsKeys(t *testing.T) {
	ctx := t.Context()
	clock := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	issuer := New("https://marmot.example", &memKeys{})
	issuer.now = func() time.Time { return clock }
	claims := Claims{Kind: KindPipeline, Pipeline: "warehouse", Audience: "aud"}

	before, err := issuer.Mint(ctx, claims)
	require.NoError(t, err)
	old, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	next, err := issuer.Rotate(ctx, false, time.Hour)
	require.NoError(t, err)
	assert.Equal(t, "next", next.State)

	published, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{old.Keys[0].KeyID, next.ID}, kids(published), "the next key is published before it signs")
	clock = clock.Add(time.Hour - time.Minute)
	during, err := issuer.Mint(ctx, claims)
	require.NoError(t, err)
	_, err = verify(t, during, old, clock)
	require.NoError(t, err, "the old key signs during the overlap")

	clock = clock.Add(time.Minute)
	after, err := issuer.Mint(ctx, claims)
	require.NoError(t, err)
	_, err = verify(t, after, old, clock)
	require.Error(t, err, "the new key signs after the overlap")
	published, err = issuer.JWKS(ctx)
	require.NoError(t, err)
	_, err = verify(t, after, published, clock)
	require.NoError(t, err)
	_, err = verify(t, during, published, clock.Add(-time.Minute))
	require.NoError(t, err, "the old key stays published while its tokens live")
	infos, err := issuer.Keys(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"retiring", "signing"}, []string{infos[0].State, infos[1].State})

	clock = clock.Add(retireAfter)
	published, err = issuer.JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{next.ID}, kids(published), "the old key retires")
	_, err = verify(t, before, published, clock)
	require.Error(t, err)
}

// An immediate rotation, for a key that may have leaked, signs with the new
// key at once and withdraws the old one, so its tokens stop verifying.
func TestImmediateRotationWithdrawsTheOldKey(t *testing.T) {
	ctx := t.Context()
	clock := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	keys := &memKeys{}
	issuer := New("https://marmot.example", keys)
	issuer.now = func() time.Time { return clock }
	leaked, err := issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "warehouse", Audience: "aud"})
	require.NoError(t, err)

	fresh, err := issuer.Rotate(ctx, true, 0)
	require.NoError(t, err)
	assert.Equal(t, "signing", fresh.State)
	published, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{fresh.ID}, kids(published))
	_, err = verify(t, leaked, published, clock)
	require.Error(t, err)

	// Another replica picks the rotation up at its next refresh.
	other := New("https://marmot.example", keys)
	other.now = func() time.Time { return clock }
	again, err := other.JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{fresh.ID}, kids(again))
}

// An issuer that kept one key in the row before key sets existed carries
// it into the key set, so every trust already set up keeps verifying.
func TestLegacyKeyIsCarriedIntoTheKeySet(t *testing.T) {
	ctx := t.Context()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	encoded, err := encodeKey(key)
	require.NoError(t, err)
	keys := &memKeys{values: map[string]string{legacyKeyID: encoded}}

	jwks, err := New("https://marmot.example", keys).JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{keyIDFor(&key.PublicKey)}, kids(jwks))
	assert.Equal(t, encoded, keys.values[legacyKeyID], "the legacy row is left as it was")
	stored, err := New("https://other.example", keys).StoredIssuer(ctx)
	require.NoError(t, err)
	assert.Equal(t, "https://marmot.example", stored, "the key set remembers the issuer it was made for")
}

// creatingKeys stores only when no row exists, as auth's repository does.
type creatingKeys struct{ memKeys }

func (c *creatingKeys) CreateSigningKey(_ context.Context, key, value string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.values[key]; ok {
		return false, nil
	}
	if c.values == nil {
		c.values = map[string]string{}
	}
	c.values[key] = value
	return true, nil
}

// Replicas starting together agree on the first key set written: the
// second never overwrites it, so no replica signs with a key nobody
// publishes.
func TestReplicasStartingTogetherShareOneKeySet(t *testing.T) {
	ctx := t.Context()
	keys := &creatingKeys{}
	a, err := New("https://marmot.example", keys).JWKS(ctx)
	require.NoError(t, err)
	b, err := New("https://marmot.example", keys).JWKS(ctx)
	require.NoError(t, err)
	assert.Equal(t, kids(a), kids(b))

	// b's own create loses to a's row and reads it back.
	late := New("https://marmot.example", keys)
	set, err := late.create(ctx)
	require.NoError(t, err)
	assert.Equal(t, kids(a), []string{set.keys[0].id})
}

// The id form names a pipeline by what never changes; a pipeline not yet
// saved has no id, so it cannot be minted for in that form.
func TestPipelineSubjectForms(t *testing.T) {
	ctx := t.Context()
	issuer := New("https://marmot.example", &memKeys{}, Options{PipelineSubject: PipelineSubjectID})
	token, err := issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "warehouse", PipelineID: "7d0c", Audience: "aud"})
	require.NoError(t, err)
	jwks, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	claims, err := verify(t, token, jwks, time.Now())
	require.NoError(t, err)
	assert.Equal(t, "pipeline-id:7d0c", claims["sub"])
	assert.Equal(t, "warehouse", claims[ClaimPipeline])
	assert.Equal(t, "pipeline-id:7d0c", issuer.PipelineSubject("warehouse", "7d0c"))

	_, err = issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "warehouse", Audience: "aud"})
	require.ErrorIs(t, err, ErrNoPipelineID)
	assert.Equal(t, "pipeline:warehouse", New("https://marmot.example", &memKeys{}).PipelineSubject("warehouse", "7d0c"), "names by default")
}

type recordingAudit struct {
	records []MintRecord
	err     error
}

func (r *recordingAudit) RecordMint(_ context.Context, m MintRecord) error {
	r.records = append(r.records, m)
	return r.err
}

// Every mint is recorded with its jti and never the token; a mint that
// cannot be recorded is refused.
func TestMintIsAudited(t *testing.T) {
	ctx := t.Context()
	audit := &recordingAudit{}
	issuer := New("https://marmot.example", &memKeys{}, Options{Audit: audit})
	token, err := issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "warehouse", Operation: OperationQuery, Audience: "aud", Actor: "user:jane"})
	require.NoError(t, err)
	jwks, err := issuer.JWKS(ctx)
	require.NoError(t, err)
	claims, err := verify(t, token, jwks, time.Now())
	require.NoError(t, err)
	require.Len(t, audit.records, 1)
	got := audit.records[0]
	assert.Equal(t, claims["jti"], got.JTI)
	assert.Equal(t, jwks.Keys[0].KeyID, got.KeyID)
	assert.Equal(t, []string{"pipeline", "pipeline:warehouse", "aud", OperationQuery, "user:jane"},
		[]string{got.Kind, got.Subject, got.Audience, got.Operation, got.Actor})

	audit.err = errors.New("database down")
	_, err = issuer.Mint(ctx, Claims{Kind: KindPipeline, Pipeline: "warehouse", Audience: "aud"})
	require.Error(t, err)
}
